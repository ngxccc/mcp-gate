package tunnel

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mcp-gate/internal/config"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

var cfURLPattern = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)

type Manager struct {
	mu   sync.Mutex
	cfg  *config.State
	cmd  *exec.Cmd
	done chan struct{}
}

func NewManager(cfg *config.State) *Manager {
	return &Manager{cfg: cfg}
}

func (m *Manager) Start(mode string) error {
	m.Stop()
	if mode == "" {
		mode = m.cfg.Snapshot().TunnelMode
	}
	snap := m.cfg.Snapshot()
	switch mode {
	case "none":
		m.cfg.SetTunnelState("none", snap.StaticPublicURL, "")
		return nil
	case "cloudflare":
		return m.startCloudflare()
	case "funnel":
		return m.startFunnel()
	default:
		return fmt.Errorf("unknown tunnel mode: %s (expected cloudflare, funnel, or none)", mode)
	}
}

func (m *Manager) Stop() {
	m.mu.Lock()
	cmd := m.cmd
	m.cmd = nil
	done := m.done
	m.done = nil
	m.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
		if done != nil {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (m *Manager) startCloudflare() error {
	snap := m.cfg.Snapshot()
	named := strings.TrimSpace(snap.CloudflareTunnel)
	// If a fixed public URL is configured without a managed named tunnel, keep it
	// (assume external cloudflared/reverse proxy) instead of overwriting with a random trycloudflare URL.
	if named == "" && snap.StaticPublicURL != "" {
		m.cfg.SetTunnelState("cloudflare", snap.StaticPublicURL, "")
		fmt.Printf("MCP link:  %s/mcp/%s\n", snap.StaticPublicURL, m.cfg.GetToken())
		return nil
	}
	// Prefer system-installed cloudflared; never download unverified binaries automatically.
	bin, err := exec.LookPath("cloudflared")
	if err != nil {
		msg := "cloudflared not found on PATH. Install it via your package manager (e.g. pacman -S cloudflared / brew install cloudflared) or run with --no-tunnel"
		m.cfg.SetTunnelState("cloudflare", "", msg)
		return errors.New(msg)
	}
	target := fmt.Sprintf("http://127.0.0.1:%d", snap.Port)
	var cmd *exec.Cmd
	if named != "" {
		cmd = exec.Command(bin, "tunnel", "run", "--url", target, named)
	} else {
		cmd = exec.Command(bin, "tunnel", "--url", target)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.cfg.SetTunnelState("cloudflare", "", err.Error())
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		m.cfg.SetTunnelState("cloudflare", "", err.Error())
		return err
	}
	if err := cmd.Start(); err != nil {
		m.cfg.SetTunnelState("cloudflare", "", err.Error())
		return err
	}
	if named != "" && snap.StaticPublicURL != "" {
		m.cfg.SetTunnelState("cloudflare", snap.StaticPublicURL, "")
		fmt.Printf("MCP link:  %s/mcp/%s\n", snap.StaticPublicURL, m.cfg.GetToken())
	} else {
		m.cfg.SetTunnelState("cloudflare", "", "")
	}

	done := make(chan struct{})
	m.mu.Lock()
	m.cmd = cmd
	m.done = done
	m.mu.Unlock()

	found := false
	var fmu sync.Mutex
	scan := func(r io.Reader) {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 16*1024), 256*1024)
		for sc.Scan() {
			line := sc.Text()
			if u := cfURLPattern.FindString(line); u != "" && !strings.Contains(u, "api.trycloudflare.com") {
				fmu.Lock()
				if !found {
					found = true
					m.cfg.SetTunnelState("cloudflare", u, "")
					fmt.Printf("MCP link:  %s/mcp/%s\n", u, m.cfg.GetToken())
				}
				fmu.Unlock()
			}
		}
	}
	go scan(stdout)
	go scan(stderr)
	go func() {
		_ = cmd.Wait()
		close(done)
		m.mu.Lock()
		isCurrent := m.cmd == cmd
		if isCurrent {
			m.cmd = nil
		}
		m.mu.Unlock()
		if isCurrent && m.cfg.GetPublicURL() == "" {
			m.cfg.SetTunnelState("cloudflare", "", "Cloudflare tunnel exited before publishing a URL (check internet route)")
		} else if isCurrent && named != "" {
			m.cfg.SetTunnelState("cloudflare", snap.StaticPublicURL, "Cloudflare named tunnel exited unexpectedly")
		}
	}()
	return nil
}

func (m *Manager) startFunnel() error {
	if _, err := exec.LookPath("tailscale"); err != nil {
		msg := "tailscale not found on PATH. Install Tailscale or switch tunnel mode to Cloudflare"
		m.cfg.SetTunnelState("funnel", "", msg)
		return errors.New(msg)
	}
	snap := m.cfg.Snapshot()
	_ = exec.Command("tailscale", "funnel", "--bg", fmt.Sprintf("%d", snap.Port)).Run()
	dns := strings.TrimSpace(m.cfg.FunnelHost)
	if dns == "" {
		out, err := exec.Command("tailscale", "status", "--json").Output()
		if err == nil {
			var st struct {
				Self struct {
					DNSName string `json:"DNSName"`
				} `json:"Self"`
			}
			if json.Unmarshal(out, &st) == nil {
				dns = strings.TrimSuffix(st.Self.DNSName, ".")
			}
		}
	}
	if dns == "" {
		msg := "Tailscale is not signed in or Funnel DNS hostname is unavailable"
		m.cfg.SetTunnelState("funnel", "", msg)
		return errors.New(msg)
	}
	pub := "https://" + dns
	m.cfg.SetTunnelState("funnel", pub, "")
	fmt.Printf("MCP link:  %s/mcp/%s\n", pub, m.cfg.GetToken())
	return nil
}

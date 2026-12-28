package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultLSPIdleTimeout    = 5 * time.Minute
	defaultLSPDiagTimeout    = 2500 * time.Millisecond
	defaultLSPColdStartWait  = 4500 * time.Millisecond
	defaultLSPCrashCooldown  = 30 * time.Second
)

type lspCandidate struct {
	bin  string
	args []string
}

type lspLanguageConfig struct {
	serverKey  string // groups extensions sharing one server (e.g. "typescript" for .ts/.tsx/.js/.jsx)
	languageID string // LSP textDocument.languageId
	candidates []lspCandidate
}

var lspExtMap = map[string]lspLanguageConfig{
	".go": {
		serverKey:  "go",
		languageID: "go",
		candidates: []lspCandidate{{bin: "gopls"}},
	},
	".ts": {
		serverKey:  "typescript",
		languageID: "typescript",
		candidates: []lspCandidate{
			{bin: "vtsls", args: []string{"--stdio"}},
			{bin: "typescript-language-server", args: []string{"--stdio"}},
		},
	},
	".tsx": {
		serverKey:  "typescript",
		languageID: "typescriptreact",
		candidates: []lspCandidate{
			{bin: "vtsls", args: []string{"--stdio"}},
			{bin: "typescript-language-server", args: []string{"--stdio"}},
		},
	},
	".mts": {
		serverKey:  "typescript",
		languageID: "typescript",
		candidates: []lspCandidate{
			{bin: "vtsls", args: []string{"--stdio"}},
			{bin: "typescript-language-server", args: []string{"--stdio"}},
		},
	},
	".cts": {
		serverKey:  "typescript",
		languageID: "typescript",
		candidates: []lspCandidate{
			{bin: "vtsls", args: []string{"--stdio"}},
			{bin: "typescript-language-server", args: []string{"--stdio"}},
		},
	},
	".js": {
		serverKey:  "typescript",
		languageID: "javascript",
		candidates: []lspCandidate{
			{bin: "vtsls", args: []string{"--stdio"}},
			{bin: "typescript-language-server", args: []string{"--stdio"}},
		},
	},
	".jsx": {
		serverKey:  "typescript",
		languageID: "javascriptreact",
		candidates: []lspCandidate{
			{bin: "vtsls", args: []string{"--stdio"}},
			{bin: "typescript-language-server", args: []string{"--stdio"}},
		},
	},
	".rs": {
		serverKey:  "rust",
		languageID: "rust",
		candidates: []lspCandidate{{bin: "rust-analyzer"}},
	},
	".py": {
		serverKey:  "python",
		languageID: "python",
		candidates: []lspCandidate{
			{bin: "basedpyright-langserver", args: []string{"--stdio"}},
			{bin: "pyright-langserver", args: []string{"--stdio"}},
		},
	},
	".c": {
		serverKey:  "cpp",
		languageID: "c",
		candidates: []lspCandidate{{bin: "clangd"}},
	},
	".h": {
		serverKey:  "cpp",
		languageID: "c",
		candidates: []lspCandidate{{bin: "clangd"}},
	},
	".cc": {
		serverKey:  "cpp",
		languageID: "cpp",
		candidates: []lspCandidate{{bin: "clangd"}},
	},
	".cpp": {
		serverKey:  "cpp",
		languageID: "cpp",
		candidates: []lspCandidate{{bin: "clangd"}},
	},
	".hpp": {
		serverKey:  "cpp",
		languageID: "cpp",
		candidates: []lspCandidate{{bin: "clangd"}},
	},
}

// LSPServerStatus describes a running LSP server session for dashboard visibility.
type LSPServerStatus struct {
	Workspace string `json:"workspace"`
	Language  string `json:"language"`
	Binary    string `json:"binary"`
	IdleSec   int64  `json:"idleSec"`
}

// LSPManager manages lazy-started per-(workspace, language) stdio LSP servers
// with idle auto-shutdown and crash cooldowns.
type LSPManager struct {
	mu            sync.Mutex
	clients       map[string]*lspClient
	crashUntil    map[string]time.Time
	reaperStop    chan struct{}
	reaperRunning bool
	closed        bool

	// Overridable in tests.
	lookPath      func(string) (string, error)
	customCmd     func(serverKey string) (string, []string, bool)
	idleTimeout   time.Duration
	diagTimeout   time.Duration
	coldStartWait time.Duration
	crashCooldown time.Duration
}

func NewLSPManager() *LSPManager {
	return &LSPManager{
		clients:       make(map[string]*lspClient),
		crashUntil:    make(map[string]time.Time),
		lookPath:      exec.LookPath,
		idleTimeout:   defaultLSPIdleTimeout,
		diagTimeout:   defaultLSPDiagTimeout,
		coldStartWait: defaultLSPColdStartWait,
		crashCooldown: defaultLSPCrashCooldown,
	}
}

// AvailableServers returns a map of serverKey -> binary name for installed LSP servers.
func (m *LSPManager) AvailableServers() map[string]string {
	m.mu.Lock()
	look := m.lookPath
	custom := m.customCmd
	m.mu.Unlock()

	found := make(map[string]string)
	seen := make(map[string]bool)
	for _, cfg := range lspExtMap {
		if seen[cfg.serverKey] {
			continue
		}
		seen[cfg.serverKey] = true
		if custom != nil {
			if bin, _, ok := custom(cfg.serverKey); ok {
				found[cfg.serverKey] = filepath.Base(bin)
				continue
			}
		}
		for _, cand := range cfg.candidates {
			if p, err := look(cand.bin); err == nil && p != "" {
				found[cfg.serverKey] = cand.bin
				break
			}
		}
	}
	return found
}

// ActiveStatus returns currently running LSP server sessions.
func (m *LSPManager) ActiveStatus() []LSPServerStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	out := make([]LSPServerStatus, 0, len(m.clients))
	for _, c := range m.clients {
		if !c.isAlive() {
			continue
		}
		out = append(out, LSPServerStatus{
			Workspace: filepath.Base(c.wsPath),
			Language:  c.serverKey,
			Binary:    filepath.Base(c.binName),
			IdleSec:   int64(now.Sub(c.lastUsedTime()).Seconds()),
		})
	}
	slices.SortFunc(out, func(a, b LSPServerStatus) int {
		if c := strings.Compare(a.Workspace, b.Workspace); c != 0 {
			return c
		}
		return strings.Compare(a.Language, b.Language)
	})
	return out
}

// DiagnoseFile notifies the matching LSP server for relPath and waits briefly for
// published diagnostics. Returns (diags, true) when the server responded, or (nil, false)
// when no server is installed, unavailable, or timed out.
func (m *LSPManager) DiagnoseFile(ctx context.Context, wsPath, absPath, relPath string, content []byte) ([]Diagnostic, bool) {
	langCfg, ok := lspExtMap[strings.ToLower(filepath.Ext(relPath))]
	if !ok {
		return nil, false
	}
	client, coldStart, err := m.getOrStartClient(ctx, wsPath, langCfg)
	if err != nil || client == nil {
		return nil, false
	}

	wait := m.diagTimeout
	if coldStart {
		wait = m.coldStartWait
	}
	diags, ok := client.diagnoseFile(ctx, absPath, relPath, langCfg.languageID, string(content), wait)
	if !client.isAlive() {
		m.evictCrashed(wsPath, langCfg.serverKey, client)
	}
	return diags, ok
}

func (m *LSPManager) resolveServerCommand(cfg lspLanguageConfig) (string, []string, string, bool) {
	m.mu.Lock()
	look := m.lookPath
	custom := m.customCmd
	m.mu.Unlock()

	if custom != nil {
		if bin, args, ok := custom(cfg.serverKey); ok {
			return bin, args, filepath.Base(bin), true
		}
	}
	for _, cand := range cfg.candidates {
		if p, err := look(cand.bin); err == nil && p != "" {
			return p, cand.args, cand.bin, true
		}
	}
	return "", nil, "", false
}

func (m *LSPManager) getOrStartClient(ctx context.Context, wsPath string, cfg lspLanguageConfig) (*lspClient, bool, error) {
	key := wsPath + "\x00" + cfg.serverKey
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, false, errors.New("lsp manager closed")
	}
	if existing, ok := m.clients[key]; ok {
		if existing.isAlive() {
			existing.touch()
			m.mu.Unlock()
			return existing, false, nil
		}
		delete(m.clients, key)
	}
	if until, ok := m.crashUntil[key]; ok && time.Now().Before(until) {
		m.mu.Unlock()
		return nil, false, errors.New("lsp server in crash cooldown")
	}
	m.mu.Unlock()

	binPath, args, binName, ok := m.resolveServerCommand(cfg)
	if !ok {
		return nil, false, nil
	}

	client, err := startLSPClient(ctx, wsPath, cfg.serverKey, binPath, args, binName)
	if err != nil {
		m.mu.Lock()
		m.crashUntil[key] = time.Now().Add(m.crashCooldown)
		m.mu.Unlock()
		return nil, false, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		client.stop()
		return nil, false, errors.New("lsp manager closed")
	}
	// If another goroutine won the race, stop our duplicate and reuse theirs.
	if existing, ok := m.clients[key]; ok && existing.isAlive() {
		m.mu.Unlock()
		client.stop()
		existing.touch()
		return existing, false, nil
	}
	m.clients[key] = client
	delete(m.crashUntil, key)
	if !m.reaperRunning {
		m.reaperStop = make(chan struct{})
		m.reaperRunning = true
		go m.reaperLoop(m.reaperStop)
	}
	m.mu.Unlock()
	return client, true, nil
}

func (m *LSPManager) evictCrashed(wsPath, serverKey string, client *lspClient) {
	key := wsPath + "\x00" + serverKey
	m.mu.Lock()
	if cur, ok := m.clients[key]; ok && cur == client {
		delete(m.clients, key)
		m.crashUntil[key] = time.Now().Add(m.crashCooldown)
	}
	m.mu.Unlock()
}

func (m *LSPManager) reaperLoop(stopCh chan struct{}) {
	interval := m.idleTimeout / 2
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	if interval < 20*time.Millisecond {
		interval = 20 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			m.reapIdle()
		}
	}
}

func (m *LSPManager) reapIdle() {
	now := time.Now()
	var toStop []*lspClient
	m.mu.Lock()
	for k, c := range m.clients {
		if !c.isAlive() || now.Sub(c.lastUsedTime()) >= m.idleTimeout {
			delete(m.clients, k)
			toStop = append(toStop, c)
		}
	}
	m.mu.Unlock()
	for _, c := range toStop {
		c.stop()
	}
}

// CloseAll stops all running LSP processes and the background idle reaper.
func (m *LSPManager) CloseAll() {
	m.mu.Lock()
	m.closed = true
	if m.reaperRunning {
		close(m.reaperStop)
		m.reaperRunning = false
	}
	clients := make([]*lspClient, 0, len(m.clients))
	for k, c := range m.clients {
		clients = append(clients, c)
		delete(m.clients, k)
	}
	m.mu.Unlock()
	for _, c := range clients {
		c.stop()
	}
}

// lspClient wraps one stdio JSON-RPC 2.0 connection to a language server process.
type lspClient struct {
	wsPath    string
	serverKey string
	binName   string

	cmd   *exec.Cmd
	stdin io.WriteCloser
	wmu   sync.Mutex
	bw    *bufio.Writer

	nextID atomic.Int64
	alive  atomic.Bool

	mu       sync.Mutex
	lastUsed time.Time
	docVer   map[string]int
	pending  map[int64]chan json.RawMessage
	waiters  map[string][]chan []lspDiagnostic
	done     chan struct{}
	stopOnce sync.Once
}

type lspPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type lspRange struct {
	Start lspPosition `json:"start"`
	End   lspPosition `json:"end"`
}

type lspDiagnostic struct {
	Range    lspRange `json:"range"`
	Severity int      `json:"severity"`
	Source   string   `json:"source"`
	Message  string   `json:"message"`
}

func startLSPClient(ctx context.Context, wsPath, serverKey, binPath string, args []string, binName string) (*lspClient, error) {
	cmd := exec.Command(binPath, args...)
	cmd.Dir = wsPath
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	c := &lspClient{
		wsPath:    wsPath,
		serverKey: serverKey,
		binName:   binName,
		cmd:       cmd,
		stdin:     stdin,
		bw:        bufio.NewWriterSize(stdin, 16*1024),
		lastUsed:  time.Now(),
		docVer:    make(map[string]int),
		pending:   make(map[int64]chan json.RawMessage),
		waiters:   make(map[string][]chan []lspDiagnostic),
		done:      make(chan struct{}),
	}
	c.alive.Store(true)
	go c.readLoop(stdout)

	initCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	rootURI := pathToFileURI(wsPath)
	initParams := map[string]any{
		"processId": nil,
		"rootUri":   rootURI,
		"workspaceFolders": []map[string]any{
			{"uri": rootURI, "name": filepath.Base(wsPath)},
		},
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"publishDiagnostics": map[string]any{},
				"synchronization": map[string]any{
					"didSave": true,
				},
			},
		},
	}
	if _, err := c.request(initCtx, "initialize", initParams); err != nil {
		c.stop()
		return nil, fmt.Errorf("lsp initialize (%s): %w", binName, err)
	}
	if err := c.notify("initialized", map[string]any{}); err != nil {
		c.stop()
		return nil, err
	}
	return c, nil
}

func (c *lspClient) isAlive() bool {
	return c.alive.Load()
}

func (c *lspClient) touch() {
	c.mu.Lock()
	c.lastUsed = time.Now()
	c.mu.Unlock()
}

func (c *lspClient) lastUsedTime() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastUsed
}

func (c *lspClient) writeMsg(payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if _, err := fmt.Fprintf(c.bw, "Content-Length: %d\r\n\r\n", len(body)); err != nil {
		return err
	}
	if _, err := c.bw.Write(body); err != nil {
		return err
	}
	return c.bw.Flush()
}

func (c *lspClient) notify(method string, params any) error {
	return c.writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (c *lspClient) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	ch := make(chan json.RawMessage, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	if err := c.writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}); err != nil {
		return nil, err
	}

	select {
	case res := <-ch:
		return res, nil
	case <-c.done:
		return nil, errors.New("lsp process exited")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *lspClient) diagnoseFile(ctx context.Context, absPath, relPath, langID, text string, wait time.Duration) ([]Diagnostic, bool) {
	c.touch()
	uri := pathToFileURI(absPath)

	ch := make(chan []lspDiagnostic, 4)
	c.mu.Lock()
	c.waiters[uri] = append(c.waiters[uri], ch)
	ver := c.docVer[uri]
	firstOpen := ver == 0
	ver++
	c.docVer[uri] = ver
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		list := c.waiters[uri]
		for i, w := range list {
			if w == ch {
				c.waiters[uri] = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(c.waiters[uri]) == 0 {
			delete(c.waiters, uri)
		}
		c.mu.Unlock()
	}()

	var err error
	if firstOpen {
		err = c.notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri":        uri,
				"languageId": langID,
				"version":    ver,
				"text":       text,
			},
		})
	} else {
		err = c.notify("textDocument/didChange", map[string]any{
			"textDocument": map[string]any{
				"uri":     uri,
				"version": ver,
			},
			"contentChanges": []map[string]any{
				{"text": text},
			},
		})
	}
	if err != nil {
		return nil, false
	}
	_ = c.notify("textDocument/didSave", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"text":         text,
	})

	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case rawDiags := <-ch:
		out := make([]Diagnostic, 0, len(rawDiags))
		for _, d := range rawDiags {
			src := d.Source
			if src == "" {
				src = c.binName
			}
			out = append(out, Diagnostic{
				File:     relPath,
				Line:     d.Range.Start.Line + 1,
				Col:      d.Range.Start.Character + 1,
				Severity: d.Severity,
				Source:   src,
				Message:  d.Message,
			})
		}
		return out, true
	case <-c.done:
		return nil, false
	case <-timer.C:
		return nil, false
	case <-ctx.Done():
		return nil, false
	}
}

func (c *lspClient) readLoop(stdout io.Reader) {
	defer func() {
		c.alive.Store(false)
		close(c.done)
		_ = c.cmd.Wait()
	}()
	br := bufio.NewReaderSize(stdout, 64*1024)
	for {
		body, err := readLSPMessage(br)
		if err != nil {
			return
		}
		var env struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			continue
		}
		// 1. Response to one of our requests (has ID, no Method).
		if len(env.ID) > 0 && env.Method == "" {
			var id int64
			if err := json.Unmarshal(env.ID, &id); err == nil {
				c.mu.Lock()
				ch := c.pending[id]
				c.mu.Unlock()
				if ch != nil {
					select {
					case ch <- env.Result:
					default:
					}
				}
			}
			continue
		}
		// 2. Server-to-client request (has both ID and Method): reply null so server does not stall.
		if len(env.ID) > 0 && env.Method != "" {
			var idVal any
			_ = json.Unmarshal(env.ID, &idVal)
			_ = c.writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      idVal,
				"result":  nil,
			})
			continue
		}
		// 3. Server notification: handle textDocument/publishDiagnostics.
		if env.Method == "textDocument/publishDiagnostics" && len(env.Params) > 0 {
			var p struct {
				URI         string          `json:"uri"`
				Diagnostics []lspDiagnostic `json:"diagnostics"`
			}
			if err := json.Unmarshal(env.Params, &p); err == nil && p.URI != "" {
				c.mu.Lock()
				list := append([]chan []lspDiagnostic(nil), c.waiters[p.URI]...)
				c.mu.Unlock()
				for _, ch := range list {
					select {
					case ch <- p.Diagnostics:
					default:
					}
				}
			}
		}
	}
}

func (c *lspClient) stop() {
	c.stopOnce.Do(func() {
		if c.isAlive() {
			sctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			_, _ = c.request(sctx, "shutdown", nil)
			cancel()
			_ = c.notify("exit", nil)
		}
		_ = c.stdin.Close()
		select {
		case <-c.done:
		case <-time.After(1 * time.Second):
			if c.cmd.Process != nil {
				_ = c.cmd.Process.Kill()
			}
			<-c.done
		}
	})
}

func readLSPMessage(br *bufio.Reader) ([]byte, error) {
	contentLength := -1
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if colon := strings.IndexByte(line, ':'); colon > 0 {
			key := strings.ToLower(strings.TrimSpace(line[:colon]))
			val := strings.TrimSpace(line[colon+1:])
			if key == "content-length" {
				n, nerr := strconv.Atoi(val)
				if nerr != nil || n < 0 || n > 16*1024*1024 {
					return nil, fmt.Errorf("invalid Content-Length %q", val)
				}
				contentLength = n
			}
		}
	}
	if contentLength < 0 {
		return nil, errors.New("missing Content-Length header")
	}
	buf := make([]byte, contentLength)
	if _, err := io.ReadFull(br, buf); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(buf), nil
}

func pathToFileURI(absPath string) string {
	clean := filepath.ToSlash(filepath.Clean(absPath))
	if runtime.GOOS == "windows" && !strings.HasPrefix(clean, "/") {
		clean = "/" + clean
	}
	u := url.URL{Scheme: "file", Path: clean}
	return u.String()
}

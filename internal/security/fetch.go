package security

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	MaxFetchBytes     = 300 * 1024
	MaxFetchRedirects = 5
)

var (
	cgnatPrefix    = netip.MustParsePrefix("100.64.0.0/10")
	benchPrefix    = netip.MustParsePrefix("198.18.0.0/15")
	testNet1Prefix = netip.MustParsePrefix("192.0.2.0/24")
	testNet2Prefix = netip.MustParsePrefix("198.51.100.0/24")
	testNet3Prefix = netip.MustParsePrefix("203.0.113.0/24")
	nat64Prefix    = netip.MustParsePrefix("64:ff9b::/96")
	docV6Prefix    = netip.MustParsePrefix("2001:db8::/32")
)

// IsPrivateAddr blocks loopback, private LAN, link-local, unspecified, multicast, CGNAT, and reserved ranges.
func IsPrivateAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() ||
		addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	if addr.Is4() {
		if cgnatPrefix.Contains(addr) ||
			benchPrefix.Contains(addr) ||
			testNet1Prefix.Contains(addr) ||
			testNet2Prefix.Contains(addr) ||
			testNet3Prefix.Contains(addr) ||
			addr.As4()[0] == 0 {
			return true
		}
	} else if addr.Is6() {
		if nat64Prefix.Contains(addr) || docV6Prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// IsPrivateHost checks literal hostnames/IPs before DNS lookup.
func IsPrivateHost(hostname string) bool {
	h := strings.ToLower(strings.Trim(hostname, "[] "))
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return IsPrivateAddr(addr)
	}
	return false
}

// FetchHTTPS fetches a public https:// URL with fail-closed DNS validation,
// IP-pinned dialing (preventing DNS rebinding), and per-hop redirect validation.
func FetchHTTPS(ctx context.Context, rawURL string) (string, error) {
	return fetchHTTPSHop(ctx, rawURL, 0)
}

func fetchHTTPSHop(ctx context.Context, rawURL string, hops int) (string, error) {
	if hops > MaxFetchRedirects {
		return "", fmt.Errorf("too many redirects (limit %d)", MaxFetchRedirects)
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "https" {
		return "", errors.New("only https:// URLs are allowed")
	}
	host := u.Hostname()
	if IsPrivateHost(host) {
		return "", errors.New("blocked: private, loopback, or local addresses are not allowed")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}

	// Fail-closed DNS resolution: never proceed if lookup fails.
	var pinnedAddr netip.Addr
	if parsed, err := netip.ParseAddr(host); err == nil {
		if IsPrivateAddr(parsed) {
			return "", errors.New("blocked: private/loopback IP address is not allowed")
		}
		pinnedAddr = parsed.Unmap()
	} else {
		resolver := net.Resolver{}
		lookupCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		addrs, err := resolver.LookupNetIP(lookupCtx, "ip", host)
		cancel()
		if err != nil || len(addrs) == 0 {
			return "", fmt.Errorf("DNS lookup failed for %s (fail-closed)", host)
		}
		for _, a := range addrs {
			if IsPrivateAddr(a) {
				return "", fmt.Errorf("blocked: host %s resolves to a private/loopback address", host)
			}
		}
		pinnedAddr = addrs[0].Unmap()
	}

	dialTarget := net.JoinHostPort(pinnedAddr.String(), port)
	transport := &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12},
		DialContext: func(dctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			d.Timeout = 10 * time.Second
			return d.DialContext(dctx, network, dialTarget)
		},
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "mcp-gate/0.1.0")

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode == 301 || resp.StatusCode == 302 || resp.StatusCode == 303 || resp.StatusCode == 307 || resp.StatusCode == 308 {
		loc := resp.Header.Get("Location")
		if loc == "" {
			return "", fmt.Errorf("redirect status %d without Location header", resp.StatusCode)
		}
		next, err := u.Parse(loc)
		if err != nil {
			return "", fmt.Errorf("invalid redirect URL: %w", err)
		}
		return fetchHTTPSHop(ctx, next.String(), hops+1)
	}

	limited := io.LimitReader(resp.Body, MaxFetchBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return "", err
	}
	if len(data) > MaxFetchBytes {
		data = data[:MaxFetchBytes]
	}
	return string(data), nil
}

package security

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
)

func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func SafeEqual(a, b string) bool {
	if a == "" || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// IsLoopbackHost accepts only loopback Host headers on the configured port (or bare loopback).
func IsLoopbackHost(host string, port int) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	portStr := intToString(port)
	return h == "127.0.0.1:"+portStr ||
		h == "localhost:"+portStr ||
		h == "[::1]:"+portStr ||
		h == "127.0.0.1" ||
		h == "localhost" ||
		h == "[::1]"
}

// HasTunnelHeaders detects reverse-proxy headers added by cloudflared, Tailscale Funnel, etc.
func HasTunnelHeaders(r *http.Request) bool {
	h := r.Header
	return h.Get("Cf-Connecting-Ip") != "" ||
		h.Get("Cf-Ray") != "" ||
		h.Get("X-Forwarded-For") != "" ||
		h.Get("X-Forwarded-Host") != "" ||
		h.Get("Forwarded") != "" ||
		h.Get("Tailscale-User-Login") != ""
}

// IsLocalAdminRequest ensures dashboard control APIs are only reachable directly from loopback.
func IsLocalAdminRequest(r *http.Request, port int) bool {
	return IsLoopbackHost(r.Host, port) && !HasTunnelHeaders(r)
}

func intToString(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

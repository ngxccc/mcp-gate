package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"html"
	"io"
	"mcp-gate/internal/security"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	remoteSessionCookieName = "mcp_gate_session"
	remoteSessionTTL        = 24 * time.Hour
	maxRemoteSessions       = 64
	loginRateWindow         = 5 * time.Minute
	loginMaxFailures        = 5
)

type loginFailureWindow struct {
	count   int
	resetAt time.Time
}

func (s *Server) isRemoteSessionValid(r *http.Request) bool {
	c, err := r.Cookie(remoteSessionCookieName)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.remoteSessions[c.Value]
	if !ok {
		return false
	}
	if now.After(exp) {
		delete(s.remoteSessions, c.Value)
		return false
	}
	return true
}

func (s *Server) createRemoteSession() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(raw[:])
	now := time.Now()

	s.mu.Lock()
	defer s.mu.Unlock()
	for k, exp := range s.remoteSessions {
		if now.After(exp) {
			delete(s.remoteSessions, k)
		}
	}
	if len(s.remoteSessions) >= maxRemoteSessions {
		// Evict earliest-expiring session to cap memory growth.
		var oldestKey string
		var oldestExp time.Time
		for k, exp := range s.remoteSessions {
			if oldestKey == "" || exp.Before(oldestExp) {
				oldestKey = k
				oldestExp = exp
			}
		}
		if oldestKey != "" {
			delete(s.remoteSessions, oldestKey)
		}
	}
	s.remoteSessions[tok] = now.Add(remoteSessionTTL)
	return tok, nil
}

func (s *Server) revokeRemoteSession(r *http.Request) {
	c, err := r.Cookie(remoteSessionCookieName)
	if err != nil || c.Value == "" {
		return
	}
	s.mu.Lock()
	delete(s.remoteSessions, c.Value)
	s.mu.Unlock()
}

func (s *Server) revokeAllRemoteSessions() {
	s.mu.Lock()
	clear(s.remoteSessions)
	s.mu.Unlock()
}

func (s *Server) checkLoginRateLimit(ip string) bool {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.loginFailures[ip]
	if !ok {
		return true
	}
	if now.After(w.resetAt) {
		delete(s.loginFailures, ip)
		return true
	}
	return w.count < loginMaxFailures
}

func (s *Server) recordLoginFailure(ip string) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.loginFailures[ip]
	if !ok || now.After(w.resetAt) {
		s.loginFailures[ip] = loginFailureWindow{count: 1, resetAt: now.Add(loginRateWindow)}
		return
	}
	w.count++
	s.loginFailures[ip] = w
}

func (s *Server) clearLoginFailures(ip string) {
	s.mu.Lock()
	delete(s.loginFailures, ip)
	s.mu.Unlock()
}

func clientIP(r *http.Request) string {
	if cf := strings.TrimSpace(r.Header.Get("Cf-Connecting-Ip")); cf != "" {
		return cf
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if first, _, ok := strings.Cut(xff, ","); ok {
			return strings.TrimSpace(first)
		}
		return xff
	}
	if host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr)); err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func (s *Server) handleRemoteLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.checkLoginRateLimit(ip) {
		w.Header().Set("Retry-After", "300")
		serveRemoteLoginPage(w, http.StatusTooManyRequests, "Too many failed attempts. Try again in 5 minutes.")
		return
	}

	raw, err := readBody(r, 8192)
	if err != nil {
		serveRemoteLoginPage(w, http.StatusBadRequest, "Invalid request.")
		return
	}

	var token string
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		var payload struct {
			Token string `json:"token"`
		}
		if json.Unmarshal(raw, &payload) == nil {
			token = strings.TrimSpace(payload.Token)
		}
	} else {
		if vals, perr := url.ParseQuery(string(raw)); perr == nil {
			token = strings.TrimSpace(vals.Get("token"))
		}
	}

	if !security.SafeEqual(token, s.cfg.GetToken()) {
		s.recordLoginFailure(ip)
		serveRemoteLoginPage(w, http.StatusUnauthorized, "Invalid MCP token.")
		return
	}

	s.clearLoginFailures(ip)
	sessTok, err := s.createRemoteSession()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Session creation failed"})
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     remoteSessionCookieName,
		Value:    sessTok,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(remoteSessionTTL.Seconds()),
	})
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (s *Server) handleRemoteLogout(w http.ResponseWriter, r *http.Request) {
	s.revokeRemoteSession(r)
	http.SetCookie(w, &http.Cookie{
		Name:     remoteSessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func serveRemoteLoginPage(w http.ResponseWriter, status int, errMsg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)

	errBlock := ""
	if errMsg != "" {
		errBlock = `<div class="err" role="alert">` + html.EscapeString(errMsg) + `</div>`
	}

	page := `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>mcp-gate — Sign In</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
<style>
  * { box-sizing: border-box; }
  body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: #0a0a0a; color: #fafafa; font-family: ui-sans-serif, system-ui, -apple-system, sans-serif; padding: 20px; }
  .card { width: 100%; max-width: 380px; background: #141414; border: 1px solid #262626; border-radius: 12px; padding: 28px; }
  .head { display: flex; align-items: center; gap: 10px; margin-bottom: 18px; }
  .head h1 { margin: 0; font-size: 18px; font-weight: 600; letter-spacing: -0.01em; }
  p { margin: 0 0 18px; color: #a3a3a3; font-size: 13px; line-height: 1.5; }
  label { display: block; font-size: 12px; font-weight: 600; color: #d4d4d4; margin-bottom: 6px; }
  input { width: 100%; padding: 10px 12px; border-radius: 8px; border: 1px solid #333; background: #0a0a0a; color: #fafafa; font-family: ui-monospace, SFMono-Regular, monospace; font-size: 13px; }
  input:focus { outline: none; border-color: #fafafa; }
  button { margin-top: 14px; width: 100%; padding: 10px 14px; border: 0; border-radius: 8px; background: #fafafa; color: #0a0a0a; font-weight: 600; font-size: 13px; cursor: pointer; }
  button:hover { opacity: 0.9; }
  .err { margin-bottom: 14px; padding: 10px 12px; border-radius: 8px; background: #2a1215; border: 1px solid #7f1d1d; color: #fecaca; font-size: 12px; }
</style>
</head>
<body>
  <form class="card" method="POST" action="/dashboard/login" autocomplete="off">
    <div class="head">
      <img src="/favicon.svg" alt="" width="22" height="22">
      <h1>mcp-gate</h1>
    </div>
    <p>Enter your MCP master token to access the remote dashboard.</p>
    ` + errBlock + `
    <label for="token">MCP Token</label>
    <input id="token" name="token" type="password" required autofocus placeholder="64-char hex token">
    <button type="submit">Sign In</button>
  </form>
</body>
</html>`
	_, _ = io.WriteString(w, page)
}

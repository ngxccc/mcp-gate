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
	remoteSessionTTL        = 7 * 24 * time.Hour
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
	hasPasskeys := len(s.cfg.Snapshot().Passkeys) > 0
	if !s.checkLoginRateLimit(ip) {
		w.Header().Set("Retry-After", "300")
		serveRemoteLoginPage(w, http.StatusTooManyRequests, "Too many failed attempts. Try again in 5 minutes.", hasPasskeys)
		return
	}

	raw, err := readBody(r, 8192)
	if err != nil {
		serveRemoteLoginPage(w, http.StatusBadRequest, "Invalid request.", hasPasskeys)
		return
	}

	var secret string
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		var payload struct {
			Token    string `json:"token"`
			Password string `json:"password"`
		}
		if json.Unmarshal(raw, &payload) == nil {
			secret = strings.TrimSpace(payload.Password)
			if secret == "" {
				secret = strings.TrimSpace(payload.Token)
			}
		}
	} else {
		if vals, perr := url.ParseQuery(string(raw)); perr == nil {
			secret = strings.TrimSpace(vals.Get("token"))
			if secret == "" {
				secret = strings.TrimSpace(vals.Get("password"))
			}
		}
	}

	pwHash := s.cfg.GetDashboardPasswordHash()
	valid := security.SafeEqual(secret, s.cfg.GetToken()) ||
		(pwHash != "" && security.VerifyPassword(secret, pwHash))
	if !valid {
		s.recordLoginFailure(ip)
		serveRemoteLoginPage(w, http.StatusUnauthorized, "Invalid password or MCP token.", hasPasskeys)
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

func (s *Server) handleSetDashboardPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
		Clear    bool   `json:"clear"`
	}
	raw, _ := readBody(r, 8192)
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
		return
	}
	if body.Clear {
		s.cfg.SetDashboardPasswordHash("")
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "hasDashboardPassword": false})
		return
	}
	hash, err := security.HashPassword(body.Password)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	s.cfg.SetDashboardPasswordHash(hash)
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "hasDashboardPassword": true})
}

func serveRemoteLoginPage(w http.ResponseWriter, status int, errMsg string, hasPasskeys bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)

	errBlock := ""
	if errMsg != "" {
		errBlock = `<div class="err" role="alert">` + html.EscapeString(errMsg) + `</div>`
	}

	webauthnUI := ""
	if hasPasskeys {
		webauthnUI = `
    <div class="divider"><span>or</span></div>
    <button type="button" id="passkeyBtn" class="btn-secondary">Sign In with Passkey</button>
    <div id="pkErr" class="err" role="alert" style="display:none;margin-top:12px;margin-bottom:0"></div>
    <script>
      (function () {
        function b64uToBuf(s) {
          const pad = '='.repeat((4 - (s.length % 4)) % 4);
          const bin = atob((s + pad).replace(/-/g, '+').replace(/_/g, '/'));
          const arr = new Uint8Array(bin.length);
          for (let i = 0; i < bin.length; i++) arr[i] = bin.charCodeAt(i);
          return arr.buffer;
        }
        function bufToB64u(buf) {
          const arr = new Uint8Array(buf);
          let s = '';
          for (let i = 0; i < arr.length; i++) s += String.fromCharCode(arr[i]);
          return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
        }
        const btn = document.getElementById('passkeyBtn');
        const errEl = document.getElementById('pkErr');
        btn.addEventListener('click', async () => {
          errEl.style.display = 'none';
          btn.disabled = true;
          try {
            const beginRes = await fetch('/dashboard/passkey/login/begin', { method: 'POST' });
            const beginData = await beginRes.json();
            if (!beginRes.ok) throw new Error(beginData.error || 'Failed to start passkey login');
            const pk = beginData.options.publicKey;
            pk.challenge = b64uToBuf(pk.challenge);
            if (Array.isArray(pk.allowCredentials)) {
              pk.allowCredentials = pk.allowCredentials.map((c) => ({ ...c, id: b64uToBuf(c.id) }));
            }
            const cred = await navigator.credentials.get({ publicKey: pk });
            const payload = {
              id: cred.id,
              rawId: bufToB64u(cred.rawId),
              type: cred.type,
              response: {
                authenticatorData: bufToB64u(cred.response.authenticatorData),
                clientDataJSON: bufToB64u(cred.response.clientDataJSON),
                signature: bufToB64u(cred.response.signature),
                userHandle: cred.response.userHandle ? bufToB64u(cred.response.userHandle) : null,
              },
            };
            const finRes = await fetch('/dashboard/passkey/login/finish?challengeId=' + encodeURIComponent(beginData.challengeId), {
              method: 'POST',
              headers: { 'Content-Type': 'application/json' },
              body: JSON.stringify(payload),
            });
            const finData = await finRes.json();
            if (!finRes.ok) throw new Error(finData.error || 'Passkey verification failed');
            window.location.href = '/dashboard';
          } catch (e) {
            errEl.textContent = e && e.message ? e.message : 'Passkey sign-in failed';
            errEl.style.display = 'block';
            btn.disabled = false;
          }
        });
      })();
    </script>`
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
  html, body { height: 100%; margin: 0; }
  body { min-height: 100dvh; display: flex; align-items: center; justify-content: center; background: #0a0a0a; color: #fafafa; font-family: ui-sans-serif, system-ui, -apple-system, sans-serif; padding: 20px; }
  .card { width: 100%; max-width: 380px; margin: auto; background: #141414; border: 1px solid #262626; border-radius: 12px; padding: 28px; }
  .head { display: flex; align-items: center; justify-content: center; gap: 10px; margin-bottom: 14px; }
  .head h1 { margin: 0; font-size: 18px; font-weight: 600; letter-spacing: -0.01em; }
  p { margin: 0 0 20px; color: #a3a3a3; font-size: 13px; line-height: 1.5; text-align: center; }
  label { display: block; font-size: 12px; font-weight: 600; color: #d4d4d4; margin-bottom: 6px; }
  input { width: 100%; padding: 10px 12px; border-radius: 8px; border: 1px solid #333; background: #0a0a0a; color: #fafafa; font-family: ui-monospace, SFMono-Regular, monospace; font-size: 13px; }
  input:focus { outline: none; border-color: #fafafa; }
  button { margin-top: 14px; width: 100%; padding: 10px 14px; border: 0; border-radius: 8px; background: #fafafa; color: #0a0a0a; font-weight: 600; font-size: 13px; cursor: pointer; }
  button:hover { opacity: 0.9; }
  button:disabled { opacity: 0.5; cursor: wait; }
  .btn-secondary { background: #1f1f1f; color: #fafafa; border: 1px solid #333; margin-top: 0; }
  .divider { display: flex; align-items: center; gap: 10px; margin: 16px 0; color: #737373; font-size: 12px; }
  .divider::before, .divider::after { content: ""; flex: 1; height: 1px; background: #262626; }
  .err { margin-bottom: 14px; padding: 10px 12px; border-radius: 8px; background: #2a1215; border: 1px solid #7f1d1d; color: #fecaca; font-size: 12px; }
</style>
</head>
<body>
  <form class="card" method="POST" action="/dashboard/login" autocomplete="on">
    <div class="head">
      <img src="/favicon.svg" alt="" width="22" height="22">
      <h1>mcp-gate</h1>
    </div>
    <p>Sign in with your dashboard password or MCP token (session lasts 7 days).</p>
    ` + errBlock + `
    <label for="token">Password or MCP Token</label>
    <input id="token" name="token" type="password" autocomplete="current-password" required autofocus placeholder="Dashboard password or MCP token">
    <button type="submit">Sign In</button>` + webauthnUI + `
  </form>
</body>
</html>`
	_, _ = io.WriteString(w, page)
}

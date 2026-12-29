package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestRemoteDashboardDisabledByDefault(t *testing.T) {
	srv, cfg := newTestServer(t)
	cfg.PublicURL = "https://mcp.ngxc.io.vn"

	for _, path := range []string{"/dashboard", "/dashboard/login", "/dashboard/app.mjs", "/dashboard/remote-auth.mjs", "/api/dashboard"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "mcp.ngxc.io.vn"
		req.Header.Set("Cf-Connecting-Ip", "203.0.113.10")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("remote GET %s when disabled: got %d, want 404", path, rec.Code)
		}
	}
}

func TestRemoteDashboardAuthFlowAndRateLimit(t *testing.T) {
	srv, cfg := newTestServer(t)
	cfg.PublicURL = "https://mcp.ngxc.io.vn"
	cfg.SetRemoteDashboard(true)

	// 1. Remote root still serves static public page, never login or AdminSecret.
	rootReq := httptest.NewRequest(http.MethodGet, "/", nil)
	rootReq.Host = "mcp.ngxc.io.vn"
	rootReq.Header.Set("Cf-Connecting-Ip", "203.0.113.20")
	rootRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rootRec, rootReq)
	if rootRec.Code != http.StatusOK || strings.Contains(rootRec.Body.String(), cfg.AdminSecret) {
		t.Fatalf("unexpected remote root response: status=%d", rootRec.Code)
	}

	// 2. Unauthenticated remote /dashboard shows login page and does NOT leak AdminSecret.
	dashReq := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	dashReq.Host = "mcp.ngxc.io.vn"
	dashReq.Header.Set("Cf-Connecting-Ip", "203.0.113.20")
	dashRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(dashRec, dashReq)
	if dashRec.Code != http.StatusOK || !strings.Contains(dashRec.Body.String(), "/dashboard/login") {
		t.Fatalf("expected login page on unauthenticated remote /dashboard, got %d", dashRec.Code)
	}
	if strings.Contains(dashRec.Body.String(), cfg.AdminSecret) {
		t.Fatalf("AdminSecret must never appear on unauthenticated remote /dashboard")
	}

	// 3. Unauthenticated remote /api/dashboard and dashboard module scripts return 401.
	for _, path := range []string{"/api/dashboard", "/dashboard/app.mjs", "/dashboard/remote-auth.mjs"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "mcp.ngxc.io.vn"
		req.Header.Set("Cf-Connecting-Ip", "203.0.113.20")
		req.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated remote %s: got %d, want 401", path, rec.Code)
		}
	}

	// 4. Rate limit kicks in after 5 failed attempts from the same IP.
	badForm := url.Values{"token": {"wrong-token"}}.Encode()
	for i := 0; i < loginMaxFailures; i++ {
		req := httptest.NewRequest(http.MethodPost, "/dashboard/login", strings.NewReader(badForm))
		req.Host = "mcp.ngxc.io.vn"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Cf-Connecting-Ip", "203.0.113.99")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d, want 401", i+1, rec.Code)
		}
	}
	blockedReq := httptest.NewRequest(http.MethodPost, "/dashboard/login", strings.NewReader(badForm))
	blockedReq.Host = "mcp.ngxc.io.vn"
	blockedReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	blockedReq.Header.Set("Cf-Connecting-Ip", "203.0.113.99")
	blockedRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(blockedRec, blockedReq)
	if blockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after %d failures, got %d", loginMaxFailures, blockedRec.Code)
	}

	// 5. Valid MCP token login from a fresh IP sets HttpOnly Secure SameSite=Strict cookie.
	okForm := url.Values{"token": {cfg.GetToken()}}.Encode()
	loginReq := httptest.NewRequest(http.MethodPost, "/dashboard/login", strings.NewReader(okForm))
	loginReq.Host = "mcp.ngxc.io.vn"
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginReq.Header.Set("X-Forwarded-Proto", "https")
	loginReq.Header.Set("Cf-Connecting-Ip", "203.0.113.20")
	loginRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusSeeOther {
		t.Fatalf("valid login: got %d, want 303", loginRec.Code)
	}
	var sessionCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == remoteSessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || !sessionCookie.HttpOnly || !sessionCookie.Secure || sessionCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("unexpected session cookie attributes: %+v", sessionCookie)
	}

	// 6. Authenticated remote /dashboard injects AdminSecret.
	authedDash := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	authedDash.Host = "mcp.ngxc.io.vn"
	authedDash.Header.Set("Cf-Connecting-Ip", "203.0.113.20")
	authedDash.AddCookie(sessionCookie)
	authedDashRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(authedDashRec, authedDash)
	if authedDashRec.Code != http.StatusOK || !strings.Contains(authedDashRec.Body.String(), cfg.AdminSecret) {
		t.Fatalf("expected authenticated remote dashboard HTML with AdminSecret, got %d", authedDashRec.Code)
	}

	// 7. Remote /api/dashboard requires BOTH cookie and X-MCP-Gate-Admin (CSRF defense).
	noCSRF := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	noCSRF.Host = "mcp.ngxc.io.vn"
	noCSRF.Header.Set("Cf-Connecting-Ip", "203.0.113.20")
	noCSRF.AddCookie(sessionCookie)
	noCSRFRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(noCSRFRec, noCSRF)
	if noCSRFRec.Code != http.StatusUnauthorized {
		t.Fatalf("cookie without X-MCP-Gate-Admin: got %d, want 401", noCSRFRec.Code)
	}

	okAPI := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	okAPI.Host = "mcp.ngxc.io.vn"
	okAPI.Header.Set("Cf-Connecting-Ip", "203.0.113.20")
	okAPI.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	okAPI.AddCookie(sessionCookie)
	okAPIRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(okAPIRec, okAPI)
	if okAPIRec.Code != http.StatusOK {
		t.Fatalf("authenticated remote /api/dashboard: got %d, want 200", okAPIRec.Code)
	}
	var dashJSON map[string]any
	if err := json.Unmarshal(okAPIRec.Body.Bytes(), &dashJSON); err != nil {
		t.Fatalf("unmarshal dashboard JSON: %v", err)
	}
	if dashJSON["isRemoteSession"] != true || dashJSON["remoteDashboard"] != true {
		t.Fatalf("expected isRemoteSession=true and remoteDashboard=true, got %+v", dashJSON)
	}

	// 8. Logout invalidates the session cookie.
	logoutReq := httptest.NewRequest(http.MethodPost, "/dashboard/logout", nil)
	logoutReq.Host = "mcp.ngxc.io.vn"
	logoutReq.Header.Set("Cf-Connecting-Ip", "203.0.113.20")
	logoutReq.AddCookie(sessionCookie)
	logoutRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusSeeOther {
		t.Fatalf("logout: got %d, want 303", logoutRec.Code)
	}

	afterLogout := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	afterLogout.Host = "mcp.ngxc.io.vn"
	afterLogout.Header.Set("Cf-Connecting-Ip", "203.0.113.20")
	afterLogout.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	afterLogout.AddCookie(sessionCookie)
	afterLogoutRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(afterLogoutRec, afterLogout)
	if afterLogoutRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", afterLogoutRec.Code)
	}
}

func TestDashboardPasswordAndSevenDaySession(t *testing.T) {
	srv, cfg := newTestServer(t)
	cfg.PublicURL = "https://mcp.ngxc.io.vn"
	cfg.SetRemoteDashboard(true)

	// 1. Set Dashboard Password from local admin API.
	setReq := httptest.NewRequest(http.MethodPost, "/api/dashboard-password", strings.NewReader(`{"password":"my-strong-pass"}`))
	setReq.Host = "127.0.0.1:9494"
	setReq.Header.Set("Content-Type", "application/json")
	setReq.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	setRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusOK {
		t.Fatalf("set dashboard password: got %d (%s)", setRec.Code, setRec.Body.String())
	}

	// 2. /api/dashboard reports hasDashboardPassword=true and never leaks the hash.
	dashAPI := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	dashAPI.Host = "127.0.0.1:9494"
	dashAPI.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	dashRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(dashRec, dashAPI)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("local /api/dashboard: got %d", dashRec.Code)
	}
	if strings.Contains(dashRec.Body.String(), "scrypt$") {
		t.Fatalf("dashboard API must never leak password hash")
	}
	var snap map[string]any
	if err := json.Unmarshal(dashRec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if snap["hasDashboardPassword"] != true {
		t.Fatalf("expected hasDashboardPassword=true, got %v", snap["hasDashboardPassword"])
	}

	// 3. Remote login succeeds with Dashboard Password and issues a 7-day Secure HttpOnly cookie.
	form := url.Values{"token": {"my-strong-pass"}}
	loginReq := httptest.NewRequest(http.MethodPost, "/dashboard/login", strings.NewReader(form.Encode()))
	loginReq.Host = "mcp.ngxc.io.vn"
	loginReq.Header.Set("Cf-Connecting-Ip", "203.0.113.55")
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusSeeOther {
		t.Fatalf("remote password login: got %d, want 303", loginRec.Code)
	}
	var sessionCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == remoteSessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatalf("expected session cookie on password login")
	}
	if sessionCookie.MaxAge != 7*24*3600 || !sessionCookie.HttpOnly || !sessionCookie.Secure {
		t.Fatalf("unexpected cookie attributes: maxAge=%d httpOnly=%v secure=%v", sessionCookie.MaxAge, sessionCookie.HttpOnly, sessionCookie.Secure)
	}

	// 4. Clear Dashboard Password -> old password fails, MCP token still works.
	clrReq := httptest.NewRequest(http.MethodPost, "/api/dashboard-password", strings.NewReader(`{"clear":true}`))
	clrReq.Host = "127.0.0.1:9494"
	clrReq.Header.Set("Content-Type", "application/json")
	clrReq.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	clrRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(clrRec, clrReq)
	if clrRec.Code != http.StatusOK {
		t.Fatalf("clear dashboard password: got %d", clrRec.Code)
	}

	failReq := httptest.NewRequest(http.MethodPost, "/dashboard/login", strings.NewReader(form.Encode()))
	failReq.Host = "mcp.ngxc.io.vn"
	failReq.Header.Set("Cf-Connecting-Ip", "203.0.113.56")
	failReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	failRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(failRec, failReq)
	if failRec.Code != http.StatusUnauthorized {
		t.Fatalf("cleared password login: got %d, want 401", failRec.Code)
	}
}

func TestPasskeyEndpoints(t *testing.T) {
	srv, cfg := newTestServer(t)
	cfg.PublicURL = "https://mcp.ngxc.io.vn"
	cfg.SetRemoteDashboard(true)

	// 1. Begin registration from local admin API returns WebAuthn creation options.
	regReq := httptest.NewRequest(http.MethodPost, "/api/passkeys/register/begin", strings.NewReader(`{"name":"MacBook"}`))
	regReq.Host = "localhost:9494"
	regReq.Header.Set("Content-Type", "application/json")
	regReq.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	regRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusOK {
		t.Fatalf("passkey register begin: got %d (%s)", regRec.Code, regRec.Body.String())
	}
	if !strings.Contains(regRec.Body.String(), `"challenge"`) {
		t.Fatalf("expected WebAuthn challenge in register/begin response, got %s", regRec.Body.String())
	}

	// 2. IP hostnames (127.0.0.1) return a clear domain-required error.
	ipReg := httptest.NewRequest(http.MethodPost, "/api/passkeys/register/begin", nil)
	ipReg.Host = "127.0.0.1:9494"
	ipReg.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	ipRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(ipRec, ipReg)
	if ipRec.Code != http.StatusBadRequest || !strings.Contains(ipRec.Body.String(), "not an IP address") {
		t.Fatalf("expected clear IP error, got %d (%s)", ipRec.Code, ipRec.Body.String())
	}

	// 3. Remote passkey login/begin fails cleanly when no passkeys are registered.
	loginBegin := httptest.NewRequest(http.MethodPost, "/dashboard/passkey/login/begin", nil)
	loginBegin.Host = "mcp.ngxc.io.vn"
	loginBegin.Header.Set("Cf-Connecting-Ip", "203.0.113.77")
	loginBeginRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(loginBeginRec, loginBegin)
	if loginBeginRec.Code != http.StatusBadRequest {
		t.Fatalf("passkey login/begin with no passkeys: got %d, want 400", loginBeginRec.Code)
	}
}

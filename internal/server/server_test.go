package server

import (
	"bytes"
	"context"
	"encoding/json"
	"mcp-gate/internal/config"
	"mcp-gate/internal/security"
	"mcp-gate/internal/tools"
	"mcp-gate/internal/tunnel"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestServer(t *testing.T) (*Server, *config.State) {
	t.Helper()
	cfg, err := config.NewState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port = 9494
	if _, err := cfg.SetProject(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.LoadOrCreateToken("0123456789abcdef0123456789abcdef", false); err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry(cfg)
	oauth := security.NewOAuthStore("")
	tun := tunnel.NewManager(cfg)
	return New(cfg, reg, oauth, tun), cfg
}

func TestMCPAuthAndRPC(t *testing.T) {
	srv, cfg := newTestServer(t)
	h := srv.Handler()

	// Unauthenticated /mcp must fail with 401
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Host = "127.0.0.1:9494"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// Token-in-path /mcp/<token> works
	req2 := httptest.NewRequest(http.MethodPost, "/mcp/"+cfg.GetToken(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req2.Host = "127.0.0.1:9494"
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if !strings.Contains(rec2.Body.String(), "batch_search") || !strings.Contains(rec2.Body.String(), "apply_edits") {
		t.Fatalf("expected agy-fast tools in tools/list: %s", rec2.Body.String())
	}
	if strings.Contains(rec2.Body.String(), `"set_project"`) {
		t.Fatal("set_project must be hidden while folder jail is enabled")
	}
}

func TestOAuthConsentGateBlocksAutoApprove(t *testing.T) {
	srv, cfg := newTestServer(t)
	h := srv.Handler()

	// Register public client
	regBody := `{"client_name":"Gemini","redirect_uris":["https://example.com/cb"],"token_endpoint_auth_method":"none"}`
	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(regBody))
	req.Host = "127.0.0.1:9494"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register failed: %d %s", rec.Code, rec.Body.String())
	}
	var regResp struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &regResp)

	// GET /oauth/authorize must NOT redirect with code (must show consent form)
	authURL := "/oauth/authorize?response_type=code&client_id=" + url.QueryEscape(regResp.ClientID) +
		"&redirect_uri=" + url.QueryEscape("https://example.com/cb") +
		"&code_challenge=E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM&code_challenge_method=S256&state=abc"
	req2 := httptest.NewRequest(http.MethodGet, authURL, nil)
	req2.Host = "127.0.0.1:9494"
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), "Master Token") {
		t.Fatalf("expected consent page (200), got %d loc=%s", rec2.Code, rec2.Header().Get("Location"))
	}

	// Extract hidden request_id
	bodyStr := rec2.Body.String()
	marker := `name="request_id" value="`
	i := strings.Index(bodyStr, marker)
	if i < 0 {
		t.Fatal("missing request_id input in consent page")
	}
	rest := bodyStr[i+len(marker):]
	reqID := rest[:strings.IndexByte(rest, '"')]

	// POST wrong master token -> 401
	formBad := url.Values{"request_id": {reqID}, "action": {"approve"}, "master_token": {"wrong"}}
	reqBad := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(formBad.Encode()))
	reqBad.Host = "127.0.0.1:9494"
	reqBad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong master token, got %d", recBad.Code)
	}

	// POST correct master token -> 302 with code
	formOK := url.Values{"request_id": {reqID}, "action": {"approve"}, "master_token": {cfg.GetToken()}}
	reqOK := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(formOK.Encode()))
	reqOK.Host = "127.0.0.1:9494"
	reqOK.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusFound || !strings.Contains(recOK.Header().Get("Location"), "code=") {
		t.Fatalf("expected 302 with code, got %d loc=%s", recOK.Code, recOK.Header().Get("Location"))
	}
}

func TestDashboardLocalAdminIsolation(t *testing.T) {
	srv, cfg := newTestServer(t)
	h := srv.Handler()

	// Blocked when proxied through tunnel header
	req := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	req.Host = "127.0.0.1:9494"
	req.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	req.Header.Set("Cf-Ray", "abc")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for tunneled admin request, got %d", rec.Code)
	}

	// Blocked without admin secret
	req2 := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	req2.Host = "127.0.0.1:9494"
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without admin secret, got %d", rec2.Code)
	}

	// Allowed locally with admin secret
	req3 := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	req3.Host = "127.0.0.1:9494"
	req3.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || !bytes.Contains(rec3.Body.Bytes(), []byte(`"recentCalls"`)) {
		t.Fatalf("expected 200 dashboard JSON, got %d", rec3.Code)
	}

	// Dashboard HTML + split CSS/JS assets are local-only and served with proper Content-Type
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/", "text/html"},
		{"/dashboard/style.css", "text/css"},
		{"/dashboard/app.mjs", "text/javascript"},
		{"/dashboard/remote-auth.mjs", "text/javascript"},
		{"/dashboard/kit/ui.mjs", "text/javascript"},
		{"/dashboard/kit/tokens.css", "text/css"},
		{"/dashboard/vendor/preact.mjs", "text/javascript"},
		{"/dashboard/vendor/hooks.mjs", "text/javascript"},
		{"/dashboard/vendor/htm.mjs", "text/javascript"},
	} {
		// When proxied through tunnel: "/" serves minimal public favicon HTML (no admin secret),
		// while dashboard assets remain 404.
		tReq := httptest.NewRequest(http.MethodGet, tc.path, nil)
		tReq.Host = "127.0.0.1:9494"
		tReq.Header.Set("Cf-Ray", "abc")
		tRec := httptest.NewRecorder()
		h.ServeHTTP(tRec, tReq)
		if tc.path == "/" {
			if tRec.Code != http.StatusOK || !strings.Contains(tRec.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("expected 200 text/html for tunneled /, got %d ct=%q", tRec.Code, tRec.Header().Get("Content-Type"))
			}
			body := tRec.Body.String()
			if !strings.Contains(body, `rel="icon"`) || !strings.Contains(body, `/icon.png`) || !strings.Contains(body, `/favicon.ico`) {
				t.Fatalf("expected favicon link tags in tunneled /, got %q", body)
			}
			if strings.Contains(body, cfg.AdminSecret) {
				t.Fatalf("tunneled / must never expose admin secret")
			}
		} else if tRec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for tunneled %s, got %d", tc.path, tRec.Code)
		}

		// Allowed locally
		lReq := httptest.NewRequest(http.MethodGet, tc.path, nil)
		lReq.Host = "127.0.0.1:9494"
		lRec := httptest.NewRecorder()
		h.ServeHTTP(lRec, lReq)
		if lRec.Code != http.StatusOK || !strings.Contains(lRec.Header().Get("Content-Type"), tc.want) {
			t.Fatalf("expected 200 %s for %s, got %d ct=%q", tc.want, tc.path, lRec.Code, lRec.Header().Get("Content-Type"))
		}
		if tc.path == "/" && !bytes.Contains(lRec.Body.Bytes(), []byte(cfg.AdminSecret)) {
			t.Fatalf("expected admin secret injected into dashboard HTML")
		}
	}
}

func TestCustomPublicURLHostAllowlist(t *testing.T) {
	srv, cfg := newTestServer(t)
	cfg.StaticPublicURL = "https://mcp.ngxc.io.vn"
	cfg.SetTunnelState("cloudflare", "https://mcp.ngxc.io.vn", "")
	h := srv.Handler()

	// Matching custom host succeeds with token
	reqOK := httptest.NewRequest(http.MethodGet, "/mcp/"+cfg.GetToken(), nil)
	reqOK.Host = "mcp.ngxc.io.vn"
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for allowed public host, got %d", recOK.Code)
	}

	// Unrelated host is rejected with 403
	reqBad := httptest.NewRequest(http.MethodGet, "/mcp/"+cfg.GetToken(), nil)
	reqBad.Host = "evil.example.com"
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed host, got %d", recBad.Code)
	}
}

func TestWorkspaceAdminAPIs(t *testing.T) {
	srv, cfg := newTestServer(t)
	h := srv.Handler()
	dirB := t.TempDir()

	// Add second workspace
	body := `{"name":"api","path":` + `"` + strings.ReplaceAll(dirB, `\`, `\\`) + `"` + `}`
	reqAdd := httptest.NewRequest(http.MethodPost, "/api/workspaces", strings.NewReader(body))
	reqAdd.Host = "127.0.0.1:9494"
	reqAdd.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	reqAdd.Header.Set("Content-Type", "application/json")
	recAdd := httptest.NewRecorder()
	h.ServeHTTP(recAdd, reqAdd)
	if recAdd.Code != http.StatusOK || !strings.Contains(recAdd.Body.String(), `"api"`) {
		t.Fatalf("expected 200 adding workspace, got %d: %s", recAdd.Code, recAdd.Body.String())
	}

	// MCP tools/call without workspace now fails with isError=true
	callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_directory","arguments":{}}}`
	reqCall := httptest.NewRequest(http.MethodPost, "/mcp/"+cfg.GetToken(), strings.NewReader(callBody))
	reqCall.Host = "127.0.0.1:9494"
	recCall := httptest.NewRecorder()
	h.ServeHTTP(recCall, reqCall)
	if recCall.Code != http.StatusOK || !strings.Contains(recCall.Body.String(), `"isError":true`) {
		t.Fatalf("expected isError=true without workspace param, got %d: %s", recCall.Code, recCall.Body.String())
	}

	// Remove second workspace
	reqRm := httptest.NewRequest(http.MethodPost, "/api/workspaces/remove", strings.NewReader(`{"name":"api"}`))
	reqRm.Host = "127.0.0.1:9494"
	reqRm.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	reqRm.Header.Set("Content-Type", "application/json")
	recRm := httptest.NewRecorder()
	h.ServeHTTP(recRm, reqRm)
	if recRm.Code != http.StatusOK {
		t.Fatalf("expected 200 removing workspace, got %d: %s", recRm.Code, recRm.Body.String())
	}

	// Now single workspace auto-selects without param
	recCall2 := httptest.NewRecorder()
	reqCall2 := httptest.NewRequest(http.MethodPost, "/mcp/"+cfg.GetToken(), strings.NewReader(callBody))
	reqCall2.Host = "127.0.0.1:9494"
	h.ServeHTTP(recCall2, reqCall2)
	if recCall2.Code != http.StatusOK || !strings.Contains(recCall2.Body.String(), `"isError":false`) {
		t.Fatalf("expected isError=false with single workspace, got %d: %s", recCall2.Code, recCall2.Body.String())
	}

	// Remove non-existent/deleted folder from recentProjects via /api/recents/remove
	_ = os.RemoveAll(dirB)
	rmRecentBody, _ := json.Marshal(map[string]string{"path": dirB})
	reqRmRecent := httptest.NewRequest(http.MethodPost, "/api/recents/remove", bytes.NewReader(rmRecentBody))
	reqRmRecent.Host = "127.0.0.1:9494"
	reqRmRecent.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	reqRmRecent.Header.Set("Content-Type", "application/json")
	recRmRecent := httptest.NewRecorder()
	h.ServeHTTP(recRmRecent, reqRmRecent)
	if recRmRecent.Code != http.StatusOK || !strings.Contains(recRmRecent.Body.String(), `"success":true`) {
		t.Fatalf("expected 200 removing recent project, got %d: %s", recRmRecent.Code, recRmRecent.Body.String())
	}
	for _, rp := range cfg.Snapshot().RecentProjects {
		if rp == dirB {
			t.Fatalf("expected %q removed from RecentProjects, still present", dirB)
		}
	}
}

func TestConfigPersistenceAndFailSafeDefaults(t *testing.T) {
	home := t.TempDir()
	wsA := t.TempDir()
	wsB := t.TempDir()

	cfg1, err := config.NewState(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg1.AddWorkspace("alpha", wsA, false); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg1.AddWorkspace("beta", wsB, false); err != nil {
		t.Fatal(err)
	}
	mode, pub, cf := "none", "https://mcp.ngxc.io.vn", "mcp-gate"
	if err := cfg1.SetTunnelConfig(&mode, &pub, &cf); err != nil {
		t.Fatal(err)
	}
	on := true
	cfg1.UpdateSettings(&on, &on, &on, &on, []string{"go", "git"})

	// Reload from disk simulating a plain `mcp-gate` restart with no flags.
	cfg2, err := config.NewState(home)
	if err != nil {
		t.Fatal(err)
	}
	snap := cfg2.Snapshot()
	if len(snap.Workspaces) != 2 {
		t.Fatalf("expected 2 persisted workspaces, got %+v", snap.Workspaces)
	}
	if snap.TunnelMode != "none" || snap.StaticPublicURL != "https://mcp.ngxc.io.vn" || snap.CloudflareTunnel != "mcp-gate" {
		t.Fatalf("tunnel config did not persist: mode=%q pub=%q cf=%q", snap.TunnelMode, snap.StaticPublicURL, snap.CloudflareTunnel)
	}
	if !snap.ReadOnly || !snap.ShellEnabled {
		t.Fatalf("expected ReadOnly and ShellEnabled to persist: %+v", snap)
	}
	if snap.AllowRawShell || snap.SkipJail {
		t.Fatalf("dangerous flags must NOT persist across restarts: raw=%v skipJail=%v", snap.AllowRawShell, snap.SkipJail)
	}

	// Verify /api/set-tunnel rejects cloudflareTunnel without publicUrl.
	srv := New(cfg2, tools.NewRegistry(cfg2), security.NewOAuthStore(""), tunnel.NewManager(cfg2))
	reqBad := httptest.NewRequest(http.MethodPost, "/api/set-tunnel", strings.NewReader(`{"mode":"cloudflare","publicUrl":"","cloudflareTunnel":"my-tun"}`))
	reqBad.Host = "127.0.0.1:9494"
	reqBad.Header.Set("X-MCP-Gate-Admin", cfg2.AdminSecret)
	reqBad.Header.Set("Content-Type", "application/json")
	recBad := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when cloudflareTunnel set without publicUrl, got %d: %s", recBad.Code, recBad.Body.String())
	}
}

func TestMCPSkillsResourcesPromptsAndAdminAPI(t *testing.T) {
	srv, cfg := newTestServer(t)
	h := srv.Handler()
	skillsDir := t.TempDir()
	tddPath := skillsDir + "/tdd"
	if err := osMkdirAndWrite(tddPath+"/SKILL.md", "---\nname: tdd\ndescription: Red green loop\n---\n# TDD Body\n"); err != nil {
		t.Fatal(err)
	}
	if err := osMkdirAndWrite(tddPath+"/references/notes.md", "ref note"); err != nil {
		t.Fatal(err)
	}
	if err := osMkdirAndWrite(tddPath+"/SKILL.md.backup", "hidden"); err != nil {
		t.Fatal(err)
	}

	// Add skillsDir via local-admin API
	addBody := `{"path":` + `"` + strings.ReplaceAll(skillsDir, `\`, `\\`) + `"` + `}`
	reqAdd := httptest.NewRequest(http.MethodPost, "/api/skills-dirs", strings.NewReader(addBody))
	reqAdd.Host = "127.0.0.1:9494"
	reqAdd.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	reqAdd.Header.Set("Content-Type", "application/json")
	recAdd := httptest.NewRecorder()
	h.ServeHTTP(recAdd, reqAdd)
	if recAdd.Code != http.StatusOK {
		t.Fatalf("expected 200 adding skillsDir, got %d: %s", recAdd.Code, recAdd.Body.String())
	}

	callMCP := func(payload string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/mcp/"+cfg.GetToken(), strings.NewReader(payload))
		req.Host = "127.0.0.1:9494"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// initialize advertises tools, resources, prompts (with listChanged) and skill instructions
	initOut := callMCP(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","clientInfo":{"name":"test-client","version":"1.2.3"}}}`)
	if !strings.Contains(initOut, `"resources"`) || !strings.Contains(initOut, `"prompts"`) || !strings.Contains(initOut, `"listChanged":true`) {
		t.Fatalf("expected resources, prompts, and listChanged capabilities: %s", initOut)
	}
	if !strings.Contains(initOut, `"instructions"`) || !strings.Contains(initOut, "tdd") {
		t.Fatalf("expected initialize instructions listing discovered skills: %s", initOut)
	}
	// Verify initialize recorded client protocolVersion in /api/dashboard
	dashReq := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	dashReq.Host = "127.0.0.1:9494"
	dashReq.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	dashRec := httptest.NewRecorder()
	h.ServeHTTP(dashRec, dashReq)
	if !strings.Contains(dashRec.Body.String(), `"test-client"`) || !strings.Contains(dashRec.Body.String(), `"2025-11-25"`) {
		t.Fatalf("expected mcpClients entry in /api/dashboard, got: %s", dashRec.Body.String())
	}

	// resources/list & resources/read
	rList := callMCP(`{"jsonrpc":"2.0","id":2,"method":"resources/list"}`)
	if !strings.Contains(rList, `"skill://tdd/SKILL.md"`) {
		t.Fatalf("expected skill://tdd/SKILL.md in resources/list: %s", rList)
	}
	rRead := callMCP(`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"skill://tdd/references/notes.md"}}`)
	if !strings.Contains(rRead, "ref note") {
		t.Fatalf("expected ref note in resources/read: %s", rRead)
	}
	rBad := callMCP(`{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"skill://tdd/SKILL.md.backup"}}`)
	if !strings.Contains(rBad, `"error"`) {
		t.Fatalf("expected error reading backup resource: %s", rBad)
	}

	// prompts/list & prompts/get
	pList := callMCP(`{"jsonrpc":"2.0","id":5,"method":"prompts/list"}`)
	if !strings.Contains(pList, `"tdd"`) {
		t.Fatalf("expected tdd in prompts/list: %s", pList)
	}
	pGet := callMCP(`{"jsonrpc":"2.0","id":6,"method":"prompts/get","params":{"name":"tdd","arguments":{"task":"fix auth"}}}`)
	if !strings.Contains(pGet, "TDD Body") || !strings.Contains(pGet, "fix auth") {
		t.Fatalf("unexpected prompts/get response: %s", pGet)
	}

	// Remove skillsDir via local-admin API
	reqRm := httptest.NewRequest(http.MethodPost, "/api/skills-dirs/remove", strings.NewReader(addBody))
	reqRm.Host = "127.0.0.1:9494"
	reqRm.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	reqRm.Header.Set("Content-Type", "application/json")
	recRm := httptest.NewRecorder()
	h.ServeHTTP(recRm, reqRm)
	if recRm.Code != http.StatusOK || len(cfg.GetSkillsDirs()) != 0 {
		t.Fatalf("expected 200 removing skillsDir, got %d: %s", recRm.Code, recRm.Body.String())
	}
}

func TestPublicIconEndpointsAndMetadata(t *testing.T) {
	srv, cfg := newTestServer(t)
	cfg.StaticPublicURL = "https://mcp.ngxc.io.vn"
	cfg.SetTunnelState("cloudflare", "https://mcp.ngxc.io.vn", "")
	h := srv.Handler()

	// Public icon endpoints work without auth for both GET and HEAD, even behind tunnel headers
	for _, tc := range []struct {
		path string
		ct   string
	}{
		{"/favicon.ico", "image/x-icon"},
		{"/favicon.svg", "image/svg+xml"},
		{"/icon.png", "image/png"},
		{"/apple-touch-icon.png", "image/png"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			req := httptest.NewRequest(method, tc.path, nil)
			req.Host = "mcp.ngxc.io.vn"
			req.Header.Set("Cf-Ray", "test-ray")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s: expected 200, got %d", method, tc.path, rec.Code)
			}
			if gotCT := rec.Header().Get("Content-Type"); !strings.Contains(gotCT, tc.ct) {
				t.Fatalf("%s %s: expected Content-Type %q, got %q", method, tc.path, tc.ct, gotCT)
			}
			if gotCORP := rec.Header().Get("Cross-Origin-Resource-Policy"); gotCORP != "cross-origin" {
				t.Fatalf("%s %s: expected Cross-Origin-Resource-Policy=cross-origin, got %q", method, tc.path, gotCORP)
			}
			if method == http.MethodGet && rec.Body.Len() == 0 {
				t.Fatalf("GET %s: expected non-empty body", tc.path)
			}
			if method == http.MethodHead && rec.Body.Len() != 0 {
				t.Fatalf("HEAD %s: expected empty body, got %d bytes", tc.path, rec.Body.Len())
			}
		}
	}

	// OAuth authorization server metadata omits external logo_uri (strict client CSPs block third-party img-src)
	metaReq := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
	metaReq.Host = "mcp.ngxc.io.vn"
	metaRec := httptest.NewRecorder()
	h.ServeHTTP(metaRec, metaReq)
	if metaRec.Code != http.StatusOK || strings.Contains(metaRec.Body.String(), `"logo_uri"`) {
		t.Fatalf("expected oauth metadata without external logo_uri, got %d: %s", metaRec.Code, metaRec.Body.String())
	}

	// MCP initialize omits serverInfo.icons so strict-CSP clients (e.g. Gemini) fall back to their own favicon proxy
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`
	initReq := httptest.NewRequest(http.MethodPost, "/mcp/"+cfg.GetToken(), strings.NewReader(initBody))
	initReq.Host = "mcp.ngxc.io.vn"
	initRec := httptest.NewRecorder()
	h.ServeHTTP(initRec, initReq)
	if initRec.Code != http.StatusOK || strings.Contains(initRec.Body.String(), `"icons"`) {
		t.Fatalf("expected initialize response without serverInfo.icons, got %d: %s", initRec.Code, initRec.Body.String())
	}
}

func TestDashboardTelemetryAndRecentCallsUI(t *testing.T) {
	srv, cfg := newTestServer(t)
	h := srv.Handler()

	bigFile := filepath.Join(cfg.Snapshot().ProjectRoot, "oversized.txt")
	if err := osMkdirAndWrite(bigFile, strings.Repeat("0123456789abcdef\n", 3200)); err != nil {
		t.Fatal(err)
	}

	callBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"oversized.txt"}}}`
	callReq := httptest.NewRequest(http.MethodPost, "/mcp/"+cfg.GetToken(), strings.NewReader(callBody))
	callReq.Host = "127.0.0.1:9494"
	callRec := httptest.NewRecorder()
	h.ServeHTTP(callRec, callReq)
	if callRec.Code != http.StatusOK {
		t.Fatalf("tools/call status = %d: %s", callRec.Code, callRec.Body.String())
	}

	dashReq := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	dashReq.Host = "127.0.0.1:9494"
	dashReq.Header.Set("X-MCP-Gate-Admin", cfg.AdminSecret)
	dashRec := httptest.NewRecorder()
	h.ServeHTTP(dashRec, dashReq)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("/api/dashboard status = %d", dashRec.Code)
	}
	var payload struct {
		TotalRespBytes int64 `json:"totalRespBytes"`
		TotalTruncated int64 `json:"totalTruncated"`
		ByTool         map[string]struct {
			Calls          int64 `json:"calls"`
			TotalRespBytes int64 `json:"totalRespBytes"`
			Truncated      int64 `json:"truncated"`
		} `json:"byTool"`
		RecentCalls []struct {
			Tool      string `json:"tool"`
			ReqBytes  int    `json:"reqBytes"`
			RespBytes int    `json:"respBytes"`
			Truncated bool   `json:"truncated"`
		} `json:"recentCalls"`
	}
	if err := json.Unmarshal(dashRec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal dashboard JSON: %v", err)
	}
	if payload.TotalRespBytes <= 0 || payload.TotalTruncated != 1 {
		t.Fatalf("unexpected totals: respBytes=%d truncated=%d", payload.TotalRespBytes, payload.TotalTruncated)
	}
	rf := payload.ByTool["read_file"]
	if rf.Calls != 1 || rf.Truncated != 1 || rf.TotalRespBytes <= 0 {
		t.Fatalf("unexpected byTool[read_file]: %+v", rf)
	}
	if len(payload.RecentCalls) != 1 || !payload.RecentCalls[0].Truncated || payload.RecentCalls[0].RespBytes <= 0 || payload.RecentCalls[0].ReqBytes <= 0 {
		t.Fatalf("unexpected recentCalls: %+v", payload.RecentCalls)
	}

	// Verify embedded dashboard HTML and JS include Size column and TRUNC badge rendering.
	htmlReq := httptest.NewRequest(http.MethodGet, "/", nil)
	htmlReq.Host = "127.0.0.1:9494"
	htmlRec := httptest.NewRecorder()
	h.ServeHTTP(htmlRec, htmlReq)
	if !strings.Contains(htmlRec.Body.String(), "<th>Size</th>") {
		t.Fatalf("expected <th>Size</th> in dashboard HTML")
	}

	jsReq := httptest.NewRequest(http.MethodGet, "/dashboard/app.mjs", nil)
	jsReq.Host = "127.0.0.1:9494"
	jsRec := httptest.NewRecorder()
	h.ServeHTTP(jsRec, jsReq)
	jsBody := jsRec.Body.String()
	if !strings.Contains(jsBody, "respBytes") || !strings.Contains(jsBody, "TRUNC") {
		t.Fatalf("expected respBytes and TRUNC badge rendering in dashboard app.mjs")
	}
}

func osMkdirAndWrite(path, content string) error {
	return config.WriteFileAtomic(path, []byte(content), 0o644)
}

func TestNotificationsCancelledAbortsInFlight(t *testing.T) {
	srv, _ := newTestServer(t)

	ctx, cleanup := srv.trackInFlight(context.Background(), json.RawMessage(`42`))
	defer cleanup()

	select {
	case <-ctx.Done():
		t.Fatal("context should not be cancelled yet")
	default:
	}

	out := srv.handleRPC(context.Background(), "http://127.0.0.1:9494", rpcMsg{
		JSONRPC: "2.0",
		Method:  "notifications/cancelled",
		Params:  json.RawMessage(`{"requestId":42,"reason":"user aborted"}`),
	})
	if out != nil {
		t.Fatalf("notification should return nil, got %+v", out)
	}

	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("expected in-flight context to be cancelled")
	}
}

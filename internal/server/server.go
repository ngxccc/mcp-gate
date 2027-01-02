package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"mcp-gate/internal/config"
	"mcp-gate/internal/dashboard"
	"mcp-gate/internal/security"
	"mcp-gate/internal/tools"
	"mcp-gate/internal/tunnel"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const MaxBodyBytes = 10 * 1024 * 1024

type sseSession struct {
	token string
	ch    chan string
	done  chan struct{}
}

type mcpClientInfo struct {
	Name            string `json:"name"`
	Version         string `json:"version,omitempty"`
	ProtocolVersion string `json:"protocolVersion"`
	Method          string `json:"method"`
	LastSeen        string `json:"lastSeen"`
}

type Server struct {
	cfg       *config.State
	tools     *tools.Registry
	oauth     *security.OAuthStore
	tunnel    *tunnel.Manager
	startedAt time.Time

	mu             sync.Mutex
	sseSessions    map[string]*sseSession
	mcpSessions    map[string]time.Time
	sessionClients map[string]string
	lastClientName string
	mcpClients     map[string]mcpClientInfo
	inFlight       map[string]context.CancelFunc
	remoteSessions map[string]time.Time
	loginFailures  map[string]loginFailureWindow
	webauthnReg    map[string]webauthnChallenge
	webauthnLogin  map[string]webauthnChallenge
}

func New(cfg *config.State, reg *tools.Registry, oauth *security.OAuthStore, tun *tunnel.Manager) *Server {
	return &Server{
		cfg:            cfg,
		tools:          reg,
		oauth:          oauth,
		tunnel:         tun,
		startedAt:      time.Now(),
		sseSessions:    make(map[string]*sseSession),
		mcpSessions:    make(map[string]time.Time),
		sessionClients: make(map[string]string),
		mcpClients:     make(map[string]mcpClientInfo),
		inFlight:       make(map[string]context.CancelFunc),
		remoteSessions: make(map[string]time.Time),
		loginFailures:  make(map[string]loginFailureWindow),
		webauthnReg:    make(map[string]webauthnChallenge),
		webauthnLogin:  make(map[string]webauthnChallenge),
	}
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	pathToken := ""
	if strings.HasPrefix(path, "/mcp/") {
		rest := strings.TrimPrefix(path, "/mcp/")
		if rest != "" && !strings.Contains(rest, "/") {
			if decoded, err := url.PathUnescape(rest); err == nil {
				pathToken = decoded
			} else {
				pathToken = rest
			}
			path = "/mcp"
		}
	}

	snap := s.cfg.Snapshot()

	// Hardening against browser-to-localhost CSRF / Private Network Access / DNS rebinding.
	if strings.EqualFold(r.Header.Get("Access-Control-Request-Private-Network"), "true") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if !s.hostAllowed(r.Host, snap.Port, snap.PublicURL) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if security.IsLoopbackHost(r.Host, snap.Port) &&
		r.Method != http.MethodGet && r.Method != http.MethodHead &&
		r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		w.WriteHeader(http.StatusForbidden)
		return
	}

	// Security headers on all responses.
	w.Header().Set("X-Content-Type-Options", "nosniff")

	// CORS only on MCP / discovery / public icon endpoints — never on /api/* or /oauth/*.
	corsPath := path == "/mcp" || path == "/sse" || path == "/messages" || strings.HasPrefix(path, "/.well-known/") || isIconPath(path)
	if corsPath {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS, DELETE, HEAD")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Mcp-Session-Id, x-mcp-gate-token, mcp-protocol-version, mcp-method, mcp-name, *")
		w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id, *")
		w.Header().Set("Access-Control-Max-Age", "86400")
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	isLocal := security.IsLocalAdminRequest(r, snap.Port)
	isRemoteSession := false

	if path == "/dashboard/login" {
		if !snap.RemoteDashboard && !isLocal {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
			return
		}
		if r.Method == http.MethodPost {
			s.handleRemoteLogin(w, r)
			return
		}
		if r.Method == http.MethodGet {
			serveRemoteLoginPage(w, http.StatusOK, "", len(snap.Passkeys) > 0)
			return
		}
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	if path == "/dashboard/passkey/login/begin" && r.Method == http.MethodPost {
		if !snap.RemoteDashboard && !isLocal {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
			return
		}
		s.handlePasskeyLoginBegin(w, r)
		return
	}
	if path == "/dashboard/passkey/login/finish" && r.Method == http.MethodPost {
		if !snap.RemoteDashboard && !isLocal {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
			return
		}
		s.handlePasskeyLoginFinish(w, r)
		return
	}
	if path == "/dashboard/logout" && r.Method == http.MethodPost {
		if !snap.RemoteDashboard && !isLocal {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
			return
		}
		s.handleRemoteLogout(w, r)
		return
	}

	isAdminRoute := path == "/" || path == "/dashboard" || path == "/dashboard/style.css" || path == "/dashboard/app.mjs" || path == "/dashboard/remote-auth.mjs" || strings.HasPrefix(path, "/dashboard/kit/") || strings.HasPrefix(path, "/dashboard/vendor/") || strings.HasPrefix(path, "/api/")
	if isAdminRoute {
		if !isLocal {
			if path == "/" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
				servePublicRoot(w, r)
				return
			}
			if !snap.RemoteDashboard {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
				return
			}
			if !s.isRemoteSessionValid(r) {
				if path == "/dashboard" && r.Method == http.MethodGet {
					serveRemoteLoginPage(w, http.StatusOK, "", len(snap.Passkeys) > 0)
					return
				}
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
				return
			}
			isRemoteSession = true
		}
		if strings.HasPrefix(path, "/api/") && !security.SafeEqual(r.Header.Get("X-MCP-Gate-Admin"), s.cfg.AdminSecret) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
			return
		}
	} else if !isPublicPath(path) && !s.authorized(r, pathToken) {
		if path == "/mcp" {
			base := s.baseURL(r, snap.PublicURL)
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource"`, base))
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return
	}

	switch {
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && path == "/favicon.ico":
		serveIcon(w, r, "image/x-icon", dashboard.FaviconICO)
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && path == "/favicon.svg":
		serveIcon(w, r, "image/svg+xml", dashboard.IconSVG)
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && path == "/favicon-32x32.png":
		serveIcon(w, r, "image/png", dashboard.Favicon32PNG)
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && (path == "/icon.png" || path == "/apple-touch-icon.png"):
		serveIcon(w, r, "image/png", dashboard.IconPNG)
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && path == "/icon-512.png":
		serveIcon(w, r, "image/png", dashboard.Icon512PNG)
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && path == "/site.webmanifest":
		serveIcon(w, r, "application/manifest+json", []byte(siteWebManifest))
	case path == "/.well-known/oauth-authorization-server" || path == "/.well-known/openid-configuration":
		s.handleOAuthMeta(w, r, snap.PublicURL)
	case path == "/.well-known/oauth-protected-resource" || strings.HasPrefix(path, "/.well-known/oauth-protected-resource/"):
		s.handleProtectedResource(w, r, path, snap.PublicURL)
	case path == "/oauth/register" && r.Method == http.MethodPost:
		s.handleOAuthRegister(w, r)
	case path == "/oauth/authorize" && r.Method == http.MethodGet:
		s.handleOAuthAuthorizeGet(w, r, snap.PublicURL)
	case path == "/oauth/authorize" && r.Method == http.MethodPost:
		s.handleOAuthAuthorizePost(w, r)
	case path == "/oauth/token" && r.Method == http.MethodPost:
		s.handleOAuthToken(w, r)

	case r.Method == http.MethodGet && (path == "/" || path == "/dashboard"):
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		body := strings.Replace(dashboard.HTML, "__MCP_GATE_ADMIN__", s.cfg.AdminSecret, 1)
		_, _ = io.WriteString(w, body)
	case r.Method == http.MethodGet && path == "/dashboard/style.css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.WriteString(w, dashboard.CSS)
	case r.Method == http.MethodGet && path == "/dashboard/app.mjs":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.WriteString(w, dashboard.AppMJS)
	case r.Method == http.MethodGet && path == "/dashboard/remote-auth.mjs":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.WriteString(w, dashboard.RemoteAuthMJS)
	case r.Method == http.MethodGet && (strings.HasPrefix(path, "/dashboard/kit/") || strings.HasPrefix(path, "/dashboard/vendor/")):
		rel := strings.TrimPrefix(path, "/dashboard/")
		data, err := fs.ReadFile(dashboard.Assets, rel)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(rel, ".mjs") {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		} else if strings.HasSuffix(rel, ".css") {
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		} else if ct := mime.TypeByExtension(rel); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(data)
	case r.Method == http.MethodGet && path == "/api/dashboard":
		writeJSON(w, http.StatusOK, s.dashboardData(isRemoteSession))
	case r.Method == http.MethodGet && path == "/api/status":
		d := s.dashboardData(isRemoteSession)
		writeJSON(w, http.StatusOK, map[string]any{
			"status":      d["status"],
			"project":     d["project"],
			"toolsCount":  d["toolsCount"],
			"sseSessions": d["sseSessions"],
			"uptimeSec":   d["uptimeSec"],
		})
	case r.Method == http.MethodPost && path == "/api/set-project":
		s.handleSetProject(w, r)
	case r.Method == http.MethodPost && path == "/api/workspaces":
		s.handleAddWorkspace(w, r)
	case r.Method == http.MethodPost && path == "/api/workspaces/remove":
		s.handleRemoveWorkspace(w, r)
	case r.Method == http.MethodPost && path == "/api/recents/remove":
		s.handleRemoveRecent(w, r)
	case r.Method == http.MethodPost && path == "/api/skills-dirs":
		s.handleAddSkillsDir(w, r)
	case r.Method == http.MethodPost && path == "/api/skills-dirs/remove":
		s.handleRemoveSkillsDir(w, r)
	case r.Method == http.MethodPost && path == "/api/set-tunnel":
		s.handleSetTunnel(w, r)
	case r.Method == http.MethodGet && path == "/api/settings":
		writeJSON(w, http.StatusOK, map[string]any{
			"readOnly":        snap.ReadOnly,
			"shellEnabled":    snap.ShellEnabled,
			"lspEnabled":      snap.LSPEnabled,
			"remoteDashboard": snap.RemoteDashboard,
			"allowRawShell":   snap.AllowRawShell,
			"skipJail":        snap.SkipJail,
			"allowedCommands": snap.AllowedCommands,
		})
	case r.Method == http.MethodPost && path == "/api/settings":
		s.handleUpdateSettings(w, r)
	case r.Method == http.MethodPost && path == "/api/dashboard-password":
		s.handleSetDashboardPassword(w, r)
	case r.Method == http.MethodPost && path == "/api/passkeys/register/begin":
		s.handlePasskeyRegisterBegin(w, r)
	case r.Method == http.MethodPost && path == "/api/passkeys/register/finish":
		s.handlePasskeyRegisterFinish(w, r)
	case r.Method == http.MethodPost && path == "/api/passkeys/remove":
		s.handlePasskeyRemove(w, r)
	case r.Method == http.MethodPost && path == "/api/stop-job":
		s.handleStopJob(w, r)
	case r.Method == http.MethodPost && path == "/api/oauth/revoke":
		s.handleOAuthRevoke(w, r)

	case r.Method == http.MethodPost && path == "/call":
		s.handleConvenienceCall(w, r)
	case path == "/mcp" && r.Method == http.MethodPost:
		s.handleMCPPost(w, r)
	case path == "/mcp" && r.Method == http.MethodGet:
		s.handleMCPGet(w, r)
	case path == "/mcp" && r.Method == http.MethodDelete:
		s.handleMCPDelete(w, r)
	case path == "/sse" && r.Method == http.MethodGet:
		s.handleSSE(w, r)
	case path == "/messages" && r.Method == http.MethodPost:
		s.handleMessages(w, r)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
	}
}

func isIconPath(path string) bool {
	switch path {
	case "/favicon.ico", "/favicon.svg", "/favicon-32x32.png", "/icon.png", "/icon-512.png", "/apple-touch-icon.png", "/site.webmanifest":
		return true
	}
	return false
}

const siteWebManifest = `{
  "name": "MCP Gate",
  "short_name": "MCP Gate",
  "start_url": "/",
  "display": "standalone",
  "background_color": "#0a0a0a",
  "theme_color": "#0a0a0a",
  "icons": [
    {
      "src": "/icon.png",
      "sizes": "192x192",
      "type": "image/png"
    },
    {
      "src": "/icon-512.png",
      "sizes": "512x512",
      "type": "image/png"
    }
  ]
}
`

func serveIcon(w http.ResponseWriter, r *http.Request, contentType string, data []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

const publicRootHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>MCP Gate</title>
<meta property="og:title" content="MCP Gate">
<meta property="og:image" content="/icon-512.png">
<link rel="manifest" href="/site.webmanifest">
<link rel="icon" type="image/png" sizes="32x32" href="/favicon-32x32.png">
<link rel="icon" type="image/png" sizes="192x192" href="/icon.png">
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
<link rel="shortcut icon" href="/favicon.ico">
<link rel="apple-touch-icon" href="/apple-touch-icon.png">
</head>
<body>MCP Gate</body>
</html>
`

func servePublicRoot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, publicRootHTML)
	}
}

func isPublicPath(path string) bool {
	if isIconPath(path) {
		return true
	}
	switch path {
	case "/.well-known/oauth-authorization-server",
		"/.well-known/openid-configuration",
		"/.well-known/oauth-protected-resource",
		"/oauth/register",
		"/oauth/authorize",
		"/oauth/token":
		return true
	}
	return strings.HasPrefix(path, "/.well-known/oauth-protected-resource/")
}

func (s *Server) hostAllowed(host string, port int, publicURL string) bool {
	if security.IsLoopbackHost(host, port) {
		return true
	}
	if publicURL != "" {
		if u, err := url.Parse(publicURL); err == nil {
			return strings.EqualFold(host, u.Host)
		}
	}
	return false
}

func (s *Server) baseURL(r *http.Request, publicURL string) string {
	if publicURL != "" {
		return strings.TrimRight(publicURL, "/")
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if proto == "" {
		proto = "http"
	}
	return proto + "://" + r.Host
}

func (s *Server) authorized(r *http.Request, pathToken string) bool {
	master := s.cfg.GetToken()
	if master == "" {
		return false
	}
	given := ""
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "Bearer ") {
		given = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	} else if h := r.Header.Get("X-MCP-Gate-Token"); h != "" {
		given = strings.TrimSpace(h)
	} else if q := r.URL.Query().Get("token"); q != "" {
		given = q
	} else if pathToken != "" {
		given = pathToken
	}
	if given == "" {
		return false
	}
	if security.SafeEqual(given, master) {
		return true
	}
	if sid := r.URL.Query().Get("sessionId"); sid != "" {
		s.mu.Lock()
		sess := s.sseSessions[sid]
		s.mu.Unlock()
		if sess != nil && security.SafeEqual(given, sess.token) {
			return true
		}
	}
	return s.oauth.ValidateAccessToken(given)
}

func (s *Server) dashboardData(isRemoteSession bool) map[string]any {
	snap := s.cfg.Snapshot()
	stats := s.tools.Stats()
	tok := s.cfg.GetToken()
	var mcpURL, localMcpURL string
	if snap.PublicURL != "" {
		mcpURL = fmt.Sprintf("%s/mcp/%s", snap.PublicURL, tok)
	}
	localMcpURL = fmt.Sprintf("http://127.0.0.1:%d/mcp/%s", snap.Port, tok)

	s.mu.Lock()
	sseCount := len(s.sseSessions)
	s.mu.Unlock()

	return map[string]any{
		"status":               "online",
		"version":              snap.Version,
		"project":              snap.ProjectRoot,
		"workspaces":           snap.Workspaces,
		"workspaceRequired":    len(snap.Workspaces) > 1,
		"skillsDirs":           snap.SkillsDirs,
		"skillsCount":          len(s.tools.DiscoverSkills()),
		"recentProjects":       snap.RecentProjects,
		"readOnly":             snap.ReadOnly,
		"shellEnabled":         snap.ShellEnabled,
		"lspEnabled":           snap.LSPEnabled,
		"remoteDashboard":      snap.RemoteDashboard,
		"hasDashboardPassword": snap.HasDashboardPassword,
		"passkeys":             snap.Passkeys,
		"isRemoteSession":      isRemoteSession,
		"lspActive":            s.tools.LSPActiveStatus(),
		"lspAvailable":         s.tools.LSPAvailableServers(),
		"allowRawShell":        snap.AllowRawShell,
		"skipJail":             snap.SkipJail,
		"allowedCommands":      snap.AllowedCommands,
		"toolsCount":           s.tools.Count(),
		"toolNames":            s.tools.Names(),
		"sseSessions":          sseCount,
		"uptimeSec":            int64(time.Since(s.startedAt).Seconds()),
		"startedAt":            s.startedAt.UTC().Format(time.RFC3339),
		"totalCalls":           stats.TotalCalls,
		"totalErrors":          stats.TotalErrors,
		"totalRespBytes":       stats.TotalResponseBytes,
		"totalTruncated":       stats.TotalTruncated,
		"byTool":               stats.ByTool,
		"recentCalls":          stats.RecentCalls,
		"jobs":                 s.tools.ListJobs(),
		"publicUrl":            snap.PublicURL,
		"staticPublicUrl":      snap.StaticPublicURL,
		"cloudflareTunnel":     snap.CloudflareTunnel,
		"configFile":           s.cfg.ConfigFile,
		"tunnelMode":           snap.TunnelMode,
		"tunnelError":          snap.TunnelError,
		"mcpUrl":               mcpURL,
		"localMcpUrl":          localMcpURL,
		"oauthClients":         s.oauth.ListClients(),
		"oauthPending":         s.oauth.ListPendingRequests(),
		"mcpClients":           s.listMCPClients(),
	}
}

func (s *Server) recordMCPClient(name, version, protocolVersion, method string) {
	s.recordMCPClientOnce(name, version, protocolVersion, method)
}

// recordMCPClientOnce records a client observation and returns true if this
// (name, protocolVersion, method) tuple was not previously recorded.
func (s *Server) recordMCPClientOnce(name, version, protocolVersion, method string) bool {
	if name == "" {
		name = "unknown"
	}
	key := name + "@" + protocolVersion + ":" + method
	s.mu.Lock()
	_, exists := s.mcpClients[key]
	s.mcpClients[key] = mcpClientInfo{
		Name:            name,
		Version:         version,
		ProtocolVersion: protocolVersion,
		Method:          method,
		LastSeen:        time.Now().UTC().Format(time.RFC3339),
	}
	s.mu.Unlock()
	return !exists
}

func sanitizeLogVal(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func extractMetaProtocolVersion(params json.RawMessage) string {
	if len(params) == 0 {
		return ""
	}
	var wrap struct {
		Meta map[string]any `json:"_meta"`
	}
	if err := json.Unmarshal(params, &wrap); err != nil || wrap.Meta == nil {
		return ""
	}
	if v, ok := wrap.Meta["io.modelcontextprotocol/protocolVersion"].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func (s *Server) listMCPClients() []mcpClientInfo {
	s.mu.Lock()
	out := make([]mcpClientInfo, 0, len(s.mcpClients))
	for _, c := range s.mcpClients {
		out = append(out, c)
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastSeen != out[j].LastSeen {
			return out[i].LastSeen > out[j].LastSeen
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ---------------------------------------------------------------------------
// OAuth 2.0 (Fail-closed: master token approval required!)
// ---------------------------------------------------------------------------

func (s *Server) handleOAuthMeta(w http.ResponseWriter, r *http.Request, publicURL string) {
	base := s.baseURL(r, publicURL)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                base,
		"authorization_endpoint":                base + "/oauth/authorize",
		"token_endpoint":                        base + "/oauth/token",
		"registration_endpoint":                 base + "/oauth/register",
		"scopes_supported":                      []string{"mcp"},
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_post", "client_secret_basic", "none"},
	})
}

func (s *Server) handleProtectedResource(w http.ResponseWriter, r *http.Request, path, publicURL string) {
	base := s.baseURL(r, publicURL)
	suffix := strings.TrimPrefix(path, "/.well-known/oauth-protected-resource")
	if suffix == "" {
		suffix = "/mcp"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 base + suffix,
		"authorization_servers":    []string{base},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{"mcp"},
	})
}

func remoteRateKey(r *http.Request) string {
	// Used strictly for rate-limit bucketing (never for authentication).
	if cf := strings.TrimSpace(r.Header.Get("Cf-Connecting-Ip")); cf != "" {
		return cf
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if idx := strings.IndexByte(xff, ','); idx >= 0 {
			return strings.TrimSpace(xff[:idx])
		}
		return xff
	}
	host := r.RemoteAddr
	if idx := strings.LastIndexByte(host, ':'); idx > 0 {
		return host[:idx]
	}
	return host
}

func (s *Server) handleOAuthRegister(w http.ResponseWriter, r *http.Request) {
	var meta struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	body, _ := readBody(r, 65536)
	_ = json.Unmarshal(body, &meta)
	client, secret, err := s.oauth.RegisterClientFrom(remoteRateKey(r), meta.ClientName, meta.RedirectURIs, meta.TokenEndpointAuthMethod)
	if err != nil {
		code := http.StatusBadRequest
		switch err.Error() {
		case "rate_limited", "too_many_clients":
			code = http.StatusTooManyRequests
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	out := map[string]any{
		"client_id":                  client.ClientID,
		"client_id_issued_at":        client.CreatedAt / 1000,
		"client_secret_expires_at":   0,
		"redirect_uris":              client.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": client.AuthMethod,
		"scope":                      "mcp",
	}
	if secret != "" {
		out["client_secret"] = secret
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) handleOAuthAuthorizeGet(w http.ResponseWriter, r *http.Request, publicURL string) {
	q := r.URL.Query()
	redirectURI := q.Get("redirect_uri")
	if redirectURI == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "redirect_uri is required"})
		return
	}
	issuer := s.baseURL(r, publicURL)
	req, err := s.oauth.CreateAuthRequest(
		q.Get("client_id"),
		redirectURI,
		q.Get("response_type"),
		q.Get("state"),
		q.Get("code_challenge"),
		q.Get("code_challenge_method"),
		q.Get("scope"),
		issuer,
	)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": err.Error()})
		return
	}
	renderConsentPage(w, req, "")
}

func (s *Server) handleOAuthAuthorizePost(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r, 16384)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	reqID := form.Get("request_id")
	action := form.Get("action")
	if action == "deny" {
		target, err := s.oauth.DenyAuthRequest(reqID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}
	target, err := s.oauth.ApproveAuthRequest(reqID, form.Get("master_token"), s.cfg.GetToken(), false)
	if err != nil {
		if err.Error() == "invalid master token" && !s.oauth.AllowAuthAttempt(remoteRateKey(r)) {
			renderOAuthMessagePage(w, http.StatusTooManyRequests, "Too Many Attempts", "Rate limited. Wait a minute before trying again.", false)
			return
		}
		renderOAuthMessagePage(w, http.StatusUnauthorized, "Authorization Failed", err.Error(), true)
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (s *Server) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	body, _ := readBody(r, 65536)
	form, _ := url.ParseQuery(string(body))
	clientID := form.Get("client_id")
	clientSecret := form.Get("client_secret")
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Basic ") {
		if decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(auth, "Basic ")); err == nil {
			parts := strings.SplitN(string(decoded), ":", 2)
			if clientID == "" && len(parts) >= 1 {
				clientID = parts[0]
			}
			if clientSecret == "" && len(parts) == 2 {
				clientSecret = parts[1]
			}
		}
	}
	grantType := form.Get("grant_type")
	if grantType == "" {
		grantType = "authorization_code"
	}
	var (
		tok map[string]any
		err error
	)
	switch grantType {
	case "refresh_token":
		tok, err = s.oauth.RefreshToken(form.Get("refresh_token"), clientID, clientSecret)
	case "authorization_code":
		tok, err = s.oauth.ExchangeCode(form.Get("code"), clientID, clientSecret, form.Get("redirect_uri"), form.Get("code_verifier"))
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_grant", "error_description": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, tok)
}

const oauthPageCSS = `:root{color-scheme:light;--background:#ffffff;--foreground:#0a0a0a;--card:#ffffff;--primary:#0a0a0a;--primary-foreground:#fafafa;--secondary:#f4f4f5;--secondary-foreground:#18181b;--muted-foreground:#71717a;--status-danger:#b91c1c;--border:#e4e4e7;--input:#d4d4d8;--ring:#18181b;--radius:0.5rem}` +
	`@media (prefers-color-scheme:dark){:root{color-scheme:dark;--background:#0a0a0a;--foreground:#fafafa;--card:#0a0a0a;--primary:#fafafa;--primary-foreground:#0a0a0a;--secondary:#1c1c1e;--secondary-foreground:#fafafa;--muted-foreground:#a1a1aa;--status-danger:#f87171;--border:#262626;--input:#2e2e32;--ring:#d4d4d8}}` +
	`*{box-sizing:border-box}` +
	`body{font-family:Inter,ui-sans-serif,system-ui,-apple-system,Segoe UI,Roboto,sans-serif;background:var(--background);color:var(--foreground);display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0;padding:16px;-webkit-font-smoothing:antialiased}` +
	`.card{background:var(--card);border:1px solid var(--border);border-radius:var(--radius);padding:24px;max-width:440px;width:100%}` +
	`h2{margin:0 0 10px;font-size:18px;font-weight:700;letter-spacing:-0.02em}` +
	`p{font-size:13px;color:var(--muted-foreground);margin:0 0 14px;line-height:1.5}` +
	`strong{color:var(--foreground)}` +
	`code{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;word-break:break-all}` +
	`.err{color:var(--status-danger)}` +
	`label{display:block;font-size:12px;color:var(--muted-foreground);margin-bottom:6px}` +
	`input[type=password]{width:100%;padding:10px 11px;border-radius:calc(var(--radius) - 2px);border:1px solid var(--input);background:var(--background);color:var(--foreground);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:13px;margin-bottom:14px}` +
	`input[type=password]:focus-visible{outline:2px solid var(--ring);outline-offset:1px}` +
	`.actions{display:flex;gap:8px}` +
	`button{padding:10px 14px;border-radius:calc(var(--radius) - 2px);font-size:13px;font-weight:600;cursor:pointer;transition:opacity .15s,border-color .15s}` +
	`button:focus-visible{outline:2px solid var(--ring);outline-offset:1px}` +
	`.primary{flex:1;border:1px solid var(--primary);background:var(--primary);color:var(--primary-foreground)}` +
	`.primary:hover{opacity:.88}` +
	`.secondary{border:1px solid var(--border);background:var(--secondary);color:var(--secondary-foreground)}` +
	`.secondary:hover{border-color:var(--ring)}` +
	`a{color:var(--foreground);text-decoration:underline;text-underline-offset:3px}`

func renderOAuthMessagePage(w http.ResponseWriter, status int, title, msg string, showBack bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)
	backHTML := ""
	if showBack {
		backHTML = `<p style="margin-bottom:0;"><a href="javascript:history.back()">Go back and try again</a></p>`
	}
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<link rel="icon" type="image/svg+xml" href="/favicon.svg"><link rel="icon" href="/favicon.ico">
<title>%s — mcp-gate</title><style>%s</style></head>
<body><div class="card"><h2>%s</h2><p class="err">%s</p>%s</div></body></html>`,
		html.EscapeString(title),
		oauthPageCSS,
		html.EscapeString(title),
		html.EscapeString(msg),
		backHTML,
	)
}

func renderConsentPage(w http.ResponseWriter, req security.OAuthAuthRequest, errMsg string) {
	name := req.ClientName
	if name == "" {
		name = req.ClientID
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	errHTML := ""
	if errMsg != "" {
		errHTML = fmt.Sprintf(`<p class="err">%s</p>`, html.EscapeString(errMsg))
	}
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<link rel="icon" type="image/svg+xml" href="/favicon.svg"><link rel="icon" href="/favicon.ico">
<title>Authorize mcp-gate</title><style>%s</style></head>
<body>
<form method="POST" action="/oauth/authorize" class="card">
  <h2>Authorize AI Client</h2>
  <p>Client <strong>%s</strong> requests access to your local mcp-gate workspace.<br>Redirect URI: <code>%s</code></p>
  %s
  <input type="hidden" name="request_id" value="%s">
  <label for="master_token">Enter your mcp-gate Master Token (from <code>~/.config/mcp-gate/token</code> or dashboard):</label>
  <input id="master_token" type="password" name="master_token" placeholder="Master token" autocomplete="off">
  <div class="actions">
    <button type="submit" name="action" value="approve" class="primary">Approve Access</button>
    <button type="submit" name="action" value="deny" class="secondary">Deny</button>
  </div>
</form></body></html>`,
		oauthPageCSS,
		html.EscapeString(name),
		html.EscapeString(req.RedirectURI),
		errHTML,
		html.EscapeString(req.ID),
	)
}

// ---------------------------------------------------------------------------
// Dashboard Admin APIs
// ---------------------------------------------------------------------------

func (s *Server) handleSetProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	raw, _ := readBody(r, 65536)
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
		return
	}
	p, err := s.cfg.SetProject(body.Path)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "project": p, "workspaces": s.cfg.ListWorkspaces()})
}

func (s *Server) handleAddWorkspace(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	raw, _ := readBody(r, 65536)
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
		return
	}
	ws, err := s.cfg.AddWorkspace(body.Name, body.Path, false)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "workspace": ws, "workspaces": s.cfg.ListWorkspaces()})
}

func (s *Server) handleRemoveWorkspace(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	raw, _ := readBody(r, 16384)
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
		return
	}
	if err := s.cfg.RemoveWorkspace(body.Name); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "workspaces": s.cfg.ListWorkspaces()})
}

func (s *Server) handleRemoveRecent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	raw, _ := readBody(r, 16384)
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
		return
	}
	if err := s.cfg.RemoveRecent(body.Path); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	snap := s.cfg.Snapshot()
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "recentProjects": snap.RecentProjects})
}

func (s *Server) handleAddSkillsDir(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	raw, _ := readBody(r, 65536)
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
		return
	}
	abs, err := s.cfg.AddSkillsDir(body.Path)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	s.notifySkillCatalogChanged()
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "path": abs, "skillsDirs": s.cfg.GetSkillsDirs()})
}

func (s *Server) handleRemoveSkillsDir(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	raw, _ := readBody(r, 65536)
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
		return
	}
	if err := s.cfg.RemoveSkillsDir(body.Path); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	s.notifySkillCatalogChanged()
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "skillsDirs": s.cfg.GetSkillsDirs()})
}

func (s *Server) notifySkillCatalogChanged() {
	s.broadcastNotification("notifications/tools/list_changed")
	s.broadcastNotification("notifications/resources/list_changed")
	s.broadcastNotification("notifications/prompts/list_changed")
}

func (s *Server) broadcastNotification(method string) {
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	})
	if err != nil {
		return
	}
	msg := string(payload)
	s.mu.Lock()
	sessions := make([]*sseSession, 0, len(s.sseSessions))
	for _, sess := range s.sseSessions {
		sessions = append(sessions, sess)
	}
	s.mu.Unlock()
	for _, sess := range sessions {
		select {
		case sess.ch <- msg:
		default:
		}
	}
}

func (s *Server) handleSetTunnel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mode             *string `json:"mode"`
		PublicURL        *string `json:"publicUrl"`
		CloudflareTunnel *string `json:"cloudflareTunnel"`
	}
	raw, _ := readBody(r, 16384)
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
		return
	}
	if err := s.cfg.SetTunnelConfig(body.Mode, body.PublicURL, body.CloudflareTunnel); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	snap := s.cfg.Snapshot()
	err := s.tunnel.Start(snap.TunnelMode)
	snap = s.cfg.Snapshot()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"success":          false,
			"tunnelMode":       snap.TunnelMode,
			"staticPublicUrl":  snap.StaticPublicURL,
			"cloudflareTunnel": snap.CloudflareTunnel,
			"error":            err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":          true,
		"tunnelMode":       snap.TunnelMode,
		"publicUrl":        snap.PublicURL,
		"staticPublicUrl":  snap.StaticPublicURL,
		"cloudflareTunnel": snap.CloudflareTunnel,
	})
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ReadOnly             *bool    `json:"readOnly"`
		ShellEnabled         *bool    `json:"shellEnabled"`
		LSPEnabled           *bool    `json:"lspEnabled"`
		RemoteDashboard      *bool    `json:"remoteDashboard"`
		AllowRawShell        *bool    `json:"allowRawShell"`
		SkipJail             *bool    `json:"skipJail"`
		AllowedCommands      []string `json:"allowedCommands"`
		ResetAllowedCommands bool     `json:"resetAllowedCommands"`
	}
	raw, _ := readBody(r, 65536)
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
		return
	}
	if body.ResetAllowedCommands {
		body.AllowedCommands = config.DefaultAllowedCommands
	}
	s.cfg.UpdateSettings(body.ReadOnly, body.ShellEnabled, body.AllowRawShell, body.SkipJail, body.AllowedCommands)
	if body.LSPEnabled != nil {
		s.cfg.SetLSPEnabled(*body.LSPEnabled)
		if !*body.LSPEnabled {
			s.tools.StopAllLSP()
		}
	}
	if body.RemoteDashboard != nil {
		s.cfg.SetRemoteDashboard(*body.RemoteDashboard)
		if !*body.RemoteDashboard {
			s.revokeAllRemoteSessions()
		}
	}
	snap := s.cfg.Snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"success":         true,
		"readOnly":        snap.ReadOnly,
		"shellEnabled":    snap.ShellEnabled,
		"lspEnabled":      snap.LSPEnabled,
		"remoteDashboard": snap.RemoteDashboard,
		"allowRawShell":   snap.AllowRawShell,
		"skipJail":        snap.SkipJail,
		"allowedCommands": snap.AllowedCommands,
	})
}

func (s *Server) handleStopJob(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	raw, _ := readBody(r, 16384)
	_ = json.Unmarshal(raw, &body)
	if !s.tools.StopJobByID(body.ID) {
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown job"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) handleOAuthRevoke(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ClientID string `json:"clientId"`
	}
	raw, _ := readBody(r, 16384)
	_ = json.Unmarshal(raw, &body)
	if !s.oauth.RevokeClient(body.ClientID) {
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown client"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

// ---------------------------------------------------------------------------
// MCP JSON-RPC & SSE
// ---------------------------------------------------------------------------

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (s *Server) handleRPC(ctx context.Context, baseURL string, msg rpcMsg) map[string]any {
	reply := func(result any) map[string]any {
		return map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result}
	}
	fail := func(code int, message string) map[string]any {
		return map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": code, "message": message}}
	}

	switch msg.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
			ClientInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		reqPV := strings.TrimSpace(p.ProtocolVersion)
		pv := reqPV
		if pv == "" {
			pv = "2025-03-26"
		}
		clientName := strings.TrimSpace(p.ClientInfo.Name)
		clientVer := strings.TrimSpace(p.ClientInfo.Version)
		s.recordMCPClient(clientName, clientVer, pv, "initialize")
		if clientName != "" {
			s.mu.Lock()
			s.lastClientName = clientName
			if sid := rpcSessionID(ctx); sid != "" {
				s.sessionClients[sid] = clientName
			}
			s.mu.Unlock()
		}
		log.Printf("[mcp] initialize client=%s version=%s protocolVersion=%s", clientName, clientVer, pv)
		res := map[string]any{
			"protocolVersion": pv,
			"capabilities": map[string]any{
				"tools":     map[string]any{"listChanged": true},
				"resources": map[string]any{"listChanged": true},
				"prompts":   map[string]any{"listChanged": true},
			},
			"serverInfo": map[string]any{
				"name":    "mcp-gate",
				"title":   "MCP Gate",
				"version": config.BuildVersion(),
			},
		}
		if inst := s.tools.SkillInstructions(); inst != "" {
			res["instructions"] = inst
		}
		return reply(res)
	case "notifications/initialized":
		return nil
	case "notifications/cancelled":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
			Reason    string          `json:"reason"`
		}
		if err := json.Unmarshal(msg.Params, &p); err == nil {
			s.cancelInFlight(p.RequestID)
		}
		return nil
	case "ping":
		return reply(map[string]any{})
	case "resources/list":
		skills := s.tools.DiscoverSkills()
		resources := make([]map[string]any, 0, len(skills))
		for _, sk := range skills {
			resources = append(resources, map[string]any{
				"uri":         "skill://" + url.PathEscape(sk.Name) + "/SKILL.md",
				"name":        sk.Name,
				"description": sk.Description,
				"mimeType":    "text/markdown",
			})
		}
		return reply(map[string]any{"resources": resources})
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(msg.Params, &p); err != nil || !strings.HasPrefix(p.URI, "skill://") {
			return fail(-32602, "Invalid resource URI (expected skill://<name>[/<file>])")
		}
		rest := strings.TrimPrefix(p.URI, "skill://")
		namePart, filePart, _ := strings.Cut(rest, "/")
		name, err := url.PathUnescape(namePart)
		if err != nil || strings.TrimSpace(name) == "" {
			return fail(-32602, "Invalid skill name in resource URI")
		}
		relFile := "SKILL.md"
		if filePart != "" {
			if unesc, uerr := url.PathUnescape(filePart); uerr == nil {
				relFile = unesc
			} else {
				return fail(-32602, "Invalid file path in resource URI")
			}
		}
		text, _, rel, err := s.tools.ReadSkill(name, relFile)
		if err != nil {
			return fail(-32002, err.Error())
		}
		if len(text) > tools.MaxSliceBytes {
			cut := tools.MaxSliceBytes
			for cut > 0 && (text[cut]&0xC0) == 0x80 {
				cut--
			}
			text = text[:cut] + "\n... [truncated]"
		}
		return reply(map[string]any{
			"contents": []map[string]any{{
				"uri":      p.URI,
				"mimeType": skillMimeType(rel),
				"text":     text,
			}},
		})
	case "prompts/list":
		skills := s.tools.DiscoverSkills()
		prompts := make([]map[string]any, 0, len(skills))
		for _, sk := range skills {
			prompts = append(prompts, map[string]any{
				"name":        sk.Name,
				"description": sk.Description,
				"arguments": []map[string]any{{
					"name":        "task",
					"description": "Optional task context to apply this skill to.",
					"required":    false,
				}},
			})
		}
		return reply(map[string]any{"prompts": prompts})
	case "prompts/get":
		var p struct {
			Name      string            `json:"name"`
			Arguments map[string]string `json:"arguments"`
		}
		if err := json.Unmarshal(msg.Params, &p); err != nil || strings.TrimSpace(p.Name) == "" {
			return fail(-32602, "Invalid prompts/get params (name is required)")
		}
		text, meta, _, err := s.tools.ReadSkill(p.Name, "SKILL.md")
		if err != nil {
			return fail(-32602, err.Error())
		}
		msgText := text
		if task := strings.TrimSpace(p.Arguments["task"]); task != "" {
			msgText += "\n\n---\nTask:\n" + task
		}
		return reply(map[string]any{
			"description": meta.Description,
			"messages": []map[string]any{{
				"role": "user",
				"content": map[string]any{
					"type": "text",
					"text": msgText,
				},
			}},
		})
	case "server/discover":
		cname := extractMetaClientName(msg.Params)
		return reply(s.buildServerDiscoverResult(cname))
	case "tools/list":
		return reply(map[string]any{"tools": s.tools.List()})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return reply(map[string]any{
				"content": []map[string]any{{"type": "text", "text": "Error: invalid tools/call params"}},
				"isError": true,
			})
		}
		callCtx, cleanup := s.trackInFlight(ctx, msg.ID)
		defer cleanup()
		if tc := ExtractTraceContext(msg.Params); tc.Traceparent != "" || tc.Tracestate != "" || tc.Baggage != "" {
			callCtx = WithTraceContext(callCtx, tc)
		}
		cname := extractMetaClientName(msg.Params)
		if cname == "" {
			cname = s.resolveClientName(rpcSessionID(ctx), rpcUserAgent(ctx))
		}
		if cname != "" {
			callCtx = tools.WithClientName(callCtx, cname)
		}
		text, err := s.tools.Call(callCtx, p.Name, p.Arguments)
		if err != nil {
			return reply(tools.DualChannelResult("Error: "+err.Error(), true))
		}
		return reply(tools.DualChannelResult(text, false))
	default:
		if strings.HasPrefix(msg.Method, "server/") || msg.Method == "subscriptions/listen" {
			s.recordMCPClient("probe", "", "2026-07-28?", msg.Method)
			log.Printf("[mcp] unsupported method=%s", msg.Method)
		}
		if len(msg.ID) == 0 || string(msg.ID) == "null" {
			return nil
		}
		return fail(-32601, "Method not found: "+msg.Method)
	}
}

func normalizeRPCID(id json.RawMessage) string {
	trimmed := strings.TrimSpace(string(id))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	return trimmed
}

func (s *Server) trackInFlight(ctx context.Context, id json.RawMessage) (context.Context, func()) {
	key := normalizeRPCID(id)
	if key == "" {
		return ctx, func() {}
	}
	cctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.inFlight[key] = cancel
	s.mu.Unlock()
	return cctx, func() {
		s.mu.Lock()
		delete(s.inFlight, key)
		s.mu.Unlock()
		cancel()
	}
}

func (s *Server) cancelInFlight(id json.RawMessage) bool {
	key := normalizeRPCID(id)
	if key == "" {
		return false
	}
	s.mu.Lock()
	cancel := s.inFlight[key]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		return true
	}
	return false
}

func (s *Server) handleConvenienceCall(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	raw, err := readBody(r, MaxBodyBytes)
	if err != nil || json.Unmarshal(raw, &body) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid JSON"})
		return
	}
	callCtx := r.Context()
	if cname := s.resolveClientName("", sanitizeLogVal(r.UserAgent())); cname != "" {
		callCtx = tools.WithClientName(callCtx, cname)
	}
	res, err := s.tools.Call(callCtx, body.Name, body.Arguments)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "result": res})
}

func (s *Server) handleMCPPost(w http.ResponseWriter, r *http.Request) {
	raw, err := readBody(r, MaxBodyBytes)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "Body error"}})
		return
	}
	trimmed := strings.TrimSpace(string(raw))
	isBatch := strings.HasPrefix(trimmed, "[")
	var msgs []rpcMsg
	if isBatch {
		if err := json.Unmarshal(raw, &msgs); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "Parse error"}})
			return
		}
	} else {
		var m rpcMsg
		if err := json.Unmarshal(raw, &m); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "Parse error"}})
			return
		}
		msgs = []rpcMsg{m}
	}

	sessionID := r.Header.Get("Mcp-Session-Id")
	hdrPV := sanitizeLogVal(r.Header.Get("Mcp-Protocol-Version"))
	ua := sanitizeLogVal(r.UserAgent())
	for _, m := range msgs {
		metaPV := sanitizeLogVal(extractMetaProtocolVersion(m.Params))
		method := sanitizeLogVal(m.Method)
		if hdrPV != "" || metaPV != "" {
			pv := metaPV
			if pv == "" {
				pv = hdrPV
			}
			if s.recordMCPClientOnce(ua, "", pv, method) {
				//nolint:gosec // values are CR/LF-stripped and quoted via %q
				log.Printf("[mcp] request method=%q hdrVersion=%q metaVersion=%q hasSession=%v ua=%q", method, hdrPV, metaPV, sessionID != "", ua)
			}
		} else if m.Method != "initialize" {
			if s.recordMCPClientOnce(ua, "", "unspecified", method) {
				//nolint:gosec // values are CR/LF-stripped and quoted via %q
				log.Printf("[mcp] request method=%q hdrVersion=\"\" metaVersion=\"\" hasSession=%v ua=%q", method, sessionID != "", ua)
			}
		}
		if m.Method == "initialize" {
			if sid, err := config.RandomHex(16); err == nil {
				sessionID = sid
				s.mu.Lock()
				s.mcpSessions[sid] = time.Now()
				s.mu.Unlock()
			}
			break
		}
	}

	base := s.baseURL(r, s.cfg.Snapshot().PublicURL)
	clientSessionKey := sessionID
	if clientSessionKey == "" {
		clientSessionKey = r.URL.Query().Get("sessionId")
	}
	reqCtx := withRPCClientMeta(r.Context(), clientSessionKey, ua)
	var outs []map[string]any
	for _, m := range msgs {
		if out := s.handleRPC(reqCtx, base, m); out != nil {
			outs = append(outs, out)
		}
	}
	if len(outs) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var payload any = outs[0]
	if isBatch {
		payload = outs
	}
	data, _ := json.Marshal(payload)

	sseID := r.URL.Query().Get("sessionId")
	if sseID == "" {
		sseID = sessionID
	}
	if sseID != "" {
		s.mu.Lock()
		sess := s.sseSessions[sseID]
		s.mu.Unlock()
		if sess != nil {
			select {
			case sess.ch <- fmt.Sprintf("event: message\ndata: %s\n\n", data):
			default:
			}
		}
	}
	if sessionID != "" {
		w.Header().Set("Mcp-Session-Id", sessionID)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleMCPGet(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":          "online",
			"service":         "mcp-gate",
			"version":         config.BuildVersion(),
			"protocolVersion": "2025-03-26",
			"toolsCount":      s.tools.Count(),
			"tools":           s.tools.Names(),
		})
		return
	}
	s.serveSSE(w, r, true)
}

func (s *Server) handleMCPDelete(w http.ResponseWriter, r *http.Request) {
	if sid := r.Header.Get("Mcp-Session-Id"); sid != "" {
		s.mu.Lock()
		delete(s.mcpSessions, sid)
		delete(s.sessionClients, sid)
		s.mu.Unlock()
	}
	w.WriteHeader(http.StatusOK)
}

type rpcClientMetaKey struct{}

type rpcClientMeta struct {
	sessionID string
	userAgent string
}

func withRPCClientMeta(ctx context.Context, sessionID, userAgent string) context.Context {
	return context.WithValue(ctx, rpcClientMetaKey{}, rpcClientMeta{
		sessionID: strings.TrimSpace(sessionID),
		userAgent: strings.TrimSpace(userAgent),
	})
}

func rpcSessionID(ctx context.Context) string {
	if m, ok := ctx.Value(rpcClientMetaKey{}).(rpcClientMeta); ok {
		return m.sessionID
	}
	return ""
}

func rpcUserAgent(ctx context.Context) string {
	if m, ok := ctx.Value(rpcClientMetaKey{}).(rpcClientMeta); ok {
		return m.userAgent
	}
	return ""
}

func (s *Server) resolveClientName(sid, ua string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sid != "" {
		if name := strings.TrimSpace(s.sessionClients[sid]); name != "" {
			return name
		}
	}
	if name := strings.TrimSpace(s.lastClientName); name != "" {
		return name
	}
	return strings.TrimSpace(ua)
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	s.serveSSE(w, r, false)
}

func (s *Server) serveSSE(w http.ResponseWriter, r *http.Request, mcpEndpoint bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}
	sid, _ := config.RandomHex(16)
	stoken, _ := config.RandomHex(16)
	sess := &sseSession{
		token: stoken,
		ch:    make(chan string, 32),
		done:  make(chan struct{}),
	}
	s.mu.Lock()
	s.sseSessions[sid] = sess
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.sseSessions, sid)
		s.mu.Unlock()
		close(sess.done)
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	if mcpEndpoint {
		proto := r.Header.Get("X-Forwarded-Proto")
		if proto == "" {
			proto = "https"
		}
		host := r.Header.Get("X-Forwarded-Host")
		if host == "" {
			host = r.Host
		}
		_, _ = fmt.Fprintf(w, ": %s\n\n", strings.Repeat(" ", 2048))
		_, _ = fmt.Fprintf(w, "event: endpoint\ndata: %s://%s/mcp?sessionId=%s&token=%s\n\n", proto, host, sid, stoken)
	} else {
		_, _ = fmt.Fprintf(w, "event: endpoint\ndata: /messages?token=%s&sessionId=%s\n\n", stoken, sid)
	}
	flusher.Flush()

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-sess.ch:
			_, _ = io.WriteString(w, msg)
			flusher.Flush()
		case <-ticker.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	sid := r.URL.Query().Get("sessionId")
	raw, err := readBody(r, MaxBodyBytes)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body error"})
		return
	}
	var msg rpcMsg
	if err := json.Unmarshal(raw, &msg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	base := s.baseURL(r, s.cfg.Snapshot().PublicURL)
	out := s.handleRPC(r.Context(), base, msg)
	if out != nil && sid != "" {
		s.mu.Lock()
		sess := s.sseSessions[sid]
		s.mu.Unlock()
		if sess != nil {
			data, _ := json.Marshal(out)
			select {
			case sess.ch <- fmt.Sprintf("event: message\ndata: %s\n\n", data):
			default:
			}
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

func skillMimeType(rel string) string {
	lower := strings.ToLower(rel)
	switch {
	case strings.HasSuffix(lower, ".md"), strings.HasSuffix(lower, ".markdown"):
		return "text/markdown"
	case strings.HasSuffix(lower, ".json"):
		return "application/json"
	case strings.HasSuffix(lower, ".yaml"), strings.HasSuffix(lower, ".yml"):
		return "application/yaml"
	case strings.HasSuffix(lower, ".css"):
		return "text/css"
	case strings.HasSuffix(lower, ".html"), strings.HasSuffix(lower, ".htm"):
		return "text/html"
	case strings.HasSuffix(lower, ".js"), strings.HasSuffix(lower, ".mjs"), strings.HasSuffix(lower, ".cjs"):
		return "text/javascript"
	default:
		return "text/plain"
	}
}

func readBody(r *http.Request, maxBytes int64) ([]byte, error) {
	defer r.Body.Close()
	return io.ReadAll(io.LimitReader(r.Body, maxBytes))
}

func writeJSON(w http.ResponseWriter, status int, obj any) {
	data, err := json.Marshal(obj)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

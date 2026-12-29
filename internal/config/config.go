package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/go-webauthn/webauthn/webauthn"
)

// PasskeyRecord stores a registered WebAuthn passkey credential.
type PasskeyRecord struct {
	ID         string              `json:"id"`
	Name       string              `json:"name"`
	CreatedAt  string              `json:"createdAt"`
	Credential webauthn.Credential `json:"credential"`
}

// PasskeySummary is the safe public view of a passkey for dashboard responses.
type PasskeySummary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"createdAt"`
}

const Version = "0.1.0"

var (
	tokenPattern     = regexp.MustCompile(`^[0-9a-f]{32,}$`)
	workspaceNamePat = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	wsSanitizePat    = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)
)

// Workspace represents a named project root exposed to MCP clients.
type Workspace struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// DefaultAllowedCommands lists practical dev/inspection executables allowed
// when shell is enabled in allowlist mode (no /bin/sh -c).
var DefaultAllowedCommands = []string{
	"go", "gofmt", "golangci-lint",
	"node", "npm", "npx", "pnpm", "bun", "tsc", "eslint", "prettier", "biome",
	"git", "gh", "rg", "fd", "ast-grep",
	"rustc", "cargo",
	"python3", "pytest", "ruff", "mypy",
	"make",
	"ls", "tree", "which", "whereis", "echo", "pwd",
	"head", "tail", "wc", "stat", "file", "diff", "jq", "uname", "whoami", "id",
}

// Persistent holds user preferences saved in ~/.config/mcp-gate/config.json.
// Dangerous toggles (AllowRawShell, SkipJail) are intentionally NOT persisted
// so restarts always fail safe.
type Persistent struct {
	Tunnel                string            `json:"tunnel,omitempty"`
	PublicURL             string            `json:"publicUrl,omitempty"`
	CloudflareTunnel      string            `json:"cloudflareTunnel,omitempty"`
	ReadOnly              bool              `json:"readOnly,omitempty"`
	ShellEnabled          bool              `json:"shellEnabled,omitempty"`
	LSPEnabled            bool              `json:"lspEnabled,omitempty"`
	RemoteDashboard       bool              `json:"remoteDashboard,omitempty"`
	DashboardPasswordHash string            `json:"dashboardPasswordHash,omitempty"`
	WebAuthnUserID        string            `json:"webauthnUserId,omitempty"`
	Passkeys              []PasskeyRecord   `json:"passkeys,omitempty"`
	AllowedCommands       []string          `json:"allowedCommands,omitempty"`
	RecentProjects        []string          `json:"recentProjects,omitempty"`
	Workspaces            map[string]string `json:"workspaces,omitempty"`
	SkillsDirs            []string          `json:"skillsDirs,omitempty"`
}

// State holds runtime configuration protected by a mutex for live updates.
type State struct {
	mu sync.RWMutex

	HomeDir               string
	ConfigFile            string
	TokenFile             string
	PIDFile               string
	LogFile               string
	OAuthFile             string
	Port                  int
	Token                 string
	AdminSecret           string
	TunnelMode            string
	PublicURL             string
	StaticPublicURL       string
	CloudflareTunnel      string
	TunnelError           string
	NoOpen                bool
	RotateToken           bool
	ProjectRoot           string
	Workspaces            map[string]string
	SkillsDirs            []string
	ReadOnly              bool
	ShellEnabled          bool
	LSPEnabled            bool
	RemoteDashboard       bool
	DashboardPasswordHash string
	WebAuthnUserID        string
	Passkeys              []PasskeyRecord
	AllowRawShell         bool
	SkipJail              bool
	AllowedCmds           []string
	Recents               []string
	FunnelHost            string
	noPersist             bool
}

// Snapshot is an immutable view of runtime state for HTTP responses.
type Snapshot struct {
	Version              string
	Port                 int
	ProjectRoot          string
	Workspaces           []Workspace
	SkillsDirs           []string
	RecentProjects       []string
	ReadOnly             bool
	ShellEnabled         bool
	LSPEnabled           bool
	RemoteDashboard      bool
	HasDashboardPassword bool
	Passkeys             []PasskeySummary
	AllowRawShell        bool
	SkipJail             bool
	AllowedCommands      []string
	TunnelMode           string
	PublicURL            string
	StaticPublicURL      string
	CloudflareTunnel     string
	TunnelError          string
}

func DefaultHomeDir() string {
	return DefaultHomeDirWithEnv(os.Getenv)
}

func DefaultHomeDirWithEnv(getenv func(string) string) string {
	if getenv != nil {
		if xdg := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); xdg != "" {
			return filepath.Join(xdg, "mcp-gate")
		}
	}
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return filepath.Join(os.TempDir(), "mcp-gate")
	}
	return filepath.Join(h, ".config", "mcp-gate")
}

func NewState(homeDir string) (*State, error) {
	if homeDir == "" {
		homeDir = DefaultHomeDir()
	}
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return nil, fmt.Errorf("create home dir: %w", err)
	}
	adminSecret, err := RandomHex(32)
	if err != nil {
		return nil, err
	}
	s := &State{
		HomeDir:     homeDir,
		ConfigFile:  filepath.Join(homeDir, "config.json"),
		TokenFile:   filepath.Join(homeDir, "token"),
		PIDFile:     filepath.Join(homeDir, "mcp-gate.pid"),
		LogFile:     filepath.Join(homeDir, "mcp-gate.log"),
		OAuthFile:   filepath.Join(homeDir, "oauth-store.json"),
		Port:        9494,
		AdminSecret: adminSecret,
		TunnelMode:  "cloudflare",
		Workspaces:  make(map[string]string),
		AllowedCmds: slices.Clone(DefaultAllowedCommands),
	}
	p := s.loadPersistent()
	if p.Tunnel == "cloudflare" || p.Tunnel == "funnel" || p.Tunnel == "none" {
		s.TunnelMode = p.Tunnel
	}
	if p.PublicURL != "" {
		if clean, err := ValidatePublicURL(p.PublicURL); err == nil {
			s.StaticPublicURL = clean
		}
	}
	if strings.TrimSpace(p.CloudflareTunnel) != "" {
		s.CloudflareTunnel = strings.TrimSpace(p.CloudflareTunnel)
	}
	s.ReadOnly = p.ReadOnly
	s.ShellEnabled = p.ShellEnabled
	s.LSPEnabled = p.LSPEnabled
	s.RemoteDashboard = p.RemoteDashboard
	s.DashboardPasswordHash = p.DashboardPasswordHash
	s.WebAuthnUserID = p.WebAuthnUserID
	if len(p.Passkeys) > 0 {
		s.Passkeys = slices.Clone(p.Passkeys)
	}
	if len(p.AllowedCommands) > 0 {
		s.AllowedCmds = normalizeCommands(p.AllowedCommands)
	}
	if len(p.RecentProjects) > 0 {
		s.Recents = dedupeStrings(p.RecentProjects, 10)
	}
	for _, rawDir := range p.SkillsDirs {
		if abs, err := resolveExistingDir(rawDir); err == nil {
			s.SkillsDirs = dedupeStrings(append(s.SkillsDirs, abs), 20)
		}
	}
	for name, rawPath := range p.Workspaces {
		if err := ValidateWorkspaceName(name); err != nil {
			continue
		}
		abs, err := resolveExistingDir(rawPath)
		if err != nil {
			continue
		}
		s.Workspaces[name] = abs
		if s.ProjectRoot == "" {
			s.ProjectRoot = abs
		}
	}
	if len(s.Workspaces) == 1 {
		for _, p := range s.Workspaces {
			s.ProjectRoot = p
		}
	}
	return s, nil
}

// NewEphemeralState creates an in-memory State (for stdio mode) that reads
// AllowedCommands and SkillsDirs from homeDir/config.json if present, without
// creating files or persisting any runtime changes back to disk.
func NewEphemeralState(homeDir string) (*State, error) {
	if homeDir == "" {
		homeDir = DefaultHomeDir()
	}
	s := &State{
		HomeDir:     homeDir,
		ConfigFile:  filepath.Join(homeDir, "config.json"),
		TunnelMode:  "none",
		Workspaces:  make(map[string]string),
		AllowedCmds: slices.Clone(DefaultAllowedCommands),
		noPersist:   true,
	}
	p := s.loadPersistent()
	if len(p.AllowedCommands) > 0 {
		s.AllowedCmds = normalizeCommands(p.AllowedCommands)
	}
	for _, rawDir := range p.SkillsDirs {
		if abs, err := resolveExistingDir(rawDir); err == nil {
			s.SkillsDirs = dedupeStrings(append(s.SkillsDirs, abs), 20)
		}
	}
	return s, nil
}

func RandomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// LoadOrCreateToken loads a persistent master token or mints a fresh one.
func (s *State) LoadOrCreateToken(explicit string, rotate bool) (string, error) {
	explicit = strings.TrimSpace(explicit)
	if explicit != "" {
		if len(explicit) < 16 {
			return "", errors.New("token must be at least 16 characters")
		}
		s.mu.Lock()
		s.Token = explicit
		s.mu.Unlock()
		return explicit, nil
	}
	if !rotate {
		if raw, err := os.ReadFile(s.TokenFile); err == nil {
			tok := strings.TrimSpace(string(raw))
			if tokenPattern.MatchString(tok) {
				s.mu.Lock()
				s.Token = tok
				s.mu.Unlock()
				return tok, nil
			}
		}
	}
	fresh, err := RandomHex(24)
	if err != nil {
		return "", err
	}
	if err := WriteFileAtomic(s.TokenFile, []byte(fresh+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write token file: %w", err)
	}
	s.mu.Lock()
	s.Token = fresh
	s.mu.Unlock()
	return fresh, nil
}

func (s *State) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	passkeySummaries := make([]PasskeySummary, 0, len(s.Passkeys))
	for _, pk := range s.Passkeys {
		passkeySummaries = append(passkeySummaries, PasskeySummary{
			ID:        pk.ID,
			Name:      pk.Name,
			CreatedAt: pk.CreatedAt,
		})
	}
	return Snapshot{
		Version:              Version,
		Port:                 s.Port,
		ProjectRoot:          s.ProjectRoot,
		Workspaces:           sortedWorkspacesLocked(s.Workspaces),
		SkillsDirs:           slices.Clone(s.SkillsDirs),
		RecentProjects:       slices.Clone(s.Recents),
		ReadOnly:             s.ReadOnly,
		ShellEnabled:         s.ShellEnabled,
		LSPEnabled:           s.LSPEnabled,
		RemoteDashboard:      s.RemoteDashboard,
		HasDashboardPassword: s.DashboardPasswordHash != "",
		Passkeys:             passkeySummaries,
		AllowRawShell:        s.AllowRawShell,
		SkipJail:             s.SkipJail,
		AllowedCommands:      slices.Clone(s.AllowedCmds),
		TunnelMode:           s.TunnelMode,
		PublicURL:            s.PublicURL,
		StaticPublicURL:      s.StaticPublicURL,
		CloudflareTunnel:     s.CloudflareTunnel,
		TunnelError:          s.TunnelError,
	}
}

func ValidateWorkspaceName(name string) error {
	name = strings.TrimSpace(name)
	if !workspaceNamePat.MatchString(name) {
		return fmt.Errorf("invalid workspace name %q (use 1-64 chars: a-z, A-Z, 0-9, ., _, -)", name)
	}
	return nil
}

func deriveWorkspaceName(absPath string, existing map[string]string) string {
	base := strings.TrimSpace(filepath.Base(absPath))
	if base == "" || base == "." || base == string(filepath.Separator) || base == "/" || base == `\` {
		base = "root"
	}
	base = strings.ToLower(wsSanitizePat.ReplaceAllString(base, "-"))
	base = strings.Trim(base, ".-_")
	if base == "" {
		base = "workspace"
	}
	if len(base) > 56 {
		base = base[:56]
	}
	candidate := base
	for i := 2; ; i++ {
		if _, taken := existing[candidate]; !taken {
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d", base, i)
	}
}

func resolveExistingDir(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("project path is empty")
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			if p == "~" {
				p = h
			} else {
				p = filepath.Join(h, p[2:])
			}
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("project folder does not exist: %s", abs)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("not a directory: %s", abs)
	}
	if realPath, err := filepath.EvalSymlinks(abs); err == nil {
		abs = realPath
	}
	return abs, nil
}

func sortedWorkspacesLocked(m map[string]string) []Workspace {
	if len(m) == 0 {
		return []Workspace{}
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]Workspace, len(names))
	for i, name := range names {
		out[i] = Workspace{Name: name, Path: m[name]}
	}
	return out
}

func workspaceNamesLocked(m map[string]string) string {
	ws := sortedWorkspacesLocked(m)
	names := make([]string, len(ws))
	for i, w := range ws {
		names[i] = w.Name
	}
	return strings.Join(names, ", ")
}

func (s *State) ListWorkspaces() []Workspace {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return sortedWorkspacesLocked(s.Workspaces)
}

// AddWorkspace registers a named project directory. When name is empty, one is
// derived from the directory basename. When overwrite is false, duplicate names
// referencing a different path return an error.
func (s *State) AddWorkspace(name, p string, overwrite bool) (Workspace, error) {
	abs, err := resolveExistingDir(p)
	if err != nil {
		return Workspace{}, err
	}
	name = strings.TrimSpace(name)
	if name != "" {
		if err := ValidateWorkspaceName(name); err != nil {
			return Workspace{}, err
		}
	}

	s.mu.Lock()
	if s.Workspaces == nil {
		s.Workspaces = make(map[string]string)
	}
	if name == "" {
		for k, v := range s.Workspaces {
			if v == abs {
				s.Recents = dedupeStrings(append([]string{abs}, s.Recents...), 10)
				s.mu.Unlock()
				_ = s.savePersistent()
				return Workspace{Name: k, Path: v}, nil
			}
		}
		name = deriveWorkspaceName(abs, s.Workspaces)
	} else if existing, ok := s.Workspaces[name]; ok && existing != abs && !overwrite {
		s.mu.Unlock()
		return Workspace{}, fmt.Errorf("workspace %q already exists (%s)", name, existing)
	}
	s.Workspaces[name] = abs
	s.ProjectRoot = abs
	s.Recents = dedupeStrings(append([]string{abs}, s.Recents...), 10)
	s.mu.Unlock()
	_ = s.savePersistent()
	return Workspace{Name: name, Path: abs}, nil
}

// RemoveWorkspace unregisters a workspace by name. Refuses to remove the last
// remaining workspace so the server stays usable.
func (s *State) RemoveWorkspace(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("workspace name is required")
	}
	s.mu.Lock()
	wsPath, ok := s.Workspaces[name]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("unknown workspace %q", name)
	}
	if len(s.Workspaces) <= 1 {
		s.mu.Unlock()
		return errors.New("cannot remove the only registered workspace")
	}
	delete(s.Workspaces, name)
	if _, statErr := os.Stat(wsPath); statErr != nil {
		s.Recents = removeStringMatch(s.Recents, wsPath)
	}
	if len(s.Workspaces) == 1 {
		for _, p := range s.Workspaces {
			s.ProjectRoot = p
		}
	}
	s.mu.Unlock()
	_ = s.savePersistent()
	return nil
}

// RemoveRecent removes a path from RecentProjects without requiring the folder
// to exist on disk (so stale/renamed folders can be cleaned up from the UI).
func (s *State) RemoveRecent(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("path is required")
	}
	s.mu.Lock()
	next := removeStringMatch(s.Recents, path)
	if len(next) == len(s.Recents) {
		s.mu.Unlock()
		return fmt.Errorf("recent project not found: %s", path)
	}
	s.Recents = next
	s.mu.Unlock()
	_ = s.savePersistent()
	return nil
}

func removeStringMatch(items []string, target string) []string {
	cleanTarget := filepath.Clean(target)
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item == target || filepath.Clean(item) == cleanTarget {
			continue
		}
		out = append(out, item)
	}
	return out
}

// ResolveWorkspace selects a workspace according to Option B rules:
// - If requested is non-empty, it must match a registered workspace name.
// - If requested is empty and exactly 1 workspace is registered, return it.
// - If requested is empty and >1 workspaces are registered, return an error.
func (s *State) ResolveWorkspace(requested string) (Workspace, error) {
	req := strings.TrimSpace(requested)
	s.mu.RLock()
	defer s.mu.RUnlock()

	if len(s.Workspaces) == 0 {
		if s.ProjectRoot != "" && req == "" {
			return Workspace{Name: deriveWorkspaceName(s.ProjectRoot, nil), Path: s.ProjectRoot}, nil
		}
		return Workspace{}, errors.New("no workspaces registered")
	}
	if req != "" {
		p, ok := s.Workspaces[req]
		if !ok {
			return Workspace{}, fmt.Errorf("unknown workspace %q (available: %s)", req, workspaceNamesLocked(s.Workspaces))
		}
		return Workspace{Name: req, Path: p}, nil
	}
	if len(s.Workspaces) == 1 {
		for name, p := range s.Workspaces {
			return Workspace{Name: name, Path: p}, nil
		}
	}
	return Workspace{}, fmt.Errorf("workspace parameter is required when multiple workspaces are registered (available: %s)", workspaceNamesLocked(s.Workspaces))
}

func (s *State) GetProjectRoot() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ProjectRoot
}

func (s *State) SetProject(p string) (string, error) {
	abs, err := resolveExistingDir(p)
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	if s.Workspaces == nil {
		s.Workspaces = make(map[string]string)
	}
	found := false
	for _, existing := range s.Workspaces {
		if existing == abs {
			found = true
			break
		}
	}
	if !found {
		if len(s.Workspaces) <= 1 {
			clear(s.Workspaces)
		}
		name := deriveWorkspaceName(abs, s.Workspaces)
		s.Workspaces[name] = abs
	}
	s.ProjectRoot = abs
	s.Recents = dedupeStrings(append([]string{abs}, s.Recents...), 10)
	s.mu.Unlock()
	_ = s.savePersistent()
	return abs, nil
}

func (s *State) UpdateSettings(readOnly, shellEnabled, allowRawShell, skipJail *bool, allowedCmds []string) {
	s.mu.Lock()
	if readOnly != nil {
		s.ReadOnly = *readOnly
	}
	if shellEnabled != nil {
		s.ShellEnabled = *shellEnabled
	}
	if allowRawShell != nil {
		s.AllowRawShell = *allowRawShell
	}
	if skipJail != nil {
		s.SkipJail = *skipJail
	}
	if allowedCmds != nil {
		s.AllowedCmds = normalizeCommands(allowedCmds)
	}
	s.mu.Unlock()
	_ = s.savePersistent()
}

func (s *State) SetLSPEnabled(enabled bool) {
	s.mu.Lock()
	s.LSPEnabled = enabled
	s.mu.Unlock()
	_ = s.savePersistent()
}

func (s *State) SetRemoteDashboard(enabled bool) {
	s.mu.Lock()
	s.RemoteDashboard = enabled
	s.mu.Unlock()
	_ = s.savePersistent()
}

func (s *State) SetDashboardPasswordHash(hash string) {
	s.mu.Lock()
	s.DashboardPasswordHash = hash
	s.mu.Unlock()
	_ = s.savePersistent()
}

func (s *State) GetDashboardPasswordHash() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.DashboardPasswordHash
}

func (s *State) EnsureWebAuthnUserID() []byte {
	s.mu.Lock()
	if s.WebAuthnUserID != "" {
		if raw, err := hex.DecodeString(s.WebAuthnUserID); err == nil && len(raw) > 0 {
			s.mu.Unlock()
			return raw
		}
	}
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	s.WebAuthnUserID = hex.EncodeToString(raw[:])
	s.mu.Unlock()
	_ = s.savePersistent()
	return raw[:]
}

func (s *State) ListPasskeys() []PasskeyRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.Passkeys)
}

func (s *State) AddPasskey(rec PasskeyRecord) {
	s.mu.Lock()
	for i, existing := range s.Passkeys {
		if existing.ID == rec.ID {
			s.Passkeys[i] = rec
			s.mu.Unlock()
			_ = s.savePersistent()
			return
		}
	}
	s.Passkeys = append(s.Passkeys, rec)
	s.mu.Unlock()
	_ = s.savePersistent()
}

func (s *State) UpdatePasskeyCredential(id string, cred webauthn.Credential) {
	s.mu.Lock()
	updated := false
	for i, existing := range s.Passkeys {
		if existing.ID == id {
			s.Passkeys[i].Credential = cred
			updated = true
			break
		}
	}
	s.mu.Unlock()
	if updated {
		_ = s.savePersistent()
	}
}

func (s *State) RemovePasskey(id string) bool {
	s.mu.Lock()
	removed := false
	next := make([]PasskeyRecord, 0, len(s.Passkeys))
	for _, pk := range s.Passkeys {
		if pk.ID == id {
			removed = true
			continue
		}
		next = append(next, pk)
	}
	s.Passkeys = next
	s.mu.Unlock()
	if removed {
		_ = s.savePersistent()
	}
	return removed
}

func ValidatePublicURL(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", fmt.Errorf("invalid public URL %q (expected https://your-subdomain.example.com)", raw)
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid public URL %q (must be origin only, without path/query)", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

func (s *State) SetTunnelConfig(mode, publicURL, cfTunnel *string) error {
	s.mu.Lock()
	nextMode := s.TunnelMode
	nextPub := s.StaticPublicURL
	nextCF := s.CloudflareTunnel
	if mode != nil && strings.TrimSpace(*mode) != "" {
		m := strings.ToLower(strings.TrimSpace(*mode))
		if m != "cloudflare" && m != "funnel" && m != "none" {
			s.mu.Unlock()
			return fmt.Errorf("invalid tunnel mode %q (expected cloudflare, funnel, or none)", m)
		}
		nextMode = m
	}
	if publicURL != nil {
		raw := strings.TrimSpace(*publicURL)
		if raw == "" {
			nextPub = ""
		} else {
			clean, err := ValidatePublicURL(raw)
			if err != nil {
				s.mu.Unlock()
				return err
			}
			nextPub = clean
		}
	}
	if cfTunnel != nil {
		nextCF = strings.TrimSpace(*cfTunnel)
	}
	if nextCF != "" && nextMode == "cloudflare" && nextPub == "" {
		s.mu.Unlock()
		return errors.New("publicUrl is required when cloudflareTunnel is set")
	}
	s.TunnelMode = nextMode
	s.StaticPublicURL = nextPub
	s.CloudflareTunnel = nextCF
	s.mu.Unlock()
	return s.savePersistent()
}

func (s *State) SetTunnelState(mode, publicURL, tunnelErr string) {
	s.mu.Lock()
	if mode != "" {
		s.TunnelMode = mode
	}
	s.PublicURL = strings.TrimRight(publicURL, "/")
	s.TunnelError = tunnelErr
	s.mu.Unlock()
	if mode != "" {
		_ = s.savePersistent()
	}
}

func (s *State) GetToken() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.Token
}

func (s *State) GetPublicURL() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.PublicURL
}

func (s *State) GetAllowedCommands() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.AllowedCmds)
}

func (s *State) GetSkillsDirs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.SkillsDirs)
}

func (s *State) AddSkillsDir(p string) (string, error) {
	abs, err := resolveExistingDir(p)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.SkillsDirs = dedupeStrings(append(s.SkillsDirs, abs), 20)
	s.mu.Unlock()
	_ = s.savePersistent()
	return abs, nil
}

func (s *State) RemoveSkillsDir(p string) error {
	target := strings.TrimSpace(p)
	if target == "" {
		return errors.New("skills directory path is required")
	}
	if abs, err := filepath.Abs(target); err == nil {
		target = abs
		if realPath, rerr := filepath.EvalSymlinks(abs); rerr == nil {
			target = realPath
		}
	}
	s.mu.Lock()
	idx := -1
	for i, d := range s.SkillsDirs {
		if d == target || d == strings.TrimSpace(p) {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return fmt.Errorf("skills directory not configured: %s", p)
	}
	s.SkillsDirs = append(s.SkillsDirs[:idx], s.SkillsDirs[idx+1:]...)
	s.mu.Unlock()
	_ = s.savePersistent()
	return nil
}

func (s *State) loadPersistent() Persistent {
	var p Persistent
	raw, err := os.ReadFile(s.ConfigFile)
	if err != nil {
		return p
	}
	_ = json.Unmarshal(raw, &p)
	return p
}

func (s *State) savePersistent() error {
	if s.noPersist {
		return nil
	}
	s.mu.RLock()
	wsCopy := make(map[string]string, len(s.Workspaces))
	for k, v := range s.Workspaces {
		wsCopy[k] = v
	}
	p := Persistent{
		Tunnel:                s.TunnelMode,
		PublicURL:             s.StaticPublicURL,
		CloudflareTunnel:      s.CloudflareTunnel,
		ReadOnly:              s.ReadOnly,
		ShellEnabled:          s.ShellEnabled,
		LSPEnabled:            s.LSPEnabled,
		RemoteDashboard:       s.RemoteDashboard,
		DashboardPasswordHash: s.DashboardPasswordHash,
		WebAuthnUserID:        s.WebAuthnUserID,
		Passkeys:              slices.Clone(s.Passkeys),
		AllowedCommands:       slices.Clone(s.AllowedCmds),
		RecentProjects:        slices.Clone(s.Recents),
		Workspaces:            wsCopy,
		SkillsDirs:            slices.Clone(s.SkillsDirs),
	}
	s.mu.RUnlock()
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(s.ConfigFile, append(data, '\n'), 0o600)
}

// WriteFileAtomic writes data to a sibling temp file and renames it into place.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".mcp-gate-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func normalizeCommands(list []string) []string {
	out := make([]string, 0, len(list))
	seen := make(map[string]struct{}, len(list))
	for _, item := range list {
		name := strings.TrimSpace(item)
		if name == "" {
			continue
		}
		// Keep base executable name only so entries cannot sneak in full paths with args.
		if strings.ContainsAny(name, " \t\n\r/\\") {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

func dedupeStrings(in []string, limit int) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

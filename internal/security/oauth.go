package security

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mcp-gate/internal/config"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

type OAuthClient struct {
	ClientID     string   `json:"clientId"`
	SecretHash   string   `json:"secretHash,omitempty"`
	RedirectURIs []string `json:"redirectUris"`
	AuthMethod   string   `json:"authMethod"`
	ClientName   string   `json:"clientName,omitempty"`
	CreatedAt    int64    `json:"createdAt"`
}

type OAuthTokenRecord struct {
	Type      string `json:"type"` // "access" or "refresh"
	ClientID  string `json:"clientId"`
	Exp       int64  `json:"exp"` // unix ms; 0 = no expiry
	CreatedAt int64  `json:"createdAt"`
}

type OAuthAuthRequest struct {
	ID            string
	ClientID      string
	ClientName    string
	RedirectURI   string
	State         string
	CodeChallenge string
	Method        string
	Scope         string
	Issuer        string
	ExpiresAt     int64
}

type oauthCode struct {
	ClientID    string
	RedirectURI string
	Challenge   string
	Method      string
	ExpiresAt   int64
}

type oauthDisk struct {
	Clients map[string]OAuthClient      `json:"clients"`
	Tokens  map[string]OAuthTokenRecord `json:"tokens"`
}

const (
	maxTotalClients    = 100
	maxInactiveClients = 50
	maxPendingAuthReqs = 50
	maxPendingCodes    = 100
	maxClientNameLen   = 100
	maxRedirectURIs    = 10
)

type slidingWindow struct {
	mu     sync.Mutex
	hits   map[string][]int64
	window int64
	limit  int
}

func newSlidingWindow(windowMs int64, limit int) *slidingWindow {
	return &slidingWindow{
		hits:   make(map[string][]int64),
		window: windowMs,
		limit:  limit,
	}
}

func (w *slidingWindow) allow(key string, now int64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	cutoff := now - w.window
	// Opportunistic cleanup so attacker-controlled keys cannot leak memory.
	if len(w.hits) > 512 {
		for k, list := range w.hits {
			kept := list[:0]
			for _, ts := range list {
				if ts >= cutoff {
					kept = append(kept, ts)
				}
			}
			if len(kept) == 0 {
				delete(w.hits, k)
			} else {
				w.hits[k] = kept
			}
		}
	}
	list := w.hits[key]
	kept := list[:0]
	for _, ts := range list {
		if ts >= cutoff {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= w.limit {
		w.hits[key] = kept
		return false
	}
	w.hits[key] = append(kept, now)
	return true
}

type OAuthStore struct {
	mu              sync.Mutex
	file            string
	clients         map[string]OAuthClient
	tokens          map[string]OAuthTokenRecord
	codes           map[string]oauthCode
	pendingReqs     map[string]OAuthAuthRequest
	registerLimiter *slidingWindow
	registerGlobal  *slidingWindow
	authFailLimiter *slidingWindow
	authFailGlobal  *slidingWindow
}

type OAuthClientSummary struct {
	ClientID      string `json:"clientId"`
	ClientName    string `json:"clientName,omitempty"`
	AuthMethod    string `json:"authMethod"`
	CreatedAt     int64  `json:"createdAt"`
	Tokens        int    `json:"tokens"`
	AccessTokens  int    `json:"accessTokens"`
	RefreshTokens int    `json:"refreshTokens"`
}

func NewOAuthStore(file string) *OAuthStore {
	s := &OAuthStore{
		file:            file,
		clients:         make(map[string]OAuthClient),
		tokens:          make(map[string]OAuthTokenRecord),
		codes:           make(map[string]oauthCode),
		pendingReqs:     make(map[string]OAuthAuthRequest),
		registerLimiter: newSlidingWindow(60_000, 10),
		registerGlobal:  newSlidingWindow(60_000, 30),
		authFailLimiter: newSlidingWindow(60_000, 10),
		authFailGlobal:  newSlidingWindow(60_000, 30),
	}
	s.load()
	return s
}

func (s *OAuthStore) load() {
	raw, err := os.ReadFile(s.file)
	if err != nil {
		return
	}
	var d oauthDisk
	if err := json.Unmarshal(raw, &d); err != nil {
		return
	}
	if d.Clients != nil {
		s.clients = d.Clients
	}
	if d.Tokens != nil {
		s.tokens = d.Tokens
	}
}

func (s *OAuthStore) saveLocked() {
	if s.file == "" {
		return
	}
	data, err := json.MarshalIndent(oauthDisk{
		Clients: s.clients,
		Tokens:  s.tokens,
	}, "", "  ")
	if err != nil {
		return
	}
	_ = config.WriteFileAtomic(s.file, append(data, '\n'), 0o600)
}

func ValidRedirectURI(u string) bool {
	parsed, err := url.Parse(strings.TrimSpace(u))
	if err != nil || parsed.Host == "" {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	if parsed.Scheme == "http" {
		h := parsed.Hostname()
		return h == "127.0.0.1" || h == "localhost" || h == "::1"
	}
	return false
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *OAuthStore) RegisterClient(clientName string, rawURIs []string, authMethod string) (OAuthClient, string, error) {
	return s.RegisterClientFrom("global", clientName, rawURIs, authMethod)
}

func (s *OAuthStore) RegisterClientFrom(remoteKey, clientName string, rawURIs []string, authMethod string) (OAuthClient, string, error) {
	now := time.Now().UnixMilli()
	if remoteKey == "" {
		remoteKey = "unknown"
	}
	// Dual-layer rate limit: per-source prevents one noisy caller from blocking others;
	// global caps total registration churn.
	if !s.registerLimiter.allow(remoteKey, now) || !s.registerGlobal.allow("_all", now) {
		return OAuthClient{}, "", errors.New("rate_limited")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.pruneExpiredLocked()
	s.pruneExpiredTokensLocked(now)

	if len(rawURIs) > maxRedirectURIs {
		rawURIs = rawURIs[:maxRedirectURIs]
	}
	uris := make([]string, 0, len(rawURIs))
	for _, u := range rawURIs {
		if ValidRedirectURI(u) {
			uris = append(uris, u)
		}
	}
	if len(rawURIs) > 0 && len(uris) == 0 {
		return OAuthClient{}, "", errors.New("invalid_redirect_uri")
	}
	if authMethod != "none" && authMethod != "client_secret_post" && authMethod != "client_secret_basic" {
		authMethod = "client_secret_post"
	}
	name := strings.TrimSpace(clientName)
	if r := []rune(name); len(r) > maxClientNameLen {
		name = string(r[:maxClientNameLen])
	}

	// Ensure room WITHOUT ever evicting a client holding active tokens.
	if !s.makeRoomForNewClientLocked() {
		return OAuthClient{}, "", errors.New("too_many_clients")
	}

	idRand, err := randomHex(16)
	if err != nil {
		return OAuthClient{}, "", err
	}
	clientID := "mcp_" + idRand
	var secret, secretHash string
	if authMethod != "none" {
		secret, err = randomHex(32)
		if err != nil {
			return OAuthClient{}, "", err
		}
		secretHash = SHA256Hex(secret)
	}
	client := OAuthClient{
		ClientID:     clientID,
		SecretHash:   secretHash,
		RedirectURIs: uris,
		AuthMethod:   authMethod,
		ClientName:   name,
		CreatedAt:    now,
	}
	s.clients[clientID] = client
	s.pruneClientsLocked()
	s.saveLocked()
	return client, secret, nil
}

func (s *OAuthStore) activeClientIDsLocked(now int64) map[string]bool {
	active := make(map[string]bool)
	for _, t := range s.tokens {
		if t.Exp > 0 && t.Exp < now {
			continue
		}
		active[t.ClientID] = true
	}
	return active
}

func (s *OAuthStore) pruneExpiredTokensLocked(now int64) {
	for h, t := range s.tokens {
		if t.Exp > 0 && t.Exp < now {
			delete(s.tokens, h)
		}
	}
}

func (s *OAuthStore) makeRoomForNewClientLocked() bool {
	s.pruneClientsLocked()
	if len(s.clients) < maxTotalClients {
		return true
	}
	now := time.Now().UnixMilli()
	active := s.activeClientIDsLocked(now)
	var oldestInactive *OAuthClient
	for _, c := range s.clients {
		if active[c.ClientID] {
			continue
		}
		cp := c
		if oldestInactive == nil || cp.CreatedAt < oldestInactive.CreatedAt {
			oldestInactive = &cp
		}
	}
	if oldestInactive == nil {
		// All slots are held by active authenticated clients; refuse rather than kick them.
		return false
	}
	s.deleteClientStateLocked(oldestInactive.ClientID)
	return true
}

func (s *OAuthStore) deleteClientStateLocked(clientID string) {
	delete(s.clients, clientID)
	for h, t := range s.tokens {
		if t.ClientID == clientID {
			delete(s.tokens, h)
		}
	}
	for k, c := range s.codes {
		if c.ClientID == clientID {
			delete(s.codes, k)
		}
	}
	for k, r := range s.pendingReqs {
		if r.ClientID == clientID {
			delete(s.pendingReqs, k)
		}
	}
}

func (s *OAuthStore) pruneClientsLocked() {
	now := time.Now().UnixMilli()
	s.pruneExpiredTokensLocked(now)
	active := s.activeClientIDsLocked(now)

	var inactive []OAuthClient
	for _, c := range s.clients {
		if !active[c.ClientID] {
			inactive = append(inactive, c)
		}
	}
	if len(inactive) == 0 {
		return
	}
	sort.Slice(inactive, func(i, j int) bool { return inactive[i].CreatedAt < inactive[j].CreatedAt })

	// First enforce inactive client cap, then total cap — NEVER evicting active clients.
	evictIdx := 0
	for len(inactive)-evictIdx > maxInactiveClients && evictIdx < len(inactive) {
		s.deleteClientStateLocked(inactive[evictIdx].ClientID)
		evictIdx++
	}
	for len(s.clients) > maxTotalClients && evictIdx < len(inactive) {
		s.deleteClientStateLocked(inactive[evictIdx].ClientID)
		evictIdx++
	}
}

// AllowAuthAttempt enforces rate limiting on failed Master Token submissions at /oauth/authorize.
func (s *OAuthStore) AllowAuthAttempt(remoteKey string) bool {
	now := time.Now().UnixMilli()
	if remoteKey == "" {
		remoteKey = "unknown"
	}
	return s.authFailLimiter.allow(remoteKey, now) && s.authFailGlobal.allow("_all", now)
}

// CreateAuthRequest validates an /oauth/authorize GET request and stores a pending
// consent request. It NEVER issues an authorization code without explicit approval.
func (s *OAuthStore) CreateAuthRequest(clientID, redirectURI, responseType, state, challenge, method, scope, issuer string) (OAuthAuthRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.pruneExpiredLocked()
	client, ok := s.clients[clientID]
	if !ok {
		return OAuthAuthRequest{}, errors.New("unknown client_id — register first")
	}
	if responseType != "code" {
		return OAuthAuthRequest{}, errors.New("unsupported_response_type")
	}
	if !ValidRedirectURI(redirectURI) {
		return OAuthAuthRequest{}, errors.New("invalid_redirect_uri")
	}
	if len(client.RedirectURIs) > 0 && !slices.Contains(client.RedirectURIs, redirectURI) {
		return OAuthAuthRequest{}, errors.New("redirect_uri not registered for this client")
	}
	if method == "" {
		method = "S256"
	}
	if method != "S256" {
		return OAuthAuthRequest{}, errors.New("only S256 PKCE code_challenge_method is supported")
	}
	if client.AuthMethod == "none" && challenge == "" {
		return OAuthAuthRequest{}, errors.New("PKCE code_challenge (S256) is required for public clients")
	}
	reqID, err := randomHex(24)
	if err != nil {
		return OAuthAuthRequest{}, err
	}
	req := OAuthAuthRequest{
		ID:            reqID,
		ClientID:      clientID,
		ClientName:    client.ClientName,
		RedirectURI:   redirectURI,
		State:         state,
		CodeChallenge: challenge,
		Method:        method,
		Scope:         scope,
		Issuer:        issuer,
		ExpiresAt:     time.Now().Add(10 * time.Minute).UnixMilli(),
	}
	s.pendingReqs[reqID] = req
	return req, nil
}

// ApproveAuthRequest verifies the master token (or local loopback approval) and
// converts a pending request into a single-use authorization code redirect URL.
func (s *OAuthStore) ApproveAuthRequest(reqID, providedMasterToken, actualMasterToken string, trustedLocal bool) (string, error) {
	if !trustedLocal && !SafeEqual(strings.TrimSpace(providedMasterToken), actualMasterToken) {
		return "", errors.New("invalid master token")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.pruneExpiredLocked()
	req, ok := s.pendingReqs[reqID]
	if !ok {
		return "", errors.New("authorization request expired or unknown")
	}
	delete(s.pendingReqs, reqID)

	code, err := randomHex(32)
	if err != nil {
		return "", err
	}
	s.codes[code] = oauthCode{
		ClientID:    req.ClientID,
		RedirectURI: req.RedirectURI,
		Challenge:   req.CodeChallenge,
		Method:      req.Method,
		ExpiresAt:   time.Now().Add(5 * time.Minute).UnixMilli(),
	}
	target, err := url.Parse(req.RedirectURI)
	if err != nil {
		return "", err
	}
	q := target.Query()
	q.Set("code", code)
	if req.State != "" {
		q.Set("state", req.State)
	}
	if req.Issuer != "" {
		q.Set("iss", req.Issuer)
	}
	target.RawQuery = q.Encode()
	return target.String(), nil
}

// DenyAuthRequest removes a pending request and returns the error redirect URL.
func (s *OAuthStore) DenyAuthRequest(reqID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	req, ok := s.pendingReqs[reqID]
	if !ok {
		return "", errors.New("authorization request expired or unknown")
	}
	delete(s.pendingReqs, reqID)
	target, err := url.Parse(req.RedirectURI)
	if err != nil {
		return "", err
	}
	q := target.Query()
	q.Set("error", "access_denied")
	if req.State != "" {
		q.Set("state", req.State)
	}
	target.RawQuery = q.Encode()
	return target.String(), nil
}

func (s *OAuthStore) ExchangeCode(code, clientID, clientSecret, redirectURI, verifier string) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.codes[code]
	delete(s.codes, code) // single-use
	if !ok || rec.ExpiresAt < time.Now().UnixMilli() {
		return nil, errors.New("unknown or expired authorization code")
	}
	if clientID != "" && rec.ClientID != clientID {
		return nil, errors.New("code was issued to another client")
	}
	if redirectURI != "" && rec.RedirectURI != redirectURI {
		return nil, errors.New("redirect_uri mismatch")
	}
	client, ok := s.clients[rec.ClientID]
	if !ok {
		return nil, errors.New("unknown client")
	}
	if client.AuthMethod != "none" && !SafeEqual(SHA256Hex(clientSecret), client.SecretHash) {
		return nil, errors.New("invalid client secret")
	}
	if rec.Challenge != "" {
		if verifier == "" {
			return nil, errors.New("missing PKCE code_verifier")
		}
		sum := sha256.Sum256([]byte(verifier))
		computed := base64.RawURLEncoding.EncodeToString(sum[:])
		if !SafeEqual(computed, rec.Challenge) {
			return nil, errors.New("PKCE verifier mismatch")
		}
	}
	return s.mintTokensLocked(rec.ClientID, "")
}

func (s *OAuthStore) RefreshToken(rt, clientID, clientSecret string) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	hash := SHA256Hex(rt)
	rec, ok := s.tokens[hash]
	if !ok || rec.Type != "refresh" {
		return nil, errors.New("unknown refresh token")
	}
	if clientID != "" && rec.ClientID != clientID {
		return nil, errors.New("client_id mismatch")
	}
	client, ok := s.clients[rec.ClientID]
	if !ok {
		return nil, errors.New("client has been revoked")
	}
	if client.AuthMethod != "none" && !SafeEqual(SHA256Hex(clientSecret), client.SecretHash) {
		return nil, errors.New("invalid client secret")
	}
	// Rotate refresh token on use.
	delete(s.tokens, hash)
	return s.mintTokensLocked(rec.ClientID, "")
}

func (s *OAuthStore) mintTokensLocked(clientID, keepRefresh string) (map[string]any, error) {
	accRand, err := randomHex(32)
	if err != nil {
		return nil, err
	}
	access := "mcpg_at_" + accRand
	now := time.Now().UnixMilli()
	s.tokens[SHA256Hex(access)] = OAuthTokenRecord{
		Type:      "access",
		ClientID:  clientID,
		Exp:       now + 86_400_000,
		CreatedAt: now,
	}
	refresh := keepRefresh
	if refresh == "" {
		refRand, err := randomHex(32)
		if err != nil {
			return nil, err
		}
		refresh = "mcpg_rt_" + refRand
		s.tokens[SHA256Hex(refresh)] = OAuthTokenRecord{
			Type:      "refresh",
			ClientID:  clientID,
			Exp:       0,
			CreatedAt: now,
		}
	}
	s.saveLocked()
	return map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    86400,
		"refresh_token": refresh,
		"scope":         "mcp",
	}, nil
}

func (s *OAuthStore) ValidateAccessToken(tok string) bool {
	if tok == "" {
		return false
	}
	hash := SHA256Hex(tok)
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tokens[hash]
	if !ok || rec.Type != "access" {
		return false
	}
	if rec.Exp > 0 && rec.Exp < time.Now().UnixMilli() {
		delete(s.tokens, hash)
		s.saveLocked()
		return false
	}
	if _, exists := s.clients[rec.ClientID]; !exists {
		return false
	}
	return true
}

func (s *OAuthStore) ListClients() []OAuthClientSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	accessCounts := make(map[string]int)
	refreshCounts := make(map[string]int)
	now := time.Now().UnixMilli()
	for _, t := range s.tokens {
		if t.Exp > 0 && t.Exp < now {
			continue
		}
		if t.Type == "access" {
			accessCounts[t.ClientID]++
		} else if t.Type == "refresh" {
			refreshCounts[t.ClientID]++
		}
	}
	out := make([]OAuthClientSummary, 0, len(s.clients))
	for _, c := range s.clients {
		a := accessCounts[c.ClientID]
		r := refreshCounts[c.ClientID]
		out = append(out, OAuthClientSummary{
			ClientID:      c.ClientID,
			ClientName:    c.ClientName,
			AuthMethod:    c.AuthMethod,
			CreatedAt:     c.CreatedAt,
			Tokens:        a + r,
			AccessTokens:  a,
			RefreshTokens: r,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

func (s *OAuthStore) ListPendingRequests() []OAuthAuthRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneExpiredLocked()
	out := make([]OAuthAuthRequest, 0, len(s.pendingReqs))
	for _, r := range s.pendingReqs {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ExpiresAt < out[j].ExpiresAt })
	return out
}

func (s *OAuthStore) RevokeClient(clientID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.clients[clientID]; !ok {
		return false
	}
	s.deleteClientStateLocked(clientID)
	s.saveLocked()
	return true
}

func (s *OAuthStore) pruneExpiredLocked() {
	now := time.Now().UnixMilli()
	for k, c := range s.codes {
		if c.ExpiresAt < now {
			delete(s.codes, k)
		}
	}
	for k, r := range s.pendingReqs {
		if r.ExpiresAt < now {
			delete(s.pendingReqs, k)
		}
	}
	// Evict oldest auth codes deterministically if capped.
	if len(s.codes) > maxPendingCodes {
		type kv struct {
			k   string
			exp int64
		}
		list := make([]kv, 0, len(s.codes))
		for k, c := range s.codes {
			list = append(list, kv{k: k, exp: c.ExpiresAt})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].exp < list[j].exp })
		for i := 0; i < len(list)-maxPendingCodes; i++ {
			delete(s.codes, list[i].k)
		}
	}
	// Evict oldest pending consent requests deterministically instead of random map order.
	if len(s.pendingReqs) > maxPendingAuthReqs {
		type kv struct {
			k   string
			exp int64
		}
		list := make([]kv, 0, len(s.pendingReqs))
		for k, r := range s.pendingReqs {
			list = append(list, kv{k: k, exp: r.ExpiresAt})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].exp < list[j].exp })
		for i := 0; i < len(list)-maxPendingAuthReqs; i++ {
			delete(s.pendingReqs, list[i].k)
		}
	}
}

func (s *OAuthStore) ClientCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.clients)
}

func FormatOAuthError(err error) string {
	return fmt.Sprintf("oauth error: %s", err.Error())
}

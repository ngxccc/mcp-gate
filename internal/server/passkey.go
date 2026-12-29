package server

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mcp-gate/internal/config"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

const webauthnChallengeTTL = 5 * time.Minute

type webauthnChallenge struct {
	data      *webauthn.SessionData
	expiresAt time.Time
}

type adminWebAuthnUser struct {
	id    []byte
	creds []webauthn.Credential
}

func (u *adminWebAuthnUser) WebAuthnID() []byte                         { return u.id }
func (u *adminWebAuthnUser) WebAuthnName() string                       { return "mcp-gate-admin" }
func (u *adminWebAuthnUser) WebAuthnDisplayName() string                { return "mcp-gate Admin" }
func (u *adminWebAuthnUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (s *Server) currentWebAuthnUser() *adminWebAuthnUser {
	id := s.cfg.EnsureWebAuthnUserID()
	records := s.cfg.ListPasskeys()
	creds := make([]webauthn.Credential, 0, len(records))
	for _, rec := range records {
		creds = append(creds, rec.Credential)
	}
	return &adminWebAuthnUser{id: id, creds: creds}
}

func (s *Server) newWebAuthnForRequest(r *http.Request, publicURL string) (*webauthn.WebAuthn, error) {
	host := strings.TrimSpace(r.Host)
	rpID := host
	if h, _, err := net.SplitHostPort(host); err == nil && h != "" {
		rpID = h
	}
	rpID = strings.Trim(strings.ToLower(rpID), "[]")
	if rpID == "" {
		return nil, errors.New("missing Host header")
	}
	if net.ParseIP(rpID) != nil {
		return nil, fmt.Errorf("passkeys require a domain name, not an IP address (%s); open the dashboard via your public domain or localhost", rpID)
	}

	scheme := "https"
	if r.TLS == nil && !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") &&
		(rpID == "localhost" || rpID == "127.0.0.1" || rpID == "::1") {
		scheme = "http"
	}
	origins := []string{fmt.Sprintf("%s://%s", scheme, host)}
	if publicURL != "" {
		if u, err := url.Parse(publicURL); err == nil && u.Scheme != "" && u.Host != "" {
			pubOrigin := u.Scheme + "://" + u.Host
			if pubOrigin != origins[0] {
				origins = append(origins, pubOrigin)
			}
		}
	}

	return webauthn.New(&webauthn.Config{
		RPDisplayName: "mcp-gate",
		RPID:          rpID,
		RPOrigins:     origins,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementPreferred,
			UserVerification: protocol.VerificationPreferred,
		},
	})
}

func newChallengeID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func storeWebAuthnChallenge(m map[string]webauthnChallenge, id string, data *webauthn.SessionData) {
	now := time.Now()
	for k, v := range m {
		if now.After(v.expiresAt) {
			delete(m, k)
		}
	}
	m[id] = webauthnChallenge{data: data, expiresAt: now.Add(webauthnChallengeTTL)}
}

func takeWebAuthnChallenge(m map[string]webauthnChallenge, id string) (*webauthn.SessionData, bool) {
	c, ok := m[id]
	if !ok {
		return nil, false
	}
	delete(m, id)
	if time.Now().After(c.expiresAt) {
		return nil, false
	}
	return c.data, true
}

func (s *Server) handlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	snap := s.cfg.Snapshot()
	wa, err := s.newWebAuthnForRequest(r, snap.PublicURL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	user := s.currentWebAuthnUser()
	opts, sessData, err := wa.BeginRegistration(user)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	cid, err := newChallengeID()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": "challenge generation failed"})
		return
	}
	s.mu.Lock()
	storeWebAuthnChallenge(s.webauthnReg, cid, sessData)
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"challengeId": cid,
		"options":     opts,
	})
}

func (s *Server) handlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	cid := strings.TrimSpace(r.URL.Query().Get("challengeId"))
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		name = "Passkey"
	}
	if len(name) > 64 {
		name = name[:64]
	}

	s.mu.Lock()
	sessData, ok := takeWebAuthnChallenge(s.webauthnReg, cid)
	s.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "expired or invalid registration challenge"})
		return
	}

	snap := s.cfg.Snapshot()
	wa, err := s.newWebAuthnForRequest(r, snap.PublicURL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	user := s.currentWebAuthnUser()
	cred, err := wa.FinishRegistration(user, *sessData, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}

	credID := base64.RawURLEncoding.EncodeToString(cred.ID)
	s.cfg.AddPasskey(config.PasskeyRecord{
		ID:         credID,
		Name:       name,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Credential: *cred,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"id":       credID,
		"name":     name,
		"passkeys": s.cfg.Snapshot().Passkeys,
	})
}

func (s *Server) handlePasskeyRemove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	raw, _ := readBody(r, 8192)
	if err := json.Unmarshal(raw, &body); err != nil || strings.TrimSpace(body.ID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "missing passkey id"})
		return
	}
	if !s.cfg.RemovePasskey(strings.TrimSpace(body.ID)) {
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "passkey not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"passkeys": s.cfg.Snapshot().Passkeys,
	})
}

func (s *Server) handlePasskeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.checkLoginRateLimit(ip) {
		w.Header().Set("Retry-After", "300")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Too many failed attempts"})
		return
	}
	user := s.currentWebAuthnUser()
	if len(user.creds) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "No passkeys registered"})
		return
	}
	snap := s.cfg.Snapshot()
	wa, err := s.newWebAuthnForRequest(r, snap.PublicURL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	opts, sessData, err := wa.BeginLogin(user)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	cid, err := newChallengeID()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "challenge generation failed"})
		return
	}
	s.mu.Lock()
	storeWebAuthnChallenge(s.webauthnLogin, cid, sessData)
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"challengeId": cid,
		"options":     opts,
	})
}

func (s *Server) handlePasskeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.checkLoginRateLimit(ip) {
		w.Header().Set("Retry-After", "300")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Too many failed attempts"})
		return
	}
	cid := strings.TrimSpace(r.URL.Query().Get("challengeId"))
	s.mu.Lock()
	sessData, ok := takeWebAuthnChallenge(s.webauthnLogin, cid)
	s.mu.Unlock()
	if !ok {
		s.recordLoginFailure(ip)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "Expired or invalid passkey challenge"})
		return
	}

	snap := s.cfg.Snapshot()
	wa, err := s.newWebAuthnForRequest(r, snap.PublicURL)
	if err != nil {
		s.recordLoginFailure(ip)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	user := s.currentWebAuthnUser()
	cred, err := wa.FinishLogin(user, *sessData, r)
	if err != nil {
		s.recordLoginFailure(ip)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "Passkey verification failed"})
		return
	}

	credID := base64.RawURLEncoding.EncodeToString(cred.ID)
	s.cfg.UpdatePasskeyCredential(credID, *cred)
	s.clearLoginFailures(ip)

	sessTok, err := s.createRemoteSession()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Session creation failed"})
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
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

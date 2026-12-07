package atbackend

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"waffle-app/internal/atproto/dpop"
	"waffle-app/internal/atproto/oauth"
	"waffle-app/internal/storage"
)

const (
	// oauthStateAADPrefix namespaces sealed login state to this backend and
	// format version, mirroring session.AccountAAD.
	oauthStateAADPrefix = "v1\x00waffle/atp_oauth_states\x00"

	// oauthPKCEVerifierColumn and oauthDPoPKeyColumn are the associated-data
	// column names of the two secrets a pending login holds.
	oauthPKCEVerifierColumn = "pkce_verifier"
	oauthDPoPKeyColumn      = "dpop_key"

	// oauthStateTTL bounds how long a started login may be completed.
	oauthStateTTL = 10 * time.Minute

	// oauthClientMetadataPath is where the client metadata document is served.
	oauthClientMetadataPath = "/oauth/client-metadata.json"

	// oauthTxCookieName binds a started login to the browser that started it,
	// so a callback delivered to another browser cannot finish the login.
	oauthTxCookieName = "waffle_atp_oauth_tx"
	oauthTxCookiePath = "/oauth/callback"

	// Login error codes handed back to the app. They are coarse on purpose:
	// issuer and token details must never reach the browser.
	loginErrorDenied  = "oauth_denied"
	loginErrorInvalid = "oauth_invalid"
	loginErrorExpired = "oauth_expired"
	loginErrorFailed  = "oauth_failed"
)

// OAuthFlow starts and finishes AT Protocol OAuth logins. It is implemented by
// *oauth.Client.
type OAuthFlow interface {
	Start(ctx context.Context, input string) (oauth.StartResult, error)
	Exchange(ctx context.Context, cb oauth.CallbackInput, st oauth.StoredState) (oauth.TokenSet, error)
}

// OAuthStore persists a completed OAuth grant. It is implemented by
// *session.PasswordAccounts.
type OAuthStore interface {
	StoreOAuthGrant(did, handle string, tokens oauth.TokenSet) error
}

// oauthStateAAD binds a sealed login secret to one state hash and column, so a
// sealed verifier or DPoP key cannot be replayed into another pending login.
func oauthStateAAD(stateHash, column string) string {
	return oauthStateAADPrefix + stateHash + "\x00" + column
}

// OAuthClientID derives the client identifier cfg publishes. A refresh has to
// send the same client_id that started the login.
func OAuthClientID(cfg oauth.ClientConfig) (string, error) {
	doc, err := cfg.MetadataDocument()
	if err != nil {
		return "", err
	}
	var metadata struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(doc, &metadata); err != nil {
		return "", fmt.Errorf("atbackend: decode oauth client metadata: %w", err)
	}
	if metadata.ClientID == "" {
		return "", errors.New("atbackend: oauth client metadata carries no client_id")
	}
	return metadata.ClientID, nil
}

// OAuthClientMetadata serves the client metadata document authorization servers
// fetch to learn this client's redirect URI and scope.
func (s *Server) OAuthClientMetadata(w http.ResponseWriter, r *http.Request) {
	// A loopback client publishes no metadata; its client_id is built from the
	// loopback origin and the spec forbids fetching anything for it.
	if strings.TrimSpace(s.OAuthConfig.PublicURL) == "" {
		http.NotFound(w, r)
		return
	}
	doc, err := s.OAuthConfig.MetadataDocument()
	if err != nil {
		slog.Error("atproto: render oauth client metadata", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(doc)
}

// OAuthStart begins an OAuth login and returns the authorization URL to open.
func (s *Server) OAuthStart(w http.ResponseWriter, r *http.Request) {
	if s.DB == nil || s.OAuth == nil || s.Sealer == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "oauth_unavailable"})
		return
	}
	if s.LoginLimiter != nil && !s.LoginLimiter.Allow(s.clientKey(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
		return
	}
	if !s.requestHostAllowed(r) || !s.sameOriginAllowed(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}

	var body struct {
		Input string `json:"input"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	input := strings.TrimSpace(body.Input)
	if input == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	res, err := s.OAuth.Start(r.Context(), input)
	if err != nil {
		slog.Warn("atproto: oauth start failed", "error", err)
		if errors.Is(err, oauth.ErrInvalidInput) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_input"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "oauth_start_failed"})
		return
	}

	// The browser sends the state back verbatim, so only its hash is stored.
	stateHash := hashSessionToken(res.State)
	verifierEnc, err := s.Sealer.Seal([]byte(res.PKCEVerifier), oauthStateAAD(stateHash, oauthPKCEVerifierColumn))
	if err != nil {
		slog.Error("atproto: seal oauth verifier", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	keyDER, err := dpop.MarshalKey(res.DPoPKey)
	if err != nil {
		slog.Error("atproto: marshal oauth dpop key", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	dpopEnc, err := s.Sealer.Seal(keyDER, oauthStateAAD(stateHash, oauthDPoPKeyColumn))
	if err != nil {
		slog.Error("atproto: seal oauth dpop key", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	err = s.DB.CreateATPOAuthState(storage.ATPOAuthState{
		StateHash:   stateHash,
		ClientID:    res.ClientID,
		Issuer:      res.Issuer,
		ExpectedDID: res.ExpectedDID,
		PDSURL:      res.PDSURL,
		RedirectURI: res.RedirectURI,
		DPoPNonce:   res.DPoPNonce,
		VerifierEnc: verifierEnc,
		DPoPKeyEnc:  dpopEnc,
		ExpiresAt:   s.now().Add(oauthStateTTL),
	}, s.now())
	if err != nil {
		if errors.Is(err, storage.ErrOAuthStateCapacity) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "oauth_capacity"})
			return
		}
		slog.Error("atproto: store oauth state", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	s.setOAuthTxCookie(w, stateHash)

	writeJSON(w, http.StatusOK, struct {
		RedirectURL string `json:"redirect_url"`
	}{RedirectURL: res.AuthorizeURL})
}

// OAuthCallback finishes an OAuth login: it consumes the pending state, trades
// the code for tokens, stores the grant and signs the browser in.
func (s *Server) OAuthCallback(w http.ResponseWriter, r *http.Request) {
	// A callback URL carries a code and a state. Neither may be cached or leak
	// through a Referer header.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")

	if !s.requestHostAllowed(r) {
		redirectLoginError(w, loginErrorInvalid)
		return
	}
	// Only the browser that started the login may finish it, on success and on
	// denial alike.
	if !s.requireOAuthTx(w, r) {
		redirectLoginError(w, loginErrorInvalid)
		return
	}

	query := r.URL.Query()
	code, state, iss := query.Get("code"), query.Get("state"), query.Get("iss")

	// A denied login carries no code, but its state must still be burnt so it
	// cannot be replayed.
	if query.Get("error") != "" {
		s.consumeOAuthState(state)
		redirectLoginError(w, loginErrorDenied)
		return
	}
	if code == "" || state == "" || iss == "" {
		redirectLoginError(w, loginErrorInvalid)
		return
	}
	if s.DB == nil || s.OAuth == nil || s.OAuthStore == nil || s.Sealer == nil {
		redirectLoginError(w, loginErrorFailed)
		return
	}

	st, err := s.DB.ConsumeATPOAuthState(hashSessionToken(state), s.now())
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			redirectLoginError(w, loginErrorExpired)
			return
		}
		slog.Error("atproto: consume oauth state", "error", err)
		redirectLoginError(w, loginErrorFailed)
		return
	}

	verifier, err := s.Sealer.Open(st.VerifierEnc, oauthStateAAD(st.StateHash, oauthPKCEVerifierColumn))
	if err != nil {
		slog.Error("atproto: open oauth verifier", "error", err)
		redirectLoginError(w, loginErrorFailed)
		return
	}
	keyDER, err := s.Sealer.Open(st.DPoPKeyEnc, oauthStateAAD(st.StateHash, oauthDPoPKeyColumn))
	if err != nil {
		slog.Error("atproto: open oauth dpop key", "error", err)
		redirectLoginError(w, loginErrorFailed)
		return
	}
	dpopKey, err := dpop.ParseKey(keyDER)
	if err != nil {
		slog.Error("atproto: parse oauth dpop key", "error", err)
		redirectLoginError(w, loginErrorFailed)
		return
	}

	tokens, err := s.OAuth.Exchange(r.Context(), oauth.CallbackInput{Code: code, State: state, Iss: iss}, oauth.StoredState{
		ClientID:     st.ClientID,
		Issuer:       st.Issuer,
		ExpectedDID:  st.ExpectedDID,
		PDSURL:       st.PDSURL,
		RedirectURI:  st.RedirectURI,
		PKCEVerifier: string(verifier),
		DPoPNonce:    st.DPoPNonce,
		DPoPKey:      dpopKey,
	})
	if err != nil {
		// The error names the issuer or the account at most; never the code or
		// the tokens.
		slog.Warn("atproto: oauth exchange failed", "error", err)
		redirectLoginError(w, loginErrorFailed)
		return
	}

	handle := st.ExpectedDID
	if existing, err := s.DB.GetATPAccount(tokens.DID); err == nil && existing.Handle != "" {
		handle = existing.Handle
	}
	if handle == "" {
		handle = tokens.DID
	}
	if err := s.OAuthStore.StoreOAuthGrant(tokens.DID, handle, tokens); err != nil {
		slog.Error("atproto: store oauth grant", "error", err, "did", tokens.DID)
		redirectLoginError(w, loginErrorFailed)
		return
	}

	token, err := newSessionToken()
	if err != nil {
		slog.Error("atproto: generate session token", "error", err)
		redirectLoginError(w, loginErrorFailed)
		return
	}
	if err := s.DB.CreateATPSession(hashSessionToken(token), tokens.DID, s.now().Add(s.sessionMaxAge())); err != nil {
		slog.Error("atproto: create session", "error", err, "did", tokens.DID)
		redirectLoginError(w, loginErrorFailed)
		return
	}
	s.setSessionCookie(w, token)

	slog.Info("atproto: signed in with oauth", "did", tokens.DID)

	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}

// setOAuthTxCookie binds the login to the starting browser. The value is the
// state hash, so the cookie leaks nothing usable without the state itself.
func (s *Server) setOAuthTxCookie(w http.ResponseWriter, stateHash string) {
	http.SetCookie(w, &http.Cookie{
		Name:     oauthTxCookieName,
		Value:    stateHash,
		Path:     oauthTxCookiePath,
		Secure:   s.Cookie.Secure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(oauthStateTTL / time.Second),
	})
}

// clearOAuthTxCookie removes the login binding once a callback arrives.
func (s *Server) clearOAuthTxCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     oauthTxCookieName,
		Value:    "",
		Path:     oauthTxCookiePath,
		Secure:   s.Cookie.Secure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// requireOAuthTx reports whether the callback was delivered to the browser that
// started the login. The cookie is cleared either way.
func (s *Server) requireOAuthTx(w http.ResponseWriter, r *http.Request) bool {
	cookie, err := r.Cookie(oauthTxCookieName)
	s.clearOAuthTxCookie(w)
	if err != nil {
		return false
	}
	state := r.URL.Query().Get("state")
	if state == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(hashSessionToken(state))) == 1
}

// consumeOAuthState burns a pending login's state, ignoring an unknown one.
func (s *Server) consumeOAuthState(state string) {
	if state == "" || s.DB == nil {
		return
	}
	if _, err := s.DB.ConsumeATPOAuthState(hashSessionToken(state), s.now()); err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.Warn("atproto: consume denied oauth state", "error", err)
	}
}

// redirectLoginError finishes a failed login with a 303 to the home screen. The
// app reads the coarse code from the query string.
func redirectLoginError(w http.ResponseWriter, reason string) {
	w.Header().Set("Location", "/?login_error="+url.QueryEscape(reason))
	w.WriteHeader(http.StatusSeeOther)
}

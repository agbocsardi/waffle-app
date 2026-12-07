package atbackend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"waffle-app/internal/atproto/session"
	"waffle-app/internal/config"
	"waffle-app/internal/storage"
)

const (
	// maxLoginBody bounds a sign-in request. A password and identifier fit many
	// times over in here.
	maxLoginBody = 8 << 10
	// sessionTokenBytes is the entropy of the browser session cookie token.
	sessionTokenBytes = 32
	// defaultSessionMaxAge is used when the cookie config leaves MaxAge unset.
	defaultSessionMaxAge = 30 * 24 * time.Hour
)

// defaultSnowglobePDSOrigins are the PDS hosts a dev password sign-in may talk
// to. Anything else is rejected before the password is sent.
var defaultSnowglobePDSOrigins = []string{
	"https://pds-a.waffle.local.snowglobe.at",
	"https://pds-b.waffle.local.snowglobe.at",
}

// AuthWiring is the concrete dependency set of the AT Protocol auth layer. The
// handlers only need the interfaces, but OAuth wiring has to reach the concrete
// account store (to attach its refresher) and the sealer (to protect the
// per-login state).
type AuthWiring struct {
	Accounts *session.PasswordAccounts
	Login    PasswordLogin
	Creds    CredentialSource
	Sealer   *session.Sealer
}

// NewAuthWiring builds the AT Protocol session dependencies: the sealed account
// store, password sign-in, and credential minting.
func NewAuthWiring(db *storage.DB, cfg config.Config, httpClient *http.Client, resolve func(context.Context, string) (string, error), sp SpacesAPI) (AccountSource, PasswordLogin, CredentialSource, error) {
	wiring, err := BuildAuthWiring(db, cfg, httpClient, resolve, sp)
	if err != nil {
		return nil, nil, nil, err
	}
	return wiring.Accounts, wiring.Login, wiring.Creds, nil
}

// BuildAuthWiring is NewAuthWiring with the concrete account store and sealer,
// so callers that wire OAuth can attach the refresher.
func BuildAuthWiring(db *storage.DB, cfg config.Config, httpClient *http.Client, resolve func(context.Context, string) (string, error), sp SpacesAPI) (*AuthWiring, error) {
	if db == nil {
		return nil, errors.New("atbackend: database is required for auth wiring")
	}
	if httpClient == nil {
		return nil, errors.New("atbackend: http client is required for auth wiring")
	}
	if resolve == nil {
		return nil, errors.New("atbackend: DID resolver is required for auth wiring")
	}

	sealer, err := session.NewSealer(cfg.SecretKey)
	if err != nil {
		return nil, err
	}

	accounts := session.NewPasswordAccounts(db, sealer, httpClient, resolve, defaultSnowglobePDSOrigins)
	return &AuthWiring{
		Accounts: accounts,
		Login:    accounts,
		Creds:    NewCreds(accounts, sp),
		Sealer:   sealer,
	}, nil
}

// requireViewer resolves the signed-in viewer for a request. It writes a 401
// unless the cookie names a live AT Protocol session whose account still holds
// usable tokens.
func (s *Server) requireViewer(w http.ResponseWriter, r *http.Request) (Viewer, bool) {
	if s.DB == nil {
		slog.Error("atproto: requireViewer without a database")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return Viewer{}, false
	}

	token, ok := sessionTokenFromRequest(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return Viewer{}, false
	}

	sessionKey := hashSessionToken(token)
	did, ok, err := s.DB.GetATPSession(sessionKey, s.now())
	if err != nil {
		slog.Error("atproto: look up session", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return Viewer{}, false
	}
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return Viewer{}, false
	}

	account, err := s.DB.GetATPAccount(did)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			slog.Error("atproto: load account for session", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
			return Viewer{}, false
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "reauth_required"})
		return Viewer{}, false
	}
	if len(account.AccessJWTEnc) == 0 || len(account.RefreshJWTEnc) == 0 {
		// The stored session was rejected upstream and the tokens were cleared.
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "reauth_required"})
		return Viewer{}, false
	}

	return Viewer{DID: did, Handle: account.Handle, SessionKey: sessionKey}, true
}

// Login signs in with a PDS handle or DID and a password.
func (s *Server) Login(w http.ResponseWriter, r *http.Request) {
	if s.DB == nil || s.LoginSvc == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "login_unavailable"})
		return
	}
	if s.LoginLimiter != nil && !s.LoginLimiter.Allow(s.clientKey(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
		return
	}

	var body struct {
		PDSURL     string `json:"pds_url"`
		Identifier string `json:"identifier"`
		Password   string `json:"password"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	pdsURL := body.PDSURL
	if pdsURL == "" {
		pdsURL = s.DefaultPDS
	}
	if pdsURL == "" || body.Identifier == "" || body.Password == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	did, handle, err := s.LoginSvc.Login(r.Context(), pdsURL, body.Identifier, body.Password)
	if err != nil {
		// Errors carry the PDS and DID at most; never the identifier or password.
		slog.Warn("atproto: sign-in failed", "error", err)
		writeLoginErr(w, err)
		return
	}

	token, err := newSessionToken()
	if err != nil {
		slog.Error("atproto: generate session token", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	maxAge := s.sessionMaxAge()
	if err := s.DB.CreateATPSession(hashSessionToken(token), did, s.now().Add(maxAge)); err != nil {
		slog.Error("atproto: create session", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	s.setSessionCookie(w, token)

	slog.Info("atproto: signed in", "did", did)
	writeJSON(w, http.StatusOK, struct {
		DID    string `json:"did"`
		Handle string `json:"handle"`
	}{DID: did, Handle: handle})
}

// Me reports the signed-in viewer, their conversations and pending invites. It
// returns the same shapes as GET /api/conversations and GET /api/invites,
// because the app renders the home screen from this response on boot.
func (s *Server) Me(w http.ResponseWriter, r *http.Request) {
	viewer, ok := s.requireViewer(w, r)
	if !ok {
		return
	}

	summaries, err := s.conversationSummaries(r.Context(), viewer)
	if err != nil {
		slog.Error("atproto: list conversations for me", "error", err, "did", viewer.DID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	pending, err := s.DB.ListATPInvitesForDID(viewer.DID)
	if err != nil {
		slog.Error("atproto: list invites for me", "error", err, "did", viewer.DID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	writeJSON(w, http.StatusOK, struct {
		DID           string                 `json:"did"`
		Handle        string                 `json:"handle"`
		Conversations []conversationResponse `json:"conversations"`
		Invites       []inviteResponse       `json:"invites"`
	}{
		DID:           viewer.DID,
		Handle:        viewer.Handle,
		Conversations: toConversationResponses(summaries),
		Invites:       toInviteResponses(pending),
	})
}

// Logout ends the browser session. Stored account tokens are kept, so a viewer
// who is out of the browser can still be joined to conversations.
func (s *Server) Logout(w http.ResponseWriter, r *http.Request) {
	if s.DB != nil {
		if token, ok := sessionTokenFromRequest(r); ok {
			sessionKey := hashSessionToken(token)
			if err := s.DB.DeleteATPSession(sessionKey); err != nil {
				slog.Error("atproto: delete session", "error", err)
			}
			if s.Creds != nil {
				s.Creds.DropSession(sessionKey)
			}
		}
	}
	s.clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

// writeLoginErr maps sign-in failures onto client responses. Upstream text is
// never forwarded.
func writeLoginErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, session.ErrInvalidCredentials):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_credentials"})
	case errors.Is(err, session.ErrPDSNotAllowed):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "pds_not_allowed"})
	case errors.Is(err, session.ErrPDSMismatch):
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "pds_mismatch"})
	default:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "login_failed"})
	}
}

// sessionMaxAge is how long a browser session lasts.
func (s *Server) sessionMaxAge() time.Duration {
	if s.Cookie.MaxAge > 0 {
		return time.Duration(s.Cookie.MaxAge) * time.Second
	}
	return defaultSessionMaxAge
}

// setSessionCookie writes the AT Protocol session cookie.
func (s *Server) setSessionCookie(w http.ResponseWriter, token string) {
	maxAge := int(s.sessionMaxAge() / time.Second)
	http.SetCookie(w, &http.Cookie{
		Name:     ATPSessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.Cookie.Secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

// clearSessionCookie removes the AT Protocol session cookie.
func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     ATPSessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.Cookie.Secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// sessionTokenFromRequest reads the raw session cookie value.
func sessionTokenFromRequest(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(ATPSessionCookieName)
	if err != nil {
		return "", false
	}
	token := strings.TrimSpace(cookie.Value)
	if token == "" {
		return "", false
	}
	return token, true
}

// hashSessionToken is the stored form of a session token: the database never
// sees the cookie value itself.
func hashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// newSessionToken returns a fresh random session token.
func newSessionToken() (string, error) {
	b := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// clientKey identifies the caller for pre-authentication rate limiting. It
// believes X-Forwarded-For only from a configured trusted proxy.
func (s *Server) clientKey(r *http.Request) string {
	return s.TrustedProxies.ClientIP(r)
}

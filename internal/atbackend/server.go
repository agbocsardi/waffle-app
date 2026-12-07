// Package atbackend serves the Waffle API on top of the AT Protocol: spaces as
// conversations and space records as videos.
package atbackend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"waffle-app/internal/atproto/groups"
	"waffle-app/internal/atproto/oauth"
	"waffle-app/internal/atproto/session"
	"waffle-app/internal/atproto/spaces"
	"waffle-app/internal/blobcache"
	"waffle-app/internal/clientip"
	"waffle-app/internal/storage"
	"waffle-app/internal/videos"
)

const (
	// ATPSessionCookieName is the browser session cookie for this backend.
	ATPSessionCookieName = "waffle_atp_session"
	// CollectionVideo is the space record collection holding video posts.
	CollectionVideo = "app.waffle.video"
	// SpaceType is the space type used for one Waffle conversation.
	SpaceType = "app.waffle.conversation"
)

// ErrReauthRequired means the stored AT Protocol credentials are no longer
// usable and the user must sign in again.
var ErrReauthRequired = session.ErrReauthRequired

// AccountSource loads and refreshes the stored credentials for an account.
type AccountSource interface {
	Account(ctx context.Context, did string) (spaces.Account, error)
	ForceRefresh(ctx context.Context, did, rejectedAccessJWT string) (spaces.Account, error)
}

// PasswordLogin signs a user in against their PDS with a password.
type PasswordLogin interface {
	Login(ctx context.Context, pdsURL, identifier, password string) (did, handle string, err error)
}

// CredentialSource mints and drops space-scoped credentials for a viewer.
type CredentialSource interface {
	Get(ctx context.Context, v Viewer, space string) (spaces.Credential, error)
	DropSession(sessionKey string)
}

// SpacesAPI is the subset of the spaces client this backend uses.
type SpacesAPI interface {
	CreateSpace(ctx context.Context, owner spaces.Account, spaceType string) (string, error)
	PutMember(ctx context.Context, owner spaces.Account, space, did string, read, write bool) error
	RemoveMember(ctx context.Context, owner spaces.Account, space, did string) error
	DeleteSpace(ctx context.Context, owner spaces.Account, space string) error
	UploadBlob(ctx context.Context, author spaces.Account, mime string, body io.Reader, size int64) (spaces.BlobRef, error)
	CreateRecord(ctx context.Context, author spaces.Account, space, collection, rkey string, record any) (spaces.RecordRef, error)
	DeleteRecord(ctx context.Context, author spaces.Account, space, collection, rkey string) error
	GetSpaceCredential(ctx context.Context, viewer spaces.Account, space string, signer spaces.RequestSigner) (spaces.Credential, error)
	GetRecord(ctx context.Context, cred spaces.Credential, repoDID, collection, rkey string, out any) (spaces.RecordRef, error)
	ListRecords(ctx context.Context, cred spaces.Credential, repoDID, collection, cursor string) ([]spaces.Record, string, error)
	GetBlob(ctx context.Context, cred spaces.Credential, repoDID, cid string) (io.ReadCloser, int64, error)
}

// GroupsAPI is the optional atgrp group-host client used for group-owned Spaces.
type GroupsAPI interface {
	DescribeHost(ctx context.Context) (groups.Description, error)
	CreateGroup(ctx context.Context, user spaces.Account, handle, displayName string) (groups.Group, error)
	CreateSpace(ctx context.Context, user spaces.Account, groupDID, spaceType string) (string, error)
	DeleteSpace(ctx context.Context, user spaces.Account, groupDID, space string) error
	RequestJoin(ctx context.Context, user spaces.Account, groupDID string) error
	AdmitMember(ctx context.Context, user spaces.Account, groupDID, memberDID string) error
	EjectMember(ctx context.Context, user spaces.Account, groupDID, memberDID string) error
	LeaveGroup(ctx context.Context, user spaces.Account, groupDID string) error
}

// HandleResolver resolves a handle to its DID through the handle's own
// records, returning the normalised handle. *oauth.Client implements it.
type HandleResolver interface {
	ResolveHandle(ctx context.Context, raw string) (did, handle string, err error)
}

// Viewer is one signed-in account as seen by a request.
type Viewer struct {
	DID        string
	Handle     string
	SessionKey string
}

// CookieConfig sets the browser session cookie's Secure flag and lifetime in
// seconds; a zero MaxAge uses the default session lifetime.
type CookieConfig struct {
	Secure bool
	MaxAge int
}

// Server holds the AT Protocol backend's dependencies.
type Server struct {
	DB     *storage.DB
	Cookie CookieConfig

	Accounts AccountSource
	LoginSvc PasswordLogin
	Creds    CredentialSource
	Spaces   SpacesAPI
	Groups   GroupsAPI // nil => creator-owned personal spaces
	// Handles resolves a typed handle to its DID when inviting someone.
	Handles HandleResolver

	Blobs *blobcache.Cache
	Queue *videos.Queue

	RateLimiter   *videos.RateLimiter
	LoginLimiter  *videos.RateLimiter
	InviteLimiter *videos.RateLimiter

	TmpDir       string
	BlobMaxBytes int64

	DefaultPDS string
	DevLogin   bool
	Now        func() time.Time

	// OAuth is the AT Protocol OAuth client and OAuthStore persists completed
	// grants. Sealer protects the per-login state both share.
	OAuth       OAuthFlow
	OAuthStore  OAuthStore
	Sealer      *session.Sealer
	OAuthConfig oauth.ClientConfig
	// OAuthLogin mounts the OAuth routes; AllowedHost is the Host header they
	// accept when the app is published behind a name.
	OAuthLogin  bool
	AllowedHost string

	// TrustedProxies resolves the client address for pre-authentication rate
	// limiting. The zero value trusts no proxy and uses the peer address.
	TrustedProxies clientip.Resolver

	lockMu sync.Mutex
	locks  map[string]*conversationLock
}

// conversationLock is a reference-counted mutex for one conversation.
type conversationLock struct {
	mu   sync.Mutex
	refs int
}

// lockConversation serialises state-changing work for one conversation and
// returns the matching unlock func.
func (s *Server) lockConversation(convID string) func() {
	s.lockMu.Lock()
	if s.locks == nil {
		s.locks = make(map[string]*conversationLock)
	}
	lock, ok := s.locks[convID]
	if !ok {
		lock = &conversationLock{}
		s.locks[convID] = lock
	}
	lock.refs++
	s.lockMu.Unlock()

	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		s.lockMu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(s.locks, convID)
		}
		s.lockMu.Unlock()
	}
}

// now returns the server clock, falling back to time.Now.
func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// withAccount runs fn with the account's credentials, refreshing them once if
// the PDS rejects the access token.
func (s *Server) withAccount(ctx context.Context, did string, fn func(spaces.Account) error) error {
	account, err := s.Accounts.Account(ctx, did)
	if err != nil {
		return err
	}
	err = fn(account)
	if err == nil || !errors.Is(err, spaces.ErrUnauthorized) {
		return err
	}
	account, err = s.Accounts.ForceRefresh(ctx, did, account.AccessJWT)
	if err != nil {
		return err
	}
	return fn(account)
}

// tidAlphabet is the AT Protocol base32-sortable alphabet.
const tidAlphabet = "234567abcdefghijklmnopqrstuvwxyz"

// newTID returns a 13-character AT Protocol TID: a 53-bit microsecond timestamp
// with a random 10-bit clock id, base32-sortable encoded.
func newTID() string {
	micros := uint64(time.Now().UnixMicro()) & (1<<53 - 1)
	var clock [2]byte
	if _, err := rand.Read(clock[:]); err != nil {
		slog.Warn("newTID: no randomness available", "error", err)
	}
	value := micros<<10 | uint64(binary.BigEndian.Uint16(clock[:]))&0x3ff

	out := make([]byte, 13)
	for i := len(out) - 1; i >= 0; i-- {
		out[i] = tidAlphabet[value&0x1f]
		value >>= 5
	}
	return string(out)
}

// videoID derives the stable local ID for a video record.
func videoID(space, did, rkey string) string {
	sum := sha256.Sum256([]byte(space + "\n" + did + "\n" + rkey))
	return hex.EncodeToString(sum[:])[:32]
}

// writeJSON writes v as a JSON response with the given status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		slog.Warn("writeJSON: marshal response", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// writeUpstreamErr maps backend errors onto client responses. Upstream error
// text is never forwarded.
func writeUpstreamErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrReauthRequired):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "reauth_required"})
	case errors.Is(err, spaces.ErrForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
	case errors.Is(err, spaces.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
	default:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream_error"})
	}
}

// Config reports which backend this server runs and how to sign in.
func (s *Server) Config(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		Backend    string `json:"backend"`
		DevLogin   bool   `json:"dev_login"`
		OAuthLogin bool   `json:"oauth_login"`
		DefaultPDS string `json:"default_pds"`
	}{
		Backend:    "atproto",
		DevLogin:   s.DevLogin,
		OAuthLogin: s.OAuthLogin,
		DefaultPDS: s.DefaultPDS,
	})
}

// Register mounts the AT Protocol backend's routes on mux. Every route that
// changes state is same-origin guarded, because the session cookie is all a
// cross-site page would need otherwise.
func Register(mux *http.ServeMux, srv *Server) {
	sameOrigin := srv.requireSameOrigin

	mux.HandleFunc("GET /api/config", srv.Config)
	if srv.DevLogin {
		mux.HandleFunc("POST /api/atproto/login", sameOrigin(srv.Login))
	}
	if srv.OAuthLogin {
		mux.HandleFunc("GET "+oauthClientMetadataPath, srv.OAuthClientMetadata)
		mux.HandleFunc("GET /oauth/jwks.json", srv.OAuthJWKS)
		mux.HandleFunc("POST /api/atproto/oauth/start", sameOrigin(srv.OAuthStart))
		mux.HandleFunc("GET /oauth/callback", srv.OAuthCallback)
	}
	mux.HandleFunc("GET /api/me", srv.Me)
	mux.HandleFunc("POST /api/logout", sameOrigin(srv.Logout))

	mux.HandleFunc("POST /api/conversations", sameOrigin(srv.CreateConversation))
	mux.HandleFunc("GET /api/conversations", srv.ListConversations)
	mux.HandleFunc("GET /api/conversations/{id}/members", srv.ConversationMembers)
	mux.HandleFunc("POST /api/conversations/{id}/seen", sameOrigin(srv.MarkSeen))
	mux.HandleFunc("POST /api/conversations/{id}/invites", sameOrigin(srv.InviteMember))
	mux.HandleFunc("DELETE /api/conversations/{id}/invites/{did}", sameOrigin(srv.WithdrawInvite))
	mux.HandleFunc("GET /api/invites", srv.ListInvites)
	mux.HandleFunc("POST /api/invites/{id}/accept", sameOrigin(srv.AcceptInvite))
	mux.HandleFunc("POST /api/invites/{id}/decline", sameOrigin(srv.DeclineInvite))
	mux.HandleFunc("POST /api/conversations/{id}/rename", sameOrigin(srv.RenameConversation))
	mux.HandleFunc("DELETE /api/conversations/{id}/members/{did}", sameOrigin(srv.RemoveMember))

	mux.HandleFunc("POST /api/upload", sameOrigin(srv.UploadVideo))
	mux.HandleFunc("GET /api/videos", srv.ListVideos)
	mux.HandleFunc("DELETE /api/videos/{id}", sameOrigin(srv.DeleteVideo))
	mux.HandleFunc("GET /api/videos/{id}/stream", srv.StreamVideo)
	mux.HandleFunc("GET /api/videos/{id}/poster", srv.PosterVideo)
}

// requireSameOrigin rejects state-changing requests a browser marks as coming
// from another site.
func (s *Server) requireSameOrigin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.sameOriginMutation(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		next(w, r)
	}
}

// sameOriginMutation reports whether a mutation came from this app's own pages.
// Browsers send at least one of Origin, Sec-Fetch-Site and Referer; a request
// carrying none of them is not a cross-site browser request and is allowed.
func (s *Server) sameOriginMutation(r *http.Request) bool {
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		return s.sameOriginAllowed(r)
	}
	switch site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); site {
	case "":
	case "same-origin", "none":
		return true
	default:
		return false
	}
	referer := strings.TrimSpace(r.Header.Get("Referer"))
	if referer == "" {
		return true
	}
	parsed, err := url.Parse(referer)
	if err != nil {
		return false
	}
	return s.allowedOrigin(r, parsed)
}

// requestHostAllowed reports whether the request was addressed to the host this
// server is published under. An empty AllowedHost skips the check.
func (s *Server) requestHostAllowed(r *http.Request) bool {
	if s.AllowedHost == "" {
		return true
	}
	return strings.EqualFold(r.Host, s.AllowedHost)
}

// sameOriginAllowed reports whether a browser Origin header names the host the
// request was sent to. A request without an Origin is allowed.
func (s *Server) sameOriginAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	return s.allowedOrigin(r, parsed)
}

// allowedOrigin reports whether parsed names this server's scheme and host.
func (s *Server) allowedOrigin(r *http.Request, parsed *url.URL) bool {
	if parsed.Host == "" || parsed.User != nil {
		return false
	}
	wantScheme := "http"
	if s.OAuthConfig.PublicURL != "" || s.Cookie.Secure {
		wantScheme = "https"
	}
	if !strings.EqualFold(parsed.Scheme, wantScheme) {
		return false
	}
	return strings.EqualFold(parsed.Host, r.Host)
}

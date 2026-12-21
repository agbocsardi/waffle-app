package mobile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/atproto/httpsig"
	"tangled.org/agbocsardi.com/sippy/core/atproto/identity"
	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/snapshot"
	"tangled.org/agbocsardi.com/sippy/core/store"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

const (
	syncTimeout = 60 * time.Second
	opTimeout   = 30 * time.Second
	refreshSkew = 60 * time.Second

	maxStagedInitBytes      int64 = 200000
	maxStagedSegmentBytes   int64 = 5000000
	maxStagedDurationsBytes int64 = 64 * 1024
	maxStagedSegments             = 1000
)

// syncHTTPClientBuilder is overridden only by package tests that point the
// client at an httptest TLS server; production builds always use the
// SSRF-guarded transport.
var syncHTTPClientBuilder = func(opts transport.Options) (*http.Client, error) {
	return transport.NewClient(opts)
}

// Listener receives session and data change notifications from a signed-in
// WaffleClient. Callbacks may run on any goroutine; the apps marshal UI work.
type Listener interface {
	SessionChanged(session *Session)
	DataChanged(scope string)
}

type remoteClient struct {
	mu sync.Mutex

	session     *Session
	listener    Listener
	httpClient  *http.Client
	oauth       *oauth.Client
	pds         *spaces.Client
	spaceSigner spaces.RequestSigner
	account     spaces.Account
	prover      *dpop.Prover
	dpopSigner  dpop.Signer
	keyringMu   sync.RWMutex
	keyring     *Keyring
	closeOnce   sync.Once
}

func cloneSession(s *Session) *Session {
	if s == nil {
		return nil
	}
	copy := *s
	return &copy
}

// oauthConfigForSession builds a valid oauth.ClientConfig for refreshes.
// RefreshWithSigner only needs Config to validate; the session's ClientID is
// preferred as a native client id when valid, with a safe public fallback for
// sessions created by tests or other native deployment shapes.
func oauthConfigForSession(session *Session) oauth.ClientConfig {
	scope := session.Scope
	if strings.TrimSpace(scope) == "" {
		scope = oauth.ScopeDefault
	}
	cfg := oauth.ClientConfig{
		NativeClientID:    session.ClientID,
		NativeRedirectURI: session.ClientID,
		Scope:             scope,
	}
	if _, err := cfg.MetadataDocument(); err == nil {
		return cfg
	}
	fallback := oauth.ClientConfig{PublicURL: "https://waffle.app", Scope: oauth.ScopeDefault}
	if _, err := fallback.MetadataDocument(); err == nil {
		return fallback
	}
	return fallback
}

// NewWaffleClient opens the cache and wires a signed-in session's OAuth
// refresher, SSRF-guarded transport, DID resolver, space client, request
// signer and optional Listener. Close releases network resources.
func NewWaffleClient(session *Session, signer DPoPSigner, cacheDir string, listener Listener) (*WaffleClient, error) {
	if session == nil {
		return nil, errors.New("mobile: NewWaffleClient needs a session")
	}
	switch {
	case strings.TrimSpace(session.DID) == "":
		return nil, errors.New("mobile: session is missing its DID")
	case strings.TrimSpace(session.PDSURL) == "":
		return nil, errors.New("mobile: session is missing its PDS URL")
	case strings.TrimSpace(session.Issuer) == "":
		return nil, errors.New("mobile: session is missing its issuer")
	case strings.TrimSpace(session.ClientID) == "":
		return nil, errors.New("mobile: session is missing its client id")
	case strings.TrimSpace(session.AccessToken) == "":
		return nil, errors.New("mobile: session is missing its access token")
	}
	adapter, err := newSignerAdapter(signer)
	if err != nil {
		return nil, err
	}
	cache, err := store.Open(cacheDir)
	if err != nil {
		return nil, err
	}

	opts, plcURL := devNetworkConfig()
	httpClient, err := syncHTTPClientBuilder(opts)
	if err != nil {
		return nil, fmt.Errorf("mobile: build sync transport: %w", err)
	}
	resolver, err := identity.NewResolver(httpClient, plcURL)
	if err != nil {
		return nil, fmt.Errorf("mobile: build sync resolver: %w", err)
	}
	cfg := oauthConfigForSession(session)
	oauthClient := &oauth.Client{
		HTTP:       httpClient,
		ResolveDID: resolver.PDSEndpoint,
		Config:     cfg,
		LookupTXT:  lookupTXT,
	}
	pds := &spaces.Client{HTTP: httpClient, Resolve: resolver.PDSEndpoint}
	key, err := dpop.GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("mobile: generate space request key: %w", err)
	}
	spaceSigner, err := httpsig.NewSigner(key)
	if err != nil {
		return nil, fmt.Errorf("mobile: build space request signer: %w", err)
	}
	prover, err := dpop.NewProverWithSigner(adapter)
	if err != nil {
		return nil, fmt.Errorf("mobile: build DPoP prover: %w", err)
	}
	if session.DPoPNonce != "" {
		prover.SetNonce(session.Issuer, session.DPoPNonce)
	}
	acct := spaces.Account{
		DID:       session.DID,
		PDS:       session.PDSURL,
		AccessJWT: session.AccessToken,
		DPoP:      prover,
	}
	remote := &remoteClient{
		session:     cloneSession(session),
		listener:    listener,
		httpClient:  httpClient,
		oauth:       oauthClient,
		pds:         pds,
		spaceSigner: spaceSigner,
		account:     acct,
		prover:      prover,
		dpopSigner:  adapter,
	}
	return &WaffleClient{
		store:    cache,
		cacheDir: cacheDir,
		remote:   remote,
		social:   &social.Client{HTTP: httpClient, BaseURL: social.PublicAppView},
	}, nil
}

func (r *remoteClient) close() {
	if r == nil {
		return
	}
	r.closeOnce.Do(func() {
		if r.httpClient != nil {
			if closer, ok := r.httpClient.Transport.(interface{ CloseIdleConnections() }); ok {
				closer.CloseIdleConnections()
			}
		}
	})
}

// AttachKeyring attaches the user's unlocked PQ account keyring so publishing
// can wrap video CEKs to the viewer's own active key and later playback can
// unwrap them. Passing nil detaches it.
func (c *WaffleClient) AttachKeyring(kr *Keyring) {
	if c == nil || c.remote == nil {
		return
	}
	c.remote.keyringMu.Lock()
	c.remote.keyring = kr
	c.remote.keyringMu.Unlock()
}

func (r *remoteClient) currentKeyring() *Keyring {
	r.keyringMu.RLock()
	defer r.keyringMu.RUnlock()
	return r.keyring
}

func (k *Keyring) activeRecipient(did string) (groupkeys.Recipient, bool) {
	if k == nil {
		return groupkeys.Recipient{}, false
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	for i := len(k.keys) - 1; i >= 0; i-- {
		kp := k.keys[i]
		if _, revoked := k.revoked[kp.KeyID]; revoked {
			continue
		}
		return groupkeys.Recipient{
			DID:       did,
			KeyID:     kp.KeyID,
			Algorithm: kp.Algorithm,
			PublicKey: kp.PublicKey(),
		}, true
	}
	return groupkeys.Recipient{}, false
}

// refreshIfNeededLocked rotates tokens when the session is expired or within
// 60 seconds of expiry. It returns a copy of the new session when rotation
// happened, so the caller can notify the Listener after unlocking.
func (r *remoteClient) refreshIfNeededLocked(ctx context.Context) (*Session, error) {
	if r.session == nil {
		return nil, errors.New("mobile: no session")
	}
	if r.session.AccessToken != "" && r.session.ExpiresAtUnix > time.Now().Add(refreshSkew).Unix() {
		return nil, nil
	}
	if strings.TrimSpace(r.session.RefreshToken) == "" || strings.TrimSpace(r.session.Issuer) == "" ||
		strings.TrimSpace(r.session.ClientID) == "" {
		return nil, fmt.Errorf("mobile: session cannot be refreshed: %w", oauth.ErrReauthRequired)
	}
	tokens, err := r.oauth.RefreshWithSigner(ctx, r.session.DID, r.session.Issuer, r.session.ClientID,
		r.session.RefreshToken, r.dpopSigner, r.session.DPoPNonce)
	if err != nil {
		return nil, err
	}
	next := sessionOf(tokens, r.session.ClientID)
	if next.Scope == "" {
		next.Scope = r.session.Scope
	}
	r.session = next
	r.account.AccessJWT = next.AccessToken
	if next.DPoPNonce != "" {
		r.prover.SetNonce(next.Issuer, next.DPoPNonce)
	}
	return cloneSession(next), nil
}

func (r *remoteClient) notifySession(s *Session) {
	if s == nil {
		return
	}
	r.mu.Lock()
	listener := r.listener
	r.mu.Unlock()
	if listener != nil {
		listener.SessionChanged(cloneSession(s))
	}
}

func (c *WaffleClient) notifyData(scope string) {
	if c == nil || c.remote == nil {
		return
	}
	c.remote.mu.Lock()
	listener := c.remote.listener
	c.remote.mu.Unlock()
	if listener != nil {
		listener.DataChanged(scope)
	}
}

func (c *WaffleClient) runOp(ctx context.Context, fn func(r *remoteClient) error) error {
	if c == nil || c.remote == nil || c.store == nil {
		return errors.New("mobile: client has no signed-in session")
	}
	r := c.remote
	r.mu.Lock()
	changed, err := r.refreshIfNeededLocked(ctx)
	if err != nil {
		r.mu.Unlock()
		return err
	}
	err = fn(r)
	r.mu.Unlock()
	if changed != nil {
		r.notifySession(changed)
	}
	return err
}

func (r *remoteClient) engine(known map[string][]string) *waffle.SyncEngine {
	engine := waffle.NewSyncEngine(r.pds, nil, r.spaceSigner)
	engine.KnownMembers = known
	return engine
}

func (c *WaffleClient) knownMembersBySpace() map[string][]string {
	snap := c.store.Snapshot()
	known := make(map[string][]string, len(snap.Conversations))
	for _, conv := range snap.Conversations {
		known[conv.ID] = append([]string(nil), conv.MemberDIDs...)
	}
	return known
}

func (c *WaffleClient) memberHints(conversationID string) []string {
	snap := c.store.Snapshot()
	for _, conv := range snap.Conversations {
		if conv.ID == conversationID {
			return append([]string(nil), conv.MemberDIDs...)
		}
	}
	return nil
}

// Sync refreshes the session when needed, pulls the viewer's personal space
// and bookmarked conversations, merges remote read state, replaces the cache
// snapshot, and notifies Listener.DataChanged("all").
func (c *WaffleClient) Sync() error {
	if c == nil || c.remote == nil || c.store == nil {
		return errors.New("mobile: client has no signed-in session")
	}
	ctx, cancel := context.WithTimeout(context.Background(), syncTimeout)
	defer cancel()
	var result *waffle.SyncResult
	r := c.remote
	r.mu.Lock()
	changed, err := r.refreshIfNeededLocked(ctx)
	if err == nil {
		engine := r.engine(c.knownMembersBySpace())
		engine.Social = c.social
		result, err = engine.Sync(ctx, r.account)
	}
	r.mu.Unlock()
	if changed != nil {
		r.notifySession(changed)
	}
	if err != nil {
		return err
	}
	if err := c.store.ReplaceWithSeen(result.Snapshot, result.Seen); err != nil {
		return err
	}
	c.notifyData("all")
	return nil
}

func daysFromMask(daysMask int64) []int {
	var days []int
	for day := int64(0); day <= 6; day++ {
		if daysMask&(int64(1)<<uint(day)) != 0 {
			days = append(days, int(day))
		}
	}
	return days
}

func settingsDays(rec waffle.SettingsRecord) []int {
	if len(rec.Days) == 0 {
		return nil
	}
	return append([]int(nil), rec.Days...)
}

// CreateGroup creates a conversation space with shared settings and a
// personal-space bookmark, returning its space URI.
func (c *WaffleClient) CreateGroup(title string, daysMask int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	var id string
	err := c.runOp(ctx, func(r *remoteClient) error {
		var err error
		id, err = r.engine(nil).CreateConversationSpace(ctx, r.account, title, daysFromMask(int64(daysMask)))
		return err
	})
	return id, err
}

func (c *WaffleClient) updateConversation(conversationID string, mutate func(waffle.SettingsRecord, bool) (string, []int)) error {
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	return c.runOp(ctx, func(r *remoteClient) error {
		engine := r.engine(nil)
		hints := c.memberHints(conversationID)
		current, found, err := engine.ConversationSettings(ctx, r.account, conversationID, hints)
		if err != nil {
			return err
		}
		title, days := mutate(current, found)
		return engine.UpdateConversationSettings(ctx, r.account, conversationID, title, days)
	})
}

// Rename changes a conversation's shared title while preserving its days.
func (c *WaffleClient) Rename(conversationID, title string) error {
	newTitle, ok := waffle.RenameTitle(title)
	if !ok {
		return errors.New("mobile: Rename needs a non-blank title of at most 100 characters")
	}
	return c.updateConversation(conversationID, func(current waffle.SettingsRecord, _ bool) (string, []int) {
		return newTitle, settingsDays(current)
	})
}

// SetDays changes a conversation's shared weekday schedule while preserving
// its title. daysMask uses bit 0 Sunday through bit 6 Saturday.
func (c *WaffleClient) SetDays(conversationID string, daysMask int) error {
	return c.updateConversation(conversationID, func(current waffle.SettingsRecord, _ bool) (string, []int) {
		return current.Title, daysFromMask(int64(daysMask))
	})
}

// Invite adds a member by DID or resolves a handle first, then grants read
// and write space access.
func (c *WaffleClient) Invite(conversationID, handleOrDID string) error {
	input := strings.TrimSpace(handleOrDID)
	if input == "" {
		return errors.New("mobile: Invite needs a handle or DID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	return c.runOp(ctx, func(r *remoteClient) error {
		did := input
		if !strings.HasPrefix(strings.ToLower(did), "did:") {
			resolved, _, err := r.oauth.ResolveHandle(ctx, input)
			if err != nil {
				return err
			}
			did = resolved
		}
		if !strings.HasPrefix(strings.ToLower(did), "did:") {
			return errors.New("mobile: Invite did not resolve to a DID")
		}
		return r.engine(nil).InviteMember(ctx, r.account, conversationID, did)
	})
}

// Leave removes the viewer's bookmark and read state for a conversation.
func (c *WaffleClient) Leave(conversationID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	return c.runOp(ctx, func(r *remoteClient) error {
		return r.engine(nil).LeaveConversation(ctx, r.account, conversationID, "")
	})
}

func readBoundedRegularFile(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", filepath.Base(path))
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("%s exceeds %d byte limit", filepath.Base(path), maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s exceeds %d byte limit", filepath.Base(path), maxBytes)
	}
	return data, nil
}

func readStagingMedia(stagingDir string) (initData []byte, segments [][]byte, durations []int64, err error) {
	if strings.TrimSpace(stagingDir) == "" {
		return nil, nil, nil, errors.New("mobile: PublishEncryptedMedia needs a staging directory")
	}
	initData, err = readBoundedRegularFile(filepath.Join(stagingDir, "init.mp4"), maxStagedInitBytes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("mobile: read init.mp4: %w", err)
	}
	rawDurations, err := readBoundedRegularFile(filepath.Join(stagingDir, "durations.json"), maxStagedDurationsBytes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("mobile: read durations.json: %w", err)
	}
	if err := json.Unmarshal(rawDurations, &durations); err != nil {
		return nil, nil, nil, fmt.Errorf("mobile: decode durations.json: %w", err)
	}
	if len(durations) == 0 || len(durations) > maxStagedSegments {
		return nil, nil, nil, fmt.Errorf("mobile: durations.json segment count %d out of range [1, %d]", len(durations), maxStagedSegments)
	}
	segments = make([][]byte, len(durations))
	for i := range durations {
		segments[i], err = readBoundedRegularFile(filepath.Join(stagingDir, fmt.Sprintf("seg-%d.m4s", i)), maxStagedSegmentBytes)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("mobile: read segment %d: %w", i, err)
		}
	}
	return initData, segments, durations, nil
}

// PublishEncryptedMedia reads the staged init, segments and durations from
// stagingDir, seals them under a fresh CEK, wraps the CEK for active
// conversation member keys plus the attached viewer keyring, uploads every
// blob, writes the video record, updates the local cache and notifies
// Listener.DataChanged(conversationID).
func (c *WaffleClient) PublishEncryptedMedia(conversationID, stagingDir string, aspectW, aspectH int64, metadataJSON []byte) (*Waffle, error) {
	if c == nil || c.remote == nil || c.store == nil {
		return nil, errors.New("mobile: client has no signed-in session")
	}
	if _, _, ok := waffle.ParseConversationSpace(conversationID); !ok {
		return nil, fmt.Errorf("mobile: invalid conversation space URI %q", conversationID)
	}
	initData, segments, durations, err := readStagingMedia(stagingDir)
	if err != nil {
		return nil, err
	}
	var meta *media.Metadata
	if len(bytes.TrimSpace(metadataJSON)) > 0 {
		var decoded media.Metadata
		if err := json.Unmarshal(metadataJSON, &decoded); err != nil {
			return nil, fmt.Errorf("mobile: decode metadata JSON: %w", err)
		}
		meta = &decoded
	}
	ctx, cancel := context.WithTimeout(context.Background(), syncTimeout)
	defer cancel()

	var videoID string
	err = c.runOp(ctx, func(r *remoteClient) error {
		engine := r.engine(nil)
		recipients, err := engine.ActiveMemberKeys(ctx, r.account, conversationID, c.memberHints(conversationID))
		if err != nil {
			return err
		}
		byDID := make(map[string]int, len(recipients)+1)
		merged := make([]groupkeys.Recipient, 0, len(recipients)+1)
		addRecipient := func(rec groupkeys.Recipient) {
			if idx, ok := byDID[rec.DID]; ok {
				merged[idx] = rec
				return
			}
			byDID[rec.DID] = len(merged)
			merged = append(merged, rec)
		}
		for _, rec := range recipients {
			addRecipient(rec)
		}
		if keyring := r.currentKeyring(); keyring != nil {
			if rec, ok := keyring.activeRecipient(r.account.DID); ok {
				addRecipient(rec)
			}
		}
		if len(merged) == 0 {
			return errors.New("mobile: no recipient keys available to wrap the video key")
		}
		rkey, rec, _, err := engine.SealAndPublishVideo(ctx, r.account, conversationID,
			initData, segments, durations, aspectW, aspectH, meta, merged)
		if err != nil {
			return err
		}
		createdAt, err := time.Parse(time.RFC3339Nano, rec.CreatedAt)
		if err != nil {
			return fmt.Errorf("mobile: published record createdAt: %w", err)
		}
		posterCID := ""
		if rec.Media.Poster != nil {
			posterCID = rec.Media.Poster.Ref.Link
		}
		cached := snapshot.Video{
			ID:             waffle.VideoID(conversationID, r.account.DID, rkey),
			ConversationID: conversationID,
			AuthorDID:      r.account.DID,
			CreatedAt:      createdAt.UTC(),
			DurationMs:     rec.DurationMs,
			MediaKind:      rec.Media.Kind,
			PosterCID:      posterCID,
		}
		if rec.AspectRatio != nil {
			cached.AspectWidth = rec.AspectRatio.Width
			cached.AspectHeight = rec.AspectRatio.Height
		}
		if err := c.cachePublishedVideo(conversationID, cached, r.account.DID); err != nil {
			return err
		}
		videoID = cached.ID
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.notifyData(conversationID)
	w := c.Waffle(videoID)
	if w == nil {
		return nil, errors.New("mobile: published video is missing from the cache")
	}
	return w, nil
}

func (c *WaffleClient) cachePublishedVideo(conversationID string, video snapshot.Video, viewerDID string) error {
	owner, _, _ := waffle.ParseConversationSpace(conversationID)
	members := []string{viewerDID}
	if owner != "" && owner != viewerDID {
		members = append(members, owner)
	}
	fallback := snapshot.Conversation{
		ID:         conversationID,
		Kind:       waffle.KindGroup,
		OwnerDID:   owner,
		MemberDIDs: members,
		Since:      time.Now().UTC(),
	}
	return c.store.AddVideoEnsuringConversation(fallback, video, true)
}

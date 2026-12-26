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
	"tangled.org/agbocsardi.com/sippy/core/atproto/groups"
	"tangled.org/agbocsardi.com/sippy/core/atproto/httpsig"
	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/runtimecfg"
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

// Listener receives session and data change notifications from a signed-in
// WaffleClient. Callbacks may run on any goroutine; the apps marshal UI work.
type Listener interface {
	SessionChanged(session *Session)
	DataChanged(scope string)
}

type remoteClient struct {
	mu sync.Mutex

	coord               *SessionCoordinator
	ownsCoord           bool
	listener            Listener
	spaceSigner         spaces.RequestSigner
	account             spaces.Account
	groupHost           string
	lastPushedReadState map[string]time.Time
	keyringMu           sync.RWMutex
	keyring             *Keyring
	closeOnce           sync.Once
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

// NewWaffleClient opens the cache (resetting it if bound to a different
// account DID) and wires a signed-in session's OAuth refresher, SSRF-guarded
// transport, DID resolver, space client, request signer and optional Listener.
// Close releases network resources.
func NewWaffleClient(session *Session, signer DPoPSigner, cacheDir string, listener Listener) (*WaffleClient, error) {
	coord, err := newSessionCoordinatorWithBuilder(session, signer, listener, runtimecfg.SyncClientBuilder)
	if err != nil {
		return nil, err
	}
	client, err := newWaffleClientWithCoordinator(coord, true, cacheDir, listener)
	if err != nil {
		coord.Close()
		return nil, err
	}
	return client, nil
}

// NewWaffleClientWithCoordinator opens the cache (resetting it if bound to a
// different account DID) and shares coord's single refresh authority and DPoP
// prover with UploadManager and ProfileClient.
func NewWaffleClientWithCoordinator(coord *SessionCoordinator, cacheDir string, listener Listener) (*WaffleClient, error) {
	if coord == nil {
		return nil, errors.New("mobile: NewWaffleClientWithCoordinator needs a SessionCoordinator")
	}
	return newWaffleClientWithCoordinator(coord, false, cacheDir, listener)
}

func newWaffleClientWithCoordinator(coord *SessionCoordinator, ownsCoord bool, cacheDir string, listener Listener) (*WaffleClient, error) {
	sess := coord.Session()
	if sess == nil {
		return nil, errors.New("mobile: coordinator has no session")
	}
	cache, err := store.Open(cacheDir)
	if err != nil {
		return nil, err
	}
	if snap := cache.Snapshot(); snap.ViewerDID != sess.DID &&
		(snap.ViewerDID != "" || len(snap.Conversations) > 0 || len(snap.Videos) > 0 || len(snap.People) > 0 || len(cache.SeenIDs()) > 0) {
		if err := cache.ResetForViewer(sess.DID); err != nil {
			return nil, fmt.Errorf("mobile: reset cache for account switch: %w", err)
		}
	}
	key, err := dpop.GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("mobile: generate space request key: %w", err)
	}
	spaceSigner, err := httpsig.NewSigner(key)
	if err != nil {
		return nil, fmt.Errorf("mobile: build space request signer: %w", err)
	}
	acct := coord.accountFor(sess)
	remote := &remoteClient{
		coord:               coord,
		ownsCoord:           ownsCoord,
		listener:            listener,
		spaceSigner:         spaceSigner,
		account:             acct,
		lastPushedReadState: make(map[string]time.Time),
	}
	return &WaffleClient{
		store:    cache,
		cacheDir: cacheDir,
		remote:   remote,
		social:   coord.socialClient(),
	}, nil
}

func (r *remoteClient) now() time.Time {
	return r.coord.currentTime()
}

func (r *remoteClient) updateSession(expectedRefreshToken string, next *Session) (bool, error) {
	if r == nil || r.coord == nil {
		return false, errors.New("mobile: client has no signed-in session")
	}
	return r.coord.UpdateSession(expectedRefreshToken, next)
}

func (r *remoteClient) setGroupHost(host string) {
	r.mu.Lock()
	r.groupHost = host
	r.mu.Unlock()
}

func (r *remoteClient) attachKeyring(kr *Keyring) {
	r.keyringMu.Lock()
	r.keyring = kr
	r.keyringMu.Unlock()
}

func (r *remoteClient) notifyData(scope string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	listener := r.listener
	r.mu.Unlock()
	if listener != nil {
		listener.DataChanged(scope)
	}
}

func (r *remoteClient) runOp(ctx context.Context, fn func(*remoteClient) error) error {
	if r == nil || r.coord == nil {
		return errors.New("mobile: client has no signed-in session")
	}
	return r.coord.retrySpaces(ctx, r.listener, func(acct spaces.Account) error {
		r.mu.Lock()
		r.account = acct
		err := fn(r)
		r.mu.Unlock()
		return err
	})
}

func (r *remoteClient) sync(ctx context.Context, social *social.Client, known map[string][]string, store *store.Store) error {
	if r == nil || r.coord == nil {
		return errors.New("mobile: client has no signed-in session")
	}
	return r.coord.retrySpaces(ctx, r.listener, func(acct spaces.Account) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.account = acct
		engine := r.engine(known)
		engine.Social = social
		result, err := engine.Sync(ctx, acct)
		if err != nil {
			return err
		}
		return store.ReplaceWithSeen(result.Snapshot, result.Seen)
	})
}

func (r *remoteClient) close() {
	if r == nil {
		return
	}
	r.closeOnce.Do(func() {
		if r.ownsCoord && r.coord != nil {
			r.coord.Close()
		}
	})
}

// UpdateSession adopts an externally rotated session if expectedRefreshToken
// matches the current refresh token (CAS-safe).
func (c *WaffleClient) UpdateSession(expectedRefreshToken string, next *Session) (bool, error) {
	if c == nil || c.remote == nil {
		return false, errors.New("mobile: client has no signed-in session")
	}
	return c.remote.updateSession(expectedRefreshToken, next)
}

// SetGroupHost configures the atgrp group host origin (https://...) used for
// creating and managing named group conversations. Passing an empty string
// clears the group host.
func (c *WaffleClient) SetGroupHost(hostURL string) error {
	if c == nil || c.remote == nil {
		return errors.New("mobile: client has no signed-in session")
	}
	trimmed := strings.TrimSpace(hostURL)
	if trimmed != "" {
		origin, err := uploadPDSOrigin(trimmed)
		if err != nil {
			return fmt.Errorf("mobile: invalid group host: %w", err)
		}
		trimmed = origin
	}
	c.remote.setGroupHost(trimmed)
	return nil
}

// AttachKeyring attaches the user's unlocked PQ account keyring so publishing
// can wrap video CEKs to the viewer's own active key and later playback can
// unwrap them. Passing nil detaches it.
func (c *WaffleClient) AttachKeyring(kr *Keyring) {
	if c == nil || c.remote == nil {
		return
	}
	c.remote.attachKeyring(kr)
}

func (r *remoteClient) currentKeyring() *Keyring {
	r.keyringMu.RLock()
	defer r.keyringMu.RUnlock()
	return r.keyring
}

func (k *Keyring) activeRecipient(did string) (groupkeys.Recipient, bool) {
	if k == nil || k.inner == nil {
		return groupkeys.Recipient{}, false
	}
	return k.inner.ActiveRecipient(did)
}

func (c *WaffleClient) notifyData(scope string) {
	if c == nil || c.remote == nil {
		return
	}
	c.remote.notifyData(scope)
}

func (c *WaffleClient) runOp(ctx context.Context, fn func(r *remoteClient) error) error {
	if c == nil || c.remote == nil || c.store == nil {
		return errors.New("mobile: client has no signed-in session")
	}
	return c.remote.runOp(ctx, fn)
}

func (r *remoteClient) engine(known map[string][]string) *waffle.SyncEngine {
	engine := r.coord.syncEngine(r.groupHost, r.spaceSigner)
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
// snapshot under the session serialization lock so concurrent lifecycle
// mutations cannot be overwritten out of order, and notifies
// Listener.DataChanged("all") outside the lock.
func (c *WaffleClient) Sync() error {
	if c == nil || c.remote == nil || c.store == nil {
		return errors.New("mobile: client has no signed-in session")
	}
	ctx, cancel := context.WithTimeout(context.Background(), syncTimeout)
	defer cancel()
	if err := c.remote.sync(ctx, c.social, c.knownMembersBySpace(), c.store); err != nil {
		return err
	}
	c.notifyData("all")
	return nil
}

// IsPermissionDenied reports whether err failed because the caller's role or
// conversation kind does not allow the requested lifecycle operation.
func IsPermissionDenied(err error) bool {
	return errors.Is(err, waffle.ErrPermissionDenied)
}

// IsGroupHostRequired reports whether err failed because an atgrp group host
// could not be resolved or configured for a group-owned conversation.
func IsGroupHostRequired(err error) bool {
	return errors.Is(err, waffle.ErrGroupHostRequired)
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

func weekdaysFromMask(daysMask int64) []time.Weekday {
	var days []time.Weekday
	for day := int64(0); day <= 6; day++ {
		if daysMask&(int64(1)<<uint(day)) != 0 {
			days = append(days, time.Weekday(day))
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

func (r *remoteClient) resolveMemberDID(ctx context.Context, handleOrDID, op string) (did, handle string, err error) {
	input := strings.TrimSpace(handleOrDID)
	if input == "" {
		return "", "", fmt.Errorf("mobile: %s needs a handle or DID", op)
	}
	if strings.HasPrefix(strings.ToLower(input), "did:") {
		if !waffle.IsValidDID(input) {
			return "", "", fmt.Errorf("mobile: %s received invalid DID %q", op, input)
		}
		return input, "", nil
	}
	resolved, err := r.coord.resolveHandle(ctx, input)
	if err != nil {
		return "", "", err
	}
	if !waffle.IsValidDID(resolved) {
		return "", "", fmt.Errorf("mobile: %s did not resolve to a valid DID", op)
	}
	return resolved, input, nil
}

func (c *WaffleClient) conversationViewByID(id string) *Conversation {
	view := c.snapshotView()
	conv, ok := view.convs[id]
	if !ok {
		return nil
	}
	return view.conversation(conv)
}

// CreateGroup creates a conversation space with shared settings and a
// personal-space bookmark, updates the local cache, notifies Listener, and
// returns its space URI.
func (c *WaffleClient) CreateGroup(title string, daysMask int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	var id string
	err := c.runOp(ctx, func(r *remoteClient) error {
		days := daysFromMask(int64(daysMask))
		known := make(map[string]bool)
		for _, conv := range c.store.Snapshot().Conversations {
			known[conv.ID] = true
		}
		engine := r.engine(nil)
		// Reconcile a previous attempt whose remote CreateSpace succeeded but
		// whose local cache write failed, so retrying CreateGroup never creates
		// a duplicate remote conversation.
		if existing, found, rerr := engine.FindCreatedGroup(ctx, r.account, title, days, known); rerr != nil {
			return rerr
		} else if found {
			id = existing.ID
			people := []snapshot.Person{{DID: r.account.DID}}
			for _, did := range existing.MemberDIDs {
				if did != "" && did != r.account.DID {
					people = append(people, snapshot.Person{DID: did})
				}
			}
			return c.store.UpsertConversation(r.account.DID, existing, people...)
		}
		var err error
		id, err = engine.CreateConversationSpace(ctx, r.account, title, days)
		if err != nil {
			return err
		}
		ownerDID, _, ok := waffle.ParseConversationSpace(id)
		if !ok {
			ownerDID = r.account.DID
		}
		conv := snapshot.Conversation{
			ID:         id,
			Kind:       waffle.KindGroup,
			Title:      waffle.CreateTitle(title),
			OwnerDID:   ownerDID,
			MemberDIDs: []string{r.account.DID},
			Days:       weekdaysFromMask(int64(daysMask)),
			Since:      r.now().UTC(),
		}
		return c.store.UpsertConversation(r.account.DID, conv, snapshot.Person{DID: r.account.DID})
	})
	if err != nil {
		return "", err
	}
	c.notifyData(id)
	return id, nil
}

// StartDirect opens or creates the single 1:1 conversation with handleOrDID by
// checking the viewer's authoritative personal-space bookmarks first (so
// deduplication holds even on an empty cache or after peer withdrawal).
func (c *WaffleClient) StartDirect(handleOrDID string) (*Conversation, error) {
	if strings.TrimSpace(handleOrDID) == "" {
		return nil, errors.New("mobile: StartDirect needs a handle or DID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	var convID string
	err := c.runOp(ctx, func(r *remoteClient) error {
		peerDID, peerHandle, err := r.resolveMemberDID(ctx, handleOrDID, "StartDirect")
		if err != nil {
			return err
		}
		conv, err := r.engine(nil).StartDirectSpace(ctx, r.account, peerDID, nil)
		if err != nil {
			return err
		}
		if err := c.store.UpsertConversation(r.account.DID, conv,
			snapshot.Person{DID: r.account.DID},
			snapshot.Person{DID: peerDID, Handle: peerHandle},
		); err != nil {
			return err
		}
		convID = conv.ID
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.notifyData(convID)
	conv := c.conversationViewByID(convID)
	if conv == nil {
		return nil, errors.New("mobile: direct conversation is missing from the cache")
	}
	return conv, nil
}

// Accept joins a conversation space by URI after verifying real access on the
// owner's PDS or atgrp group host, bookmarks it in the viewer's personal space
// (preserving preferences such as Muted), updates the local cache, notifies
// Listener, and returns the conversation.
func (c *WaffleClient) Accept(conversationID string) (*Conversation, error) {
	return c.AcceptWithHints(conversationID, nil)
}

// AcceptWithHints behaves like Accept and accepts optional out-of-band member
// DID hints for non-atgrp group spaces where non-owners cannot list members.
func (c *WaffleClient) AcceptWithHints(conversationID string, memberDIDs *StringList) (*Conversation, error) {
	if strings.TrimSpace(conversationID) == "" {
		return nil, errors.New("mobile: Accept needs a conversation space URI")
	}
	if canonical, ok := waffle.CanonicalConversationSpace(conversationID); ok {
		conversationID = canonical
	}
	var hints []string
	hints = append(hints, c.memberHints(conversationID)...)
	if memberDIDs != nil {
		for i := 0; i < memberDIDs.Len(); i++ {
			hints = append(hints, memberDIDs.Get(i))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	var canonicalID string
	err := c.runOp(ctx, func(r *remoteClient) error {
		conv, err := r.engine(nil).AcceptInvitationWithHints(ctx, r.account, conversationID, hints)
		if err != nil {
			return err
		}
		canonicalID = conv.ID
		people := make([]snapshot.Person, 0, len(conv.MemberDIDs))
		for _, did := range conv.MemberDIDs {
			people = append(people, snapshot.Person{DID: did})
		}
		return c.store.UpsertConversation(r.account.DID, conv, people...)
	})
	if err != nil {
		return nil, err
	}
	c.notifyData(canonicalID)
	conv := c.conversationViewByID(canonicalID)
	if conv == nil {
		return nil, errors.New("mobile: accepted conversation is missing from the cache")
	}
	return conv, nil
}

// PublishDeclaration publishes the attached Keyring's public
// app.sippy.temp.declaration record (rkey: self) to the viewer's public repo.
func (c *WaffleClient) PublishDeclaration() error {
	if c == nil || c.remote == nil {
		return errors.New("mobile: client has no signed-in session")
	}
	kr := c.remote.currentKeyring()
	if kr == nil {
		return errors.New("mobile: PublishDeclaration needs an attached keyring")
	}
	rec := waffle.DeclarationRecord{
		Type: waffle.CollectionDeclaration,
		Keys: kr.publicEntries(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	return c.runOp(ctx, func(r *remoteClient) error {
		return r.engine(nil).PublishDeclaration(ctx, r.account, rec)
	})
}

// PublishMemberKey publishes the attached Keyring's in-space
// app.sippy.temp.memberKey record (rkey: self) inside conversationID.
func (c *WaffleClient) PublishMemberKey(conversationID string) error {
	if c == nil || c.remote == nil {
		return errors.New("mobile: client has no signed-in session")
	}
	kr := c.remote.currentKeyring()
	if kr == nil {
		return errors.New("mobile: PublishMemberKey needs an attached keyring")
	}
	rec := waffle.MemberKeyRecord{
		Type: waffle.CollectionMemberKey,
		Keys: kr.publicEntries(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	return c.runOp(ctx, func(r *remoteClient) error {
		return r.engine(nil).PublishMemberKey(ctx, r.account, conversationID, rec)
	})
}

// PublishKeyBackup validates and stores a sealed app.sippy.temp.keyBackup
// record JSON in the viewer's personal space.
func (c *WaffleClient) PublishKeyBackup(backupJSON []byte) error {
	var rec waffle.KeyBackupRecord
	if err := json.Unmarshal(backupJSON, &rec); err != nil {
		return fmt.Errorf("mobile: decode keyBackup JSON: %w", err)
	}
	if err := rec.Validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	return c.runOp(ctx, func(r *remoteClient) error {
		return r.engine(nil).PutKeyBackup(ctx, r.account, rec)
	})
}

// FetchKeyBackup reads and validates the viewer's sealed
// app.sippy.temp.keyBackup record JSON from their personal space.
func (c *WaffleClient) FetchKeyBackup() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	var rec waffle.KeyBackupRecord
	err := c.runOp(ctx, func(r *remoteClient) error {
		var err error
		rec, err = r.engine(nil).GetKeyBackup(ctx, r.account)
		return err
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(rec)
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

// Rename changes a group conversation's shared title while preserving its
// days. Only the owner of a group may rename it.
func (c *WaffleClient) Rename(conversationID, title string) error {
	if _, ok := waffle.RenameTitle(title); !ok {
		return errors.New("mobile: Rename needs a non-blank title of at most 100 characters")
	}
	if canonical, ok := waffle.CanonicalConversationSpace(conversationID); ok {
		conversationID = canonical
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	err := c.runOp(ctx, func(r *remoteClient) error {
		rec, err := r.engine(nil).RenameConversation(ctx, r.account, conversationID, title, c.memberHints(conversationID))
		if err != nil {
			return err
		}
		return c.store.UpdateConversation(conversationID, func(conv *store.Conversation) bool {
			conv.Title = rec.Title
			return true
		})
	})
	if err != nil {
		return err
	}
	c.notifyData(conversationID)
	return nil
}

// SetDays changes a conversation's shared weekday schedule while preserving
// its title. daysMask uses bit 0 Sunday through bit 6 Saturday.
func (c *WaffleClient) SetDays(conversationID string, daysMask int) error {
	if canonical, ok := waffle.CanonicalConversationSpace(conversationID); ok {
		conversationID = canonical
	}
	days := daysFromMask(int64(daysMask))
	if err := c.updateConversation(conversationID, func(current waffle.SettingsRecord, _ bool) (string, []int) {
		return current.Title, days
	}); err != nil {
		return err
	}
	weekdays := weekdaysFromMask(int64(daysMask))
	if err := c.store.UpdateConversation(conversationID, func(conv *store.Conversation) bool {
		conv.Days = weekdays
		return true
	}); err != nil {
		return err
	}
	c.notifyData(conversationID)
	return nil
}

// Invite adds a member by DID or resolves a handle first, then grants read
// and write space access. Only the owner of a group may invite.
func (c *WaffleClient) Invite(conversationID, handleOrDID string) error {
	if strings.TrimSpace(handleOrDID) == "" {
		return errors.New("mobile: Invite needs a handle or DID")
	}
	if canonical, ok := waffle.CanonicalConversationSpace(conversationID); ok {
		conversationID = canonical
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	err := c.runOp(ctx, func(r *remoteClient) error {
		did, handle, err := r.resolveMemberDID(ctx, handleOrDID, "Invite")
		if err != nil {
			return err
		}
		if err := r.engine(nil).InviteMember(ctx, r.account, conversationID, did); err != nil {
			return err
		}
		snap := c.store.Snapshot()
		for _, conv := range snap.Conversations {
			if conv.ID != conversationID {
				continue
			}
			has := false
			for _, existing := range conv.MemberDIDs {
				if existing == did {
					has = true
					break
				}
			}
			if !has {
				conv.MemberDIDs = append(conv.MemberDIDs, did)
			}
			return c.store.UpsertConversation(r.account.DID, conv, snapshot.Person{DID: did, Handle: handle})
		}
		return nil
	})
	if err != nil {
		return err
	}
	c.notifyData(conversationID)
	return nil
}

// Remove revokes another member's access to a group conversation. Only the
// owner of a group may remove another member; a 1:1 owner cannot remove the peer.
func (c *WaffleClient) Remove(conversationID, handleOrDID string) error {
	if strings.TrimSpace(handleOrDID) == "" {
		return errors.New("mobile: Remove needs a handle or DID")
	}
	if canonical, ok := waffle.CanonicalConversationSpace(conversationID); ok {
		conversationID = canonical
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	err := c.runOp(ctx, func(r *remoteClient) error {
		did, _, err := r.resolveMemberDID(ctx, handleOrDID, "Remove")
		if err != nil {
			return err
		}
		if err := r.engine(nil).RemoveMember(ctx, r.account, conversationID, did); err != nil {
			// If remote already removed did (e.g. retry after local cache write
			// failure), still reconcile the stale local cache entry if present.
			if !errors.Is(err, spaces.ErrNotFound) || !c.cachedHasMember(conversationID, did) {
				return err
			}
		}
		return c.store.UpdateConversation(conversationID, func(conv *store.Conversation) bool {
			filtered := make([]string, 0, len(conv.MemberDIDs))
			removed := false
			for _, m := range conv.MemberDIDs {
				if m == did {
					removed = true
					continue
				}
				filtered = append(filtered, m)
			}
			if !removed {
				return false
			}
			conv.MemberDIDs = filtered
			return true
		})
	})
	if err != nil {
		return err
	}
	c.notifyData(conversationID)
	return nil
}

func (c *WaffleClient) cachedHasMember(conversationID, did string) bool {
	snap := c.store.Snapshot()
	for _, conv := range snap.Conversations {
		if conv.ID != conversationID {
			continue
		}
		for _, m := range conv.MemberDIDs {
			if m == did {
				return true
			}
		}
	}
	return false
}

// Withdraw cancels an invitation by revoking the invitee's space access on
// either a group or a 1:1 conversation owned by the viewer.
func (c *WaffleClient) Withdraw(conversationID, handleOrDID string) error {
	if strings.TrimSpace(handleOrDID) == "" {
		return errors.New("mobile: Withdraw needs a handle or DID")
	}
	if canonical, ok := waffle.CanonicalConversationSpace(conversationID); ok {
		conversationID = canonical
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	err := c.runOp(ctx, func(r *remoteClient) error {
		did, _, err := r.resolveMemberDID(ctx, handleOrDID, "Withdraw")
		if err != nil {
			return err
		}
		if err := r.engine(nil).WithdrawInvitation(ctx, r.account, conversationID, did); err != nil {
			if !errors.Is(err, spaces.ErrNotFound) || !c.cachedHasMember(conversationID, did) {
				return err
			}
		}
		return c.store.UpdateConversation(conversationID, func(conv *store.Conversation) bool {
			filtered := make([]string, 0, len(conv.MemberDIDs))
			removed := false
			for _, m := range conv.MemberDIDs {
				if m == did {
					removed = true
					continue
				}
				filtered = append(filtered, m)
			}
			if !removed {
				return false
			}
			conv.MemberDIDs = filtered
			return true
		})
	})
	if err != nil {
		return err
	}
	c.notifyData(conversationID)
	return nil
}

func (r *remoteClient) groupClientFor(ctx context.Context, ownerDID string) (*groups.Client, error) {
	return r.coord.groupClientFor(ctx, r.groupHost, ownerDID)
}

// Leave removes the viewer's bookmark and read state for a conversation and
// drops it from the local cache. Only non-owner members may leave.
func (c *WaffleClient) Leave(conversationID string) error {
	if canonical, ok := waffle.CanonicalConversationSpace(conversationID); ok {
		conversationID = canonical
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	err := c.runOp(ctx, func(r *remoteClient) error {
		ownerDID, _, validSpace := waffle.ParseConversationSpace(conversationID)
		cachedConv := c.conversationViewByID(conversationID)
		if err := r.engine(nil).LeaveConversation(ctx, r.account, conversationID, ""); err != nil {
			// If a previous Leave succeeded remotely (deleted LeaveGroup + bookmark)
			// and only the local store RemoveConversation failed, reconcile the
			// stale cache entry on retry when the viewer is not the owner.
			if !(errors.Is(err, waffle.ErrPermissionDenied) && validSpace && cachedConv != nil && ownerDID != r.account.DID) {
				return err
			}
			// Verify we are not an atgrp owner/admin before reconciling. When
			// no group host is configured or ownerDID resolves to another host,
			// the space is a plain simplespace (and ownerDID != viewer already
			// proves the viewer is not the owner), so no org.atgrp call is made.
			// On a matching configured group host, a forbidden or 404/501 lookup
			// means the viewer is no longer a member (or the group is gone);
			// other lookup errors fail closed.
			grp, gerr := r.groupClientFor(ctx, ownerDID)
			if gerr != nil {
				return err
			}
			if grp != nil {
				info, gerr := grp.GetGroup(ctx, r.account, ownerDID)
				if gerr == nil {
					// Any active role means the remote leave/removal did not
					// actually complete; only an empty role list is the
					// retry-after-remote-success state safe to reconcile.
					for _, role := range info.ViewerRoles {
						if strings.TrimSpace(role) != "" {
							return err
						}
					}
				} else {
					var xerr *spaces.XRPCError
					notFound := errors.As(gerr, &xerr) && (xerr.Status == http.StatusNotFound || xerr.Status == http.StatusNotImplemented)
					if !errors.Is(gerr, spaces.ErrForbidden) && !notFound {
						return err
					}
				}
			}
		}
		return c.store.RemoveConversation(conversationID)
	})
	if err != nil {
		return err
	}
	c.notifyData("all")
	return nil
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
	canonical, ok := waffle.CanonicalConversationSpace(conversationID)
	if !ok {
		return nil, fmt.Errorf("mobile: invalid conversation space URI %q", conversationID)
	}
	conversationID = canonical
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
		Since:      c.remote.now().UTC(),
	}
	return c.store.AddVideoEnsuringConversation(fallback, video, true)
}

// Int64List is a gomobile-friendly list of int64 values.
type Int64List struct {
	items []int64
}

// NewInt64List makes an empty list.
func NewInt64List() *Int64List {
	return &Int64List{}
}

func (l *Int64List) add(v int64) {
	l.items = append(l.items, v)
}

// Len reports how many values the list holds.
func (l *Int64List) Len() int {
	if l == nil {
		return 0
	}
	return len(l.items)
}

// Get returns the value at i, or 0 when i is out of range.
func (l *Int64List) Get(i int) int64 {
	if l == nil || i < 0 || i >= len(l.items) {
		return 0
	}
	return l.items[i]
}

// NextReminders returns up to count upcoming due-day local midnights for the
// cached conversations, strictly after nowMs, as unix milliseconds. The list
// is never nil on success; an invalid time zone returns an error.
func (c *WaffleClient) NextReminders(nowMs int64, tz string, count int) (*Int64List, error) {
	loc, err := loadLocation(tz)
	if err != nil {
		return nil, err
	}
	view := c.snapshotView()
	now := time.UnixMilli(nowMs)
	out := NewInt64List()
	for _, t := range waffle.NextReminders(view.dayConversations(), now, loc, count) {
		out.add(t.UnixMilli())
	}
	return out, nil
}

// latestLocallySeenAt finds the newest CreatedAt among locally seen videos of
// conversationID.
func (c *WaffleClient) latestLocallySeenAt(conversationID string) (time.Time, bool) {
	view := c.snapshotView()
	var latest time.Time
	found := false
	for _, i := range view.byConversation[conversationID] {
		video := view.snap.Videos[i]
		if !c.store.Seen(video.ID) {
			continue
		}
		if !found || video.CreatedAt.After(latest) {
			latest = video.CreatedAt
			found = true
		}
	}
	return latest, found
}

// PushReadState computes the viewer's latest locally seen video time for
// conversationID under the session lock and pushes it monotonically to their
// personal-space readState sidecar (never regressing a newer pushed cursor).
func (c *WaffleClient) PushReadState(conversationID string) error {
	if c == nil || c.remote == nil || c.store == nil {
		return errors.New("mobile: client has no signed-in session")
	}
	if canonical, ok := waffle.CanonicalConversationSpace(conversationID); ok {
		conversationID = canonical
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	return c.runOp(ctx, func(r *remoteClient) error {
		latest, ok := c.latestLocallySeenAt(conversationID)
		if !ok {
			return nil
		}
		if prev, hasPrev := r.lastPushedReadState[conversationID]; hasPrev && !latest.After(prev) {
			return nil
		}
		if err := r.engine(nil).PushReadState(ctx, r.account, conversationID, "", latest); err != nil {
			return err
		}
		r.lastPushedReadState[conversationID] = latest
		return nil
	})
}

// MarkSeenAndSync records waffles as watched locally first, then pushes the
// conversation readState cursor for each affected conversation when signed in.
// A local write failure is returned directly; a remote push failure is
// returned after the local state has already been saved.
func (c *WaffleClient) MarkSeenAndSync(ids *StringList) error {
	if c == nil || c.store == nil || ids == nil || ids.Len() == 0 {
		return nil
	}
	if err := c.MarkSeen(ids); err != nil {
		return err
	}
	if c.remote == nil {
		return nil
	}
	view := c.snapshotView()
	seen := make(map[string]struct{})
	var conversations []string
	for i := 0; i < ids.Len(); i++ {
		idx, ok := view.videos[ids.Get(i)]
		if !ok {
			continue
		}
		convID := view.snap.Videos[idx].ConversationID
		if convID == "" {
			continue
		}
		if _, ok := seen[convID]; ok {
			continue
		}
		seen[convID] = struct{}{}
		conversations = append(conversations, convID)
	}
	var errs []error
	for _, convID := range conversations {
		if err := c.PushReadState(convID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// OpenRemoteMedia fetches and opens one encrypted waffle from the network: it
// reads the video record, fetches and caches the key envelope, unwraps the
// per-video CEK with the attached keyring, and returns a MediaSource whose
// missing init/segment/metadata blobs are downloaded and verified on demand.
func (c *WaffleClient) OpenRemoteMedia(waffleID string) (*MediaSource, error) {
	if c == nil || c.remote == nil || c.store == nil {
		return nil, errors.New("mobile: client has no signed-in session")
	}
	keyring := c.remote.currentKeyring()
	if keyring == nil {
		return nil, errors.New("mobile: OpenRemoteMedia needs an attached keyring")
	}
	space, authorDID, rkey, ok := waffle.ParseVideoID(waffleID)
	if !ok {
		return nil, fmt.Errorf("mobile: invalid waffle ID %q", waffleID)
	}
	if c.cacheDir == "" {
		return nil, errors.New("mobile: OpenRemoteMedia needs a cache directory")
	}
	blobDir := filepath.Join(c.cacheDir, "blobs")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		return nil, fmt.Errorf("mobile: create blob cache: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	var record waffle.VideoRecord
	var viewerDID string
	err := c.runOp(ctx, func(r *remoteClient) error {
		viewerDID = r.account.DID
		var err error
		record, err = r.engine(nil).FetchVideoRecord(ctx, r.account, space, authorDID, rkey)
		return err
	})
	if err != nil {
		return nil, err
	}
	if record.Media.Kind != waffle.MediaKindEncrypted {
		return nil, fmt.Errorf("mobile: media is %s, not encrypted", record.Media.Kind)
	}
	if !record.Media.Playable() {
		return nil, fmt.Errorf("mobile: media scheme %q is not playable", record.Media.Scheme)
	}
	if record.Media.Key == nil || record.Media.Key.Kind != waffle.MediaKeyKindRecipientEnvelope {
		return nil, errors.New("mobile: video record has no supported PQ key envelope")
	}

	envRef := record.Media.Key.Envelope
	envBytes, err := readLocalBlob(blobDir, envRef)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("mobile: read key envelope: %w", err)
		}
		fetchCtx, fetchCancel := context.WithTimeout(context.Background(), opTimeout)
		defer fetchCancel()
		if err := c.runOp(fetchCtx, func(r *remoteClient) error {
			var err error
			envBytes, err = r.engine(nil).DownloadVerifiedBlob(fetchCtx, r.account, space, authorDID, envRef)
			return err
		}); err != nil {
			return nil, fmt.Errorf("mobile: fetch key envelope: %w", err)
		}
		if err := waffle.VerifyBlob(envRef, envBytes); err != nil {
			return nil, fmt.Errorf("%w: %s", err, envRef.Ref.Link)
		}
		if err := writeBlobAtomic(blobDir, envRef.Ref.Link, envBytes); err != nil {
			return nil, fmt.Errorf("mobile: cache key envelope: %w", err)
		}
	}

	cek, err := keyring.UnwrapVideoKey(space, authorDID, rkey, viewerDID, envBytes)
	if err != nil {
		return nil, err
	}

	fetcher := func(ref spaces.BlobRef) ([]byte, error) {
		fetchCtx, fetchCancel := context.WithTimeout(context.Background(), opTimeout)
		defer fetchCancel()
		var data []byte
		err := c.runOp(fetchCtx, func(r *remoteClient) error {
			var err error
			data, err = r.engine(nil).DownloadVerifiedBlob(fetchCtx, r.account, space, authorDID, ref)
			return err
		})
		if err != nil {
			return nil, err
		}
		return data, nil
	}
	return newMediaSource(record, blobDir, cek, fetcher)
}

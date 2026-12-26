package waffle

import (
	"context"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/groups"
	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/snapshot"
	"tangled.org/agbocsardi.com/sippy/core/waffle/records/synccore"
)

const (
	atgrpMembersSpaceType     = synccore.ATGRPMembersSpaceType
	atgrpMembershipCollection = synccore.ATGRPMembershipCollection
)

// SyncEngine is the network sync and conversation management engine over
// spaces.Client (and an optional groups.Client for group-host deployments).
// It holds no session state: callers pass the authenticated account for each
// operation, so one engine can serve a session's whole lifetime.
type SyncEngine struct {
	PDS    *spaces.Client
	Groups *groups.Client
	Signer spaces.RequestSigner
	// Social optionally supplies public Bluesky profiles for people with no
	// Sippy profile record (non-fatal when nil or failing).
	Social *social.Client
	// Now optionally overrides the clock (tests / deterministic callers).
	Now func() time.Time
	// KnownMembers optionally supplies member DIDs discovered earlier for a
	// conversation space URI. It lets a non-owner sync spaces without access
	// to com.atproto.simplespace.listMembers.
	KnownMembers map[string][]string
}

// SyncResult is one completed sync: the snapshot to cache plus the video IDs
// seen remotely through the viewer's readState sidecars.
type SyncResult struct {
	Snapshot snapshot.Snapshot
	Seen     []string
}

// NewSyncEngine builds an engine over the given wire clients and request
// signer. groupsClient may be nil for direct PDS deployments.
func NewSyncEngine(pds *spaces.Client, groupsClient *groups.Client, signer spaces.RequestSigner) *SyncEngine {
	return &SyncEngine{PDS: pds, Groups: groupsClient, Signer: signer, Now: time.Now}
}

// core assembles the stateless protocol engine from the facade's current
// dependencies, so callers that override fields (Now, KnownMembers, Social,
// Groups) take effect per call.
func (e *SyncEngine) core() *synccore.Engine {
	if e == nil {
		return nil
	}
	return &synccore.Engine{
		PDS:               e.PDS,
		Groups:            e.Groups,
		Signer:            e.Signer,
		Social:            e.Social,
		Now:               e.Now,
		KnownMembers:      e.KnownMembers,
		RandomGroupHandle: RandomGroupHandle,
	}
}

// PersonalSpaceURI returns the canonical personal-space URI for did.
func PersonalSpaceURI(did string) string { return synccore.PersonalSpaceURI(did) }

// CanonicalConversationSpace parses uri and returns its canonical
// "at://<owner>/space/<type>/<key>" form, reporting false when uri is invalid.
func CanonicalConversationSpace(uri string) (string, bool) {
	return synccore.CanonicalConversationSpace(uri)
}

// ParseConversationSpace extracts the owner DID and space key from a
// conversation space URI, and reports whether the URI is one.
func ParseConversationSpace(uri string) (owner, key string, ok bool) {
	return synccore.ParseConversationSpace(uri)
}

// VideoID returns the stable cache ID for a video record in a space.
func VideoID(spaceURI, authorDID, rkey string) string {
	return synccore.VideoID(spaceURI, authorDID, rkey)
}

// ParseVideoID splits a cache video ID produced by VideoID back into its space
// URI, author DID and record key, reporting false when any part is malformed.
func ParseVideoID(id string) (space, authorDID, rkey string, ok bool) {
	return synccore.ParseVideoID(id)
}

// SameHostOrigin reports whether a and b are valid bare HTTPS origins that
// refer to the same host and port (treating explicit :443 as default).
func SameHostOrigin(a, b string) bool { return synccore.SameHostOrigin(a, b) }

// Sync reads the viewer's personal-space bookmarks and readState, then reads
// every non-archived conversation they bookmark and assembles a snapshot plus
// remotely seen video IDs. Malformed records are dropped without failing sync;
// missing/forbidden spaces are skipped gracefully.
func (e *SyncEngine) Sync(ctx context.Context, viewer spaces.Account) (*SyncResult, error) {
	res, err := e.core().Sync(ctx, viewer)
	if err != nil {
		return nil, err
	}
	return &SyncResult{Snapshot: res.Snapshot, Seen: res.Seen}, nil
}

// FetchVideoRecord reads and validates one app.sippy.temp.video record from
// an untrusted space repository.
func (e *SyncEngine) FetchVideoRecord(ctx context.Context, viewer spaces.Account, space, authorDID, rkey string) (VideoRecord, error) {
	return e.core().FetchVideoRecord(ctx, viewer, space, authorDID, rkey)
}

// DownloadVerifiedBlob downloads one space blob for authorDID and verifies its
// size and CID before returning it.
func (e *SyncEngine) DownloadVerifiedBlob(ctx context.Context, viewer spaces.Account, space, authorDID string, ref spaces.BlobRef) ([]byte, error) {
	return e.core().DownloadVerifiedBlob(ctx, viewer, space, authorDID, ref)
}

// DownloadVerifiedBlobWithCred downloads and verifies one blob using an
// existing space credential, so callers can reuse it across init and segments.
func (e *SyncEngine) DownloadVerifiedBlobWithCred(ctx context.Context, cred spaces.Credential, authorDID string, ref spaces.BlobRef) ([]byte, error) {
	return e.core().DownloadVerifiedBlobWithCred(ctx, cred, authorDID, ref)
}

// StartDirectSpace opens or creates the single 1:1 conversation for
// (actor.DID, peerDID) by scanning actor's authoritative personal-space
// bookmarks first (so deduplication holds even when local cache is empty or
// after peer withdrawal).
func (e *SyncEngine) StartDirectSpace(ctx context.Context, actor spaces.Account, peerDID string, days []int) (snapshot.Conversation, error) {
	return e.core().StartDirectSpace(ctx, actor, peerDID, days)
}

// CreateDirectSpace creates a 1:1 conversation space (empty title), grants
// peerDID read and write access, bookmarks it in the owner's personal space
// with explicit direct kind + peerDid, and cleans up the space on partial failure.
func (e *SyncEngine) CreateDirectSpace(ctx context.Context, owner spaces.Account, peerDID string, days []int) (snapshot.Conversation, error) {
	return e.core().CreateDirectSpace(ctx, owner, peerDID, days)
}

// AcceptInvitation verifies that actor actually holds space access, writes or
// unarchives actor's personal-space bookmark (preserving existing preferences
// such as Muted), and returns the conversation.
func (e *SyncEngine) AcceptInvitation(ctx context.Context, actor spaces.Account, space string) (snapshot.Conversation, error) {
	return e.core().AcceptInvitation(ctx, actor, space)
}

// AcceptInvitationWithHints behaves like AcceptInvitation and merges optional
// out-of-band member DID hints for non-atgrp group spaces where non-owners
// cannot call simplespace.listMembers.
func (e *SyncEngine) AcceptInvitationWithHints(ctx context.Context, actor spaces.Account, space string, memberHints []string) (snapshot.Conversation, error) {
	return e.core().AcceptInvitationWithHints(ctx, actor, space, memberHints)
}

// RenameConversation enforces CanRename(kind, role), validates the new title,
// preserves the resolved schedule, and writes actor's shared settings record.
func (e *SyncEngine) RenameConversation(ctx context.Context, actor spaces.Account, space, title string, memberHints []string) (SettingsRecord, error) {
	return e.core().RenameConversation(ctx, actor, space, title, memberHints)
}

// CreateConversationSpace creates one app.sippy.temp.conversation group space
// (on the configured atgrp group host when Groups is set, otherwise on the
// owner's PDS), writes its initial shared settings, bookmarks it with explicit
// KindGroup in the owner's personal space, and cleans up on partial failure.
func (e *SyncEngine) CreateConversationSpace(ctx context.Context, owner spaces.Account, title string, days []int) (string, error) {
	return e.core().CreateConversationSpace(ctx, owner, title, days)
}

// FindCreatedGroup reconciles a retry of CreateGroup against the actor's
// durable personal-space bookmarks: it returns the newest unarchived group the
// actor owns, whose space is not in excludeIDs and whose resolved settings
// match the requested title and weekday set. This makes CreateGroup retryable
// after a local cache write failure without creating a duplicate remote group.
func (e *SyncEngine) FindCreatedGroup(ctx context.Context, actor spaces.Account, title string, days []int, excludeIDs map[string]bool) (snapshot.Conversation, bool, error) {
	return e.core().FindCreatedGroup(ctx, actor, title, days, excludeIDs)
}

// UpdateConversationSettings writes actor's shared settings record into the
// conversation space (latest-wins resolution happens on read).
func (e *SyncEngine) UpdateConversationSettings(ctx context.Context, actor spaces.Account, space, title string, days []int) error {
	return e.core().UpdateConversationSettings(ctx, actor, space, title, days)
}

// InviteMember enforces CanInvite(kind, role) and grants memberDID read and
// write access to a group conversation space (via atgrp AdmitMember or
// simplespace PutMember).
func (e *SyncEngine) InviteMember(ctx context.Context, owner spaces.Account, space, memberDID string) error {
	return e.core().InviteMember(ctx, owner, space, memberDID)
}

// RemoveMember enforces CanRemoveOthers(kind, role), verifies memberDID is a
// current member, and revokes their access to a group conversation space.
func (e *SyncEngine) RemoveMember(ctx context.Context, owner spaces.Account, space, memberDID string) error {
	return e.core().RemoveMember(ctx, owner, space, memberDID)
}

// WithdrawInvitation enforces CanWithdrawInvite(role), verifies inviteeDID is
// currently granted access, and revokes their space access on either a group
// or a 1:1 conversation owned by owner.
func (e *SyncEngine) WithdrawInvitation(ctx context.Context, owner spaces.Account, space, inviteeDID string) error {
	return e.core().WithdrawInvitation(ctx, owner, space, inviteeDID)
}

// LeaveConversation enforces CanLeave(role), leaves an atgrp group when
// applicable, and idempotently removes readState FIRST then bookmark SECOND
// so retrying after any partial failure leaves no orphaned readState. A peer
// leaving a 1:1 archives the bookmark as a durable non-visible tombstone so
// the pair's single-conversation identity survives until the owner re-invites.
func (e *SyncEngine) LeaveConversation(ctx context.Context, actor spaces.Account, space, bookmarkRKey string) error {
	return e.core().LeaveConversation(ctx, actor, space, bookmarkRKey)
}

// PushReadState writes the viewer's lastSeenAt cursor for a bookmarked
// conversation into their personal space, never regressing an existing newer
// remote lastSeenAt cursor.
func (e *SyncEngine) PushReadState(ctx context.Context, actor spaces.Account, space, readStateRKey string, lastSeenAt time.Time) error {
	return e.core().PushReadState(ctx, actor, space, readStateRKey, lastSeenAt)
}

// ConversationSettings reads all members' settings records for space and
// resolves the effective one with ResolveSettings.
func (e *SyncEngine) ConversationSettings(ctx context.Context, viewer spaces.Account, space string, memberHints []string) (SettingsRecord, bool, error) {
	return e.core().ConversationSettings(ctx, viewer, space, memberHints)
}

// ActiveMemberKeys reads each member's in-space memberKey record first,
// falling back to their public app.sippy.temp.declaration record when absent
// (spec/group-keys.md §2), and returns the newest active supported public key
// per member for wrapping a video CEK.
func (e *SyncEngine) ActiveMemberKeys(ctx context.Context, viewer spaces.Account, space string, memberHints []string) ([]groupkeys.Recipient, error) {
	return e.core().ActiveMemberKeys(ctx, viewer, space, memberHints)
}

// PublishDeclaration validates and writes actor's public app.sippy.temp.declaration
// record (rkey: self) to their public repository.
func (e *SyncEngine) PublishDeclaration(ctx context.Context, actor spaces.Account, rec DeclarationRecord) error {
	return e.core().PublishDeclaration(ctx, actor, rec)
}

// PublishMemberKey validates and writes actor's in-space app.sippy.temp.memberKey
// record (rkey: self) inside conversation space.
func (e *SyncEngine) PublishMemberKey(ctx context.Context, actor spaces.Account, space string, rec MemberKeyRecord) error {
	return e.core().PublishMemberKey(ctx, actor, space, rec)
}

// PutKeyBackup validates and writes actor's encrypted app.sippy.temp.keyBackup
// record (rkey: self) into their personal space (creating it if needed).
func (e *SyncEngine) PutKeyBackup(ctx context.Context, actor spaces.Account, rec KeyBackupRecord) error {
	return e.core().PutKeyBackup(ctx, actor, rec)
}

// GetKeyBackup reads and validates actor's encrypted app.sippy.temp.keyBackup
// record from their personal space.
func (e *SyncEngine) GetKeyBackup(ctx context.Context, actor spaces.Account) (KeyBackupRecord, error) {
	return e.core().GetKeyBackup(ctx, actor)
}

// SealAndPublishVideo seals an encrypted video, optionally seals private
// metadata, wraps the CEK for recipientKeys into a PQ envelope, uploads every
// blob with verified receipts, and creates the video record.
func (e *SyncEngine) SealAndPublishVideo(ctx context.Context, actor spaces.Account, space string, initData []byte, segments [][]byte, durationsMs []int64, aspectW, aspectH int64, meta *media.Metadata, recipientKeys []groupkeys.Recipient) (rkey string, record VideoRecord, cek []byte, err error) {
	return e.core().SealAndPublishVideo(ctx, actor, space, initData, segments, durationsMs, aspectW, aspectH, meta, recipientKeys)
}

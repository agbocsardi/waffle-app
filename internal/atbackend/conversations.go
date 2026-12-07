package atbackend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"waffle-app/internal/atproto/groups"
	"waffle-app/internal/atproto/oauth"
	"waffle-app/internal/atproto/spaces"
	"waffle-app/internal/storage"
)

const (
	// defaultConversationTitle is used when a create request omits a title.
	defaultConversationTitle = "New Conversation"
	// maxConversationTitle bounds the title length stored on a conversation.
	maxConversationTitle = 100
	// groupHandleLength is the random part of a generated group handle.
	groupHandleLength = 10
	// groupHandlePrefix marks a group handle as created by this app.
	groupHandlePrefix = "wf"
	// groupCleanupTimeout bounds the compensating group-host calls made after a
	// local write failed.
	groupCleanupTimeout = 5 * time.Second
)

// groupHandleAlphabet is the lowercase base32 set group handles use.
const groupHandleAlphabet = "abcdefghijklmnopqrstuvwxyz234567"

// Group-host error names these handlers must distinguish. The wire client only
// guarantees the machine-readable name, so a 404 with an unrelated name (an
// unknown group or space) is never treated as "the member is already gone".
const (
	groupErrAlreadyMember  = "AlreadyMember"
	groupErrNotAMember     = "NotAMember"
	groupErrRecordNotFound = "RecordNotFound"
)

// groupJoinIdempotentNames are the join errors that mean a request (or the
// membership itself) already exists, so the join can safely continue.
var groupJoinIdempotentNames = map[string]struct{}{
	"AlreadyPending":    {},
	"AlreadyRequested":  {},
	"JoinRequestExists": {},
}

// newGroupHandle returns a group handle like "wfabc234567.groups.example".
// domain must include its leading dot.
func newGroupHandle(domain string) (string, error) {
	var buf [groupHandleLength]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	handle := make([]byte, 0, len(groupHandlePrefix)+len(buf)+len(domain))
	handle = append(handle, groupHandlePrefix...)
	for _, b := range buf {
		// len(groupHandleAlphabet) divides 256, so the modulo is unbiased.
		handle = append(handle, groupHandleAlphabet[int(b)%len(groupHandleAlphabet)])
	}
	return string(handle) + domain, nil
}

// peerResponse is the other person in a direct conversation. Status is
// "joined", "invited" (invite still pending) or "gone" (declined or left).
type peerResponse struct {
	DID    string `json:"did"`
	Handle string `json:"handle"`
	Status string `json:"status"`
}

// conversationResponse is the JSON shape of one conversation in a response.
// List additionally fills in NewCount and CreatedAt. Pending marks a reopened
// 1:1 whose invite is waiting for the peer to consent again.
type conversationResponse struct {
	ID         string        `json:"id"`
	Kind       string        `json:"kind"`
	SpaceURI   string        `json:"space_uri,omitempty"`
	Title      string        `json:"title"`
	Role       string        `json:"role"`
	OwnerDID   string        `json:"owner_did"`
	Peer       *peerResponse `json:"peer,omitempty"`
	Pending    bool          `json:"pending,omitempty"`
	NewCount   int           `json:"new_count"`
	CreatedAt  string        `json:"created_at,omitempty"`
	LastSeenAt string        `json:"last_seen_at,omitempty"`
}

func toConversationResponses(summaries []storage.ATPConversationSummary) []conversationResponse {
	out := make([]conversationResponse, 0, len(summaries))
	for _, summary := range summaries {
		item := conversationResponse{
			ID:        summary.ID,
			Kind:      summary.Kind,
			SpaceURI:  summary.SpaceURI,
			Title:     summary.Title,
			Role:      summary.Role,
			OwnerDID:  summary.OwnerDID,
			NewCount:  summary.NewCount,
			CreatedAt: summary.CreatedAt.UTC().Format(time.RFC3339),
		}
		if summary.Kind == storage.KindDirect {
			status := "gone"
			switch {
			case summary.PeerJoined:
				status = "joined"
			case summary.PeerInvited:
				status = "invited"
			}
			item.Peer = &peerResponse{DID: summary.PeerDID, Handle: summary.PeerHandle, Status: status}
		}
		if summary.LastSeenAt != nil {
			item.LastSeenAt = summary.LastSeenAt.UTC().Format(time.RFC3339)
		}
		out = append(out, item)
	}
	return out
}

// memberResponse is one member in a member listing. Role is "owner",
// "member" or, for a pending invite, "invited".
type memberResponse struct {
	DID    string `json:"did"`
	Handle string `json:"handle"`
	Role   string `json:"role"`
}

// inviteResponse is one pending invitation as the invitee sees it.
type inviteResponse struct {
	ConversationID string `json:"conversation_id"`
	Kind           string `json:"kind"`
	Title          string `json:"title"`
	InviterDID     string `json:"inviter_did"`
	InviterHandle  string `json:"inviter_handle"`
	CreatedAt      string `json:"created_at"`
}

func toInviteResponses(pending []storage.ATPPendingInvite) []inviteResponse {
	out := make([]inviteResponse, 0, len(pending))
	for _, p := range pending {
		out = append(out, inviteResponse{
			ConversationID: p.ConversationID,
			Kind:           p.Kind,
			Title:          p.Title,
			InviterDID:     p.InviterDID,
			InviterHandle:  p.InviterHandle,
			CreatedAt:      p.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	return out
}

// conversationSummaries loads the conversations the viewer belongs to, with
// their role, unread count and last activity. Me uses it for the viewer's
// home screen; the conversation handlers call the store directly.
func (s *Server) conversationSummaries(ctx context.Context, v Viewer) ([]storage.ATPConversationSummary, error) {
	return s.DB.ListATPConversationsForDID(v.DID)
}

// CreateConversation handles POST /api/conversations: it creates the backing
// space and the local conversation row owned by the caller.
func (s *Server) CreateConversation(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.createConversation(w, r, v)
}

// createRequest is the body of POST /api/conversations. Kind "direct" starts
// a 1:1 with Handle; anything else creates a group named Title.
type createRequest struct {
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Handle string `json:"handle"`
}

func (s *Server) createConversation(w http.ResponseWriter, r *http.Request, v Viewer) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var body createRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}

	switch body.Kind {
	case "", storage.KindGroup:
		s.createSpaceConversation(w, r, v, storage.ATPConversation{
			Kind: storage.KindGroup, Title: conversationTitle(body.Title), OwnerDID: v.DID,
		})
	case storage.KindDirect:
		s.createDirectConversation(w, r, v, body.Handle)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_kind"})
	}
}

// createDirectConversation starts a 1:1 with the account behind handle, or
// answers with the existing 1:1 with them (200) instead of making a second one.
func (s *Server) createDirectConversation(w http.ResponseWriter, r *http.Request, v Viewer, rawHandle string) {
	peerDID, peerHandle, ok := s.resolveInvitee(w, r, v, rawHandle)
	if !ok {
		return
	}

	// One lock per DID pair: two simultaneous starts must not provision two
	// upstream spaces or a second conversation row for the same 1:1.
	unlock := s.lockConversation("direct:" + storage.DirectPairKey(v.DID, peerDID))
	defer unlock()

	conv, err := s.DB.GetATPDirectConversation(v.DID, peerDID)
	switch {
	case err == nil:
		s.answerExistingDirect(w, v, conv)
		return
	case !errors.Is(err, sql.ErrNoRows):
		slog.Error("look up direct conversation", "error", err, "did", v.DID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	s.createSpaceConversation(w, r, v, storage.ATPConversation{
		Kind: storage.KindDirect, OwnerDID: v.DID, PeerDID: peerDID, PeerHandle: peerHandle,
	})
}

// answerExistingDirect answers a start against the pair's existing 1:1. A peer
// who has joined gets the conversation as it is. Otherwise the peer holds (or
// gets back) a pending invite, so someone who declined, left or was withdrawn
// can consent again instead of hitting an opaque conflict.
func (s *Server) answerExistingDirect(w http.ResponseWriter, v Viewer, conv *storage.ATPConversation) {
	if _, isMember, err := s.DB.ATPMemberRole(conv.ID, v.DID); err != nil {
		slog.Error("check atproto membership", "error", err, "conversation_id", conv.ID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	} else if !isMember {
		// The viewer left or declined; only the other person can invite them back.
		writeJSON(w, http.StatusConflict, map[string]string{"error": "direct_exists"})
		return
	}

	peerDID := conv.PeerDID
	if v.DID != conv.OwnerDID {
		peerDID = conv.OwnerDID
	}
	_, peerJoined, err := s.DB.ATPMemberRole(conv.ID, peerDID)
	if err != nil {
		slog.Error("check atproto membership", "error", err, "conversation_id", conv.ID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	pending := !peerJoined
	if pending && v.DID == conv.OwnerDID {
		// Under the lock AcceptInvite takes, so the peer can never end up both
		// joined and invited.
		unlock := s.lockConversation(conv.ID)
		err := s.DB.CreateATPInvite(conv.ID, peerDID, conv.PeerHandle, v.DID)
		unlock()
		switch {
		case err == nil:
		case errors.Is(err, storage.ErrATPInviteeIsMember):
			pending = false
		default:
			slog.Error("create atproto invite", "error", err, "conversation_id", conv.ID)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
			return
		}
	}

	summaries, err := s.DB.ListATPConversationsForDID(v.DID)
	if err != nil {
		slog.Error("list atproto conversations", "error", err, "did", v.DID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	for _, c := range toConversationResponses(summaries) {
		if c.ID == conv.ID {
			c.Pending = pending
			writeJSON(w, http.StatusOK, c)
			return
		}
	}
	slog.Error("load direct conversation", "conversation_id", conv.ID, "did", v.DID)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
}

// resolveInvitee turns a typed handle into a DID, rejecting the viewer's own
// account. Failures are written to w.
func (s *Server) resolveInvitee(w http.ResponseWriter, r *http.Request, v Viewer, raw string) (string, string, bool) {
	if strings.TrimSpace(raw) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "handle_required"})
		return "", "", false
	}
	if s.Handles == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "handle_resolution_unavailable"})
		return "", "", false
	}
	if s.InviteLimiter != nil && !s.InviteLimiter.Allow(v.DID) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
		return "", "", false
	}
	did, handle, err := s.Handles.ResolveHandle(r.Context(), raw)
	if err != nil {
		if errors.Is(err, oauth.ErrInvalidInput) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_handle"})
			return "", "", false
		}
		slog.Info("resolve invitee handle", "error", err, "did", v.DID)
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "handle_not_found"})
		return "", "", false
	}
	if did == v.DID {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot_invite_self"})
		return "", "", false
	}
	return did, handle, true
}

// createSpaceConversation creates the backing space (personal or group-owned)
// and stores conv. A direct conversation also records the peer's invite.
func (s *Server) createSpaceConversation(w http.ResponseWriter, r *http.Request, v Viewer, conv storage.ATPConversation) {
	if s.Groups != nil {
		s.createGroupConversation(w, r, v, conv)
		return
	}

	ctx := r.Context()
	var spaceURI string
	err := s.withAccount(ctx, v.DID, func(acct spaces.Account) error {
		uri, err := s.Spaces.CreateSpace(ctx, acct, SpaceType)
		if err != nil {
			return err
		}
		spaceURI = uri
		return nil
	})
	if err != nil {
		writeUpstreamErr(w, err)
		return
	}

	conv.ID = newTID()
	conv.SpaceURI = spaceURI
	if err := s.insertConversation(conv, v); err != nil {
		s.deleteSpaceBestEffort(ctx, v.DID, spaceURI)
		s.writeInsertErr(w, v, conv, err)
		return
	}
	writeJSON(w, http.StatusCreated, createdResponse(conv))
}

// writeInsertErr reports a failed conversation insert. A UNIQUE violation on a
// direct conversation means another request created the pair's 1:1 first, so it
// answers with that row; if the row is missing the insert failure is real.
func (s *Server) writeInsertErr(w http.ResponseWriter, v Viewer, conv storage.ATPConversation, err error) {
	if conv.Kind == storage.KindDirect && storage.IsUniqueViolation(err) {
		existing, lookupErr := s.DB.GetATPDirectConversation(v.DID, conv.PeerDID)
		switch {
		case lookupErr == nil:
			s.answerExistingDirect(w, v, existing)
			return
		case !errors.Is(lookupErr, sql.ErrNoRows):
			slog.Error("look up direct conversation", "error", lookupErr, "did", v.DID)
		}
	}
	slog.Error("create atproto conversation", "error", err, "did", v.DID, "group_did", conv.GroupDID)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
}

// createdResponse is the response for a conversation the viewer just created.
func createdResponse(conv storage.ATPConversation) conversationResponse {
	out := conversationResponse{
		ID:       conv.ID,
		Kind:     conv.Kind,
		SpaceURI: conv.SpaceURI,
		Title:    conv.Title,
		Role:     "owner",
		OwnerDID: conv.OwnerDID,
	}
	if conv.Kind == storage.KindDirect {
		out.Peer = &peerResponse{DID: conv.PeerDID, Handle: conv.PeerHandle, Status: "invited"}
	}
	return out
}

// createGroupConversation creates a group-owned space: the caller becomes the
// group's creator and the conversation is owned by that group.
func (s *Server) createGroupConversation(w http.ResponseWriter, r *http.Request, v Viewer, conv storage.ATPConversation) {
	ctx := r.Context()
	displayName := conv.Title
	if conv.Kind == storage.KindDirect {
		displayName = v.Handle + " & " + conv.PeerHandle
	}

	desc, err := s.Groups.DescribeHost(ctx)
	if err != nil {
		slog.Error("describe group host", "error", err, "did", v.DID)
		writeUpstreamErr(w, err)
		return
	}
	if len(desc.Domains) == 0 {
		slog.Error("group host offers no handle domains", "did", v.DID)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream_error"})
		return
	}
	handle, err := newGroupHandle(desc.Domains[0])
	if err != nil {
		slog.Error("generate group handle", "error", err, "did", v.DID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	var group groups.Group
	// The group is created in its own withAccount call: replaying it after a
	// later 401 would mint a duplicate orphaned group.
	err = s.withAccount(ctx, v.DID, func(acct spaces.Account) error {
		created, err := s.Groups.CreateGroup(ctx, acct, handle, displayName)
		if err != nil {
			return err
		}
		group = created
		return nil
	})
	if err != nil {
		writeUpstreamErr(w, err)
		return
	}

	var spaceURI string
	err = s.withAccount(ctx, v.DID, func(acct spaces.Account) error {
		uri, err := s.Groups.CreateSpace(ctx, acct, group.DID, SpaceType)
		if err != nil {
			return err
		}
		spaceURI = uri
		return nil
	})
	if err != nil {
		slog.Warn("create group space", "error", err, "group_did", group.DID, "did", v.DID)
		writeUpstreamErr(w, err)
		return
	}

	conv.ID = newTID()
	conv.SpaceURI = spaceURI
	conv.GroupDID = group.DID
	if err := s.insertConversation(conv, v); err != nil {
		s.deleteGroupSpaceBestEffort(ctx, v.DID, group.DID, spaceURI)
		s.writeInsertErr(w, v, conv, err)
		return
	}
	writeJSON(w, http.StatusCreated, createdResponse(conv))
}

// insertConversation stores a newly created conversation with its owner (and,
// for a 1:1, the peer's invite).
func (s *Server) insertConversation(conv storage.ATPConversation, v Viewer) error {
	if conv.Kind == storage.KindDirect {
		return s.DB.CreateATPDirectConversation(conv.ID, conv.SpaceURI, conv.GroupDID, v.DID, v.Handle, conv.PeerDID, conv.PeerHandle)
	}
	return s.DB.CreateATPConversationInGroup(conv.ID, conv.SpaceURI, conv.GroupDID, v.DID, v.Handle, conv.Title)
}

// deleteSpaceBestEffort removes a space whose conversation row could not be
// stored, so a failed create does not leave an orphaned space on the PDS.
func (s *Server) deleteSpaceBestEffort(ctx context.Context, did, spaceURI string) {
	err := s.withAccount(ctx, did, func(acct spaces.Account) error {
		return s.Spaces.DeleteSpace(ctx, acct, spaceURI)
	})
	if err != nil {
		slog.Warn("delete orphaned space", "error", err, "did", did, "space", spaceURI)
	}
}

// deleteGroupSpaceBestEffort removes a group-owned space whose conversation row
// could not be stored. It runs detached from the request cancellation, so a
// dropped client connection still cleans up.
func (s *Server) deleteGroupSpaceBestEffort(ctx context.Context, did, groupDID, spaceURI string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), groupCleanupTimeout)
	defer cancel()
	err := s.withAccount(ctx, did, func(acct spaces.Account) error {
		return s.Groups.DeleteSpace(ctx, acct, groupDID, spaceURI)
	})
	if err != nil {
		slog.Warn("delete orphaned group space", "error", err, "did", did, "group_did", groupDID, "space", spaceURI)
	}
}

// ListConversations handles GET /api/conversations.
func (s *Server) ListConversations(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.listConversations(w, r, v)
}

func (s *Server) listConversations(w http.ResponseWriter, r *http.Request, v Viewer) {
	summaries, err := s.DB.ListATPConversationsForDID(v.DID)
	if err != nil {
		slog.Error("list atproto conversations", "error", err, "did", v.DID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	writeJSON(w, http.StatusOK, toConversationResponses(summaries))
}

// ListInvites handles GET /api/invites: the viewer's pending invitations.
func (s *Server) ListInvites(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.listInvites(w, r, v)
}

func (s *Server) listInvites(w http.ResponseWriter, r *http.Request, v Viewer) {
	pending, err := s.DB.ListATPInvitesForDID(v.DID)
	if err != nil {
		slog.Error("list atproto invites", "error", err, "did", v.DID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	writeJSON(w, http.StatusOK, toInviteResponses(pending))
}

// InviteMember handles POST /api/conversations/{id}/invites: the group owner
// invites the account behind a handle. The invitee joins by accepting.
func (s *Server) InviteMember(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.inviteMember(w, r, v)
}

func (s *Server) inviteMember(w http.ResponseWriter, r *http.Request, v Viewer) {
	id := r.PathValue("id")
	conv, role, ok := s.requireConversation(w, id, v)
	if !ok {
		return
	}
	if conv.Kind != storage.KindGroup {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "direct_conversation"})
		return
	}
	if role != "owner" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	body := struct {
		Handle string `json:"handle"`
	}{}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	did, handle, ok := s.resolveInvitee(w, r, v, body.Handle)
	if !ok {
		return
	}

	// Serialise with accept, so a DID can never be joined and invited at once.
	unlock := s.lockConversation(id)
	defer unlock()

	_, isMember, err := s.DB.ATPMemberRole(id, did)
	if err != nil {
		slog.Error("check atproto membership", "error", err, "conversation_id", id)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if isMember {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "already_member"})
		return
	}
	if err := s.DB.CreateATPInvite(id, did, handle, v.DID); err != nil {
		if errors.Is(err, storage.ErrATPInviteeIsMember) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "already_member"})
			return
		}
		slog.Error("create atproto invite", "error", err, "conversation_id", id)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	writeJSON(w, http.StatusCreated, memberResponse{DID: did, Handle: handle, Role: "invited"})
}

// AcceptInvite handles POST /api/invites/{id}/accept: the invitee joins the
// conversation. The space grant uses the owner's stored credentials.
func (s *Server) AcceptInvite(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.acceptInvite(w, r, v)
}

func (s *Server) acceptInvite(w http.ResponseWriter, r *http.Request, v Viewer) {
	convID := r.PathValue("id")

	// Serialise with leave, remove and withdraw so a withdrawn invite cannot
	// be accepted.
	unlock := s.lockConversation(convID)
	defer unlock()

	if _, err := s.DB.GetATPInvite(convID, v.DID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		slog.Error("load atproto invite", "error", err, "conversation_id", convID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	conv, err := s.DB.GetATPConversation(convID)
	if err != nil {
		slog.Error("load atproto conversation", "error", err, "conversation_id", convID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	if conv.GroupDID != "" {
		s.joinGroupConversation(w, r, v, conv)
		return
	}

	// No SQLite transaction is held here: the network call can take seconds.
	err = s.withAccount(r.Context(), conv.OwnerDID, func(owner spaces.Account) error {
		return s.Spaces.PutMember(r.Context(), owner, conv.SpaceURI, v.DID, true, true)
	})
	if err != nil {
		if errors.Is(err, ErrReauthRequired) {
			// The joiner cannot fix the owner's session, so do not sign them out.
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"error":   "owner_reauth_required",
				"message": "conversation owner must sign in again",
			})
			return
		}
		writeUpstreamErr(w, err)
		return
	}

	if err := s.DB.AcceptATPInvite(conv.ID, v.DID, v.Handle); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// The invite was withdrawn while the grant was in flight.
			s.revokeMemberBestEffort(r.Context(), conv, v.DID)
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		slog.Error("accept atproto invite", "error", err, "conversation_id", conv.ID, "did", v.DID)
		s.revokeMemberBestEffort(r.Context(), conv, v.DID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	s.writeJoined(w, v, conv.ID)
}

// writeJoined answers a successful accept with the conversation as the new
// member now sees it.
func (s *Server) writeJoined(w http.ResponseWriter, v Viewer, convID string) {
	summaries, err := s.DB.ListATPConversationsForDID(v.DID)
	if err == nil {
		for _, c := range toConversationResponses(summaries) {
			if c.ID == convID {
				writeJSON(w, http.StatusOK, c)
				return
			}
		}
	}
	slog.Error("load joined conversation", "error", err, "conversation_id", convID)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
}

// DeclineInvite handles POST /api/invites/{id}/decline.
func (s *Server) DeclineInvite(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.declineInvite(w, r, v)
}

func (s *Server) declineInvite(w http.ResponseWriter, r *http.Request, v Viewer) {
	convID := r.PathValue("id")
	unlock := s.lockConversation(convID)
	defer unlock()

	removed, err := s.DB.DeleteATPInvite(convID, v.DID)
	if err != nil {
		slog.Error("decline atproto invite", "error", err, "conversation_id", convID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if !removed {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// WithdrawInvite handles DELETE /api/conversations/{id}/invites/{did}: the
// owner cancels a pending invitation.
func (s *Server) WithdrawInvite(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.withdrawInvite(w, r, v)
}

func (s *Server) withdrawInvite(w http.ResponseWriter, r *http.Request, v Viewer) {
	id := r.PathValue("id")
	unlock := s.lockConversation(id)
	defer unlock()

	role, ok := s.requireMemberRole(w, id, v)
	if !ok {
		return
	}
	if role != "owner" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	removed, err := s.DB.DeleteATPInvite(id, r.PathValue("did"))
	if err != nil {
		slog.Error("withdraw atproto invite", "error", err, "conversation_id", id)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if !removed {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// revokeMemberBestEffort drops a remote membership after the matching local
// write failed, so the space does not keep a grant the app cannot see. It runs
// even when the client is gone.
func (s *Server) revokeMemberBestEffort(ctx context.Context, conv *storage.ATPConversation, did string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), groupCleanupTimeout)
	defer cancel()
	err := s.withAccount(ctx, conv.OwnerDID, func(owner spaces.Account) error {
		return s.Spaces.RemoveMember(ctx, owner, conv.SpaceURI, did)
	})
	if err != nil {
		slog.Warn("revoke orphaned atproto membership", "error", err, "conversation_id", conv.ID, "did", did)
	}
}

// joinGroupConversation admits the viewer to a group-owned conversation: the
// viewer requests membership in the group and the owner admits them.
func (s *Server) joinGroupConversation(w http.ResponseWriter, r *http.Request, v Viewer, conv *storage.ATPConversation) {
	ctx := r.Context()
	if s.Groups == nil {
		// Without a group host the membership cannot be granted at all; never
		// fall back to the personal-space grant, which the host would refuse.
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "group_host_unavailable"})
		return
	}

	// alreadyUpstreamMember means the group already lists the viewer, so there is
	// nothing to admit and no grant of ours to roll back.
	alreadyUpstreamMember := false
	err := s.withAccount(ctx, v.DID, func(acct spaces.Account) error {
		return s.Groups.RequestJoin(ctx, acct, conv.GroupDID)
	})
	if err != nil {
		var xerr *spaces.XRPCError
		switch {
		case errors.As(err, &xerr) && xerr.Name == groupErrAlreadyMember:
			alreadyUpstreamMember = true
		case isGroupJoinIdempotent(err):
			// The request already exists; admitting it now is safe.
		default:
			writeUpstreamErr(w, err)
			return
		}
	}

	if !alreadyUpstreamMember {
		err = s.withAccount(ctx, conv.OwnerDID, func(owner spaces.Account) error {
			return s.Groups.AdmitMember(ctx, owner, conv.GroupDID, v.DID)
		})
		if err != nil {
			if errors.Is(err, ErrReauthRequired) {
				// The joiner cannot fix the owner's session, so do not sign them out.
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{
					"error":   "owner_reauth_required",
					"message": "conversation owner must sign in again",
				})
				return
			}
			writeUpstreamErr(w, err)
			return
		}
	}

	if err := s.DB.AcceptATPInvite(conv.ID, v.DID, v.Handle); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// The invite was withdrawn while the join was in flight.
			if !alreadyUpstreamMember {
				s.ejectGroupMemberBestEffort(ctx, conv, v.DID)
			}
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		slog.Error("accept atproto invite", "error", err, "conversation_id", conv.ID, "did", v.DID)
		if !alreadyUpstreamMember {
			s.ejectGroupMemberBestEffort(ctx, conv, v.DID)
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	s.writeJoined(w, v, conv.ID)
}

// ejectGroupMemberBestEffort removes a group membership this app just granted,
// after the matching local write failed. It runs even when the client is gone.
func (s *Server) ejectGroupMemberBestEffort(ctx context.Context, conv *storage.ATPConversation, did string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), groupCleanupTimeout)
	defer cancel()
	err := s.withAccount(ctx, conv.OwnerDID, func(owner spaces.Account) error {
		return s.Groups.EjectMember(ctx, owner, conv.GroupDID, did)
	})
	if err != nil {
		slog.Warn("eject orphaned group membership", "error", err,
			"conversation_id", conv.ID, "group_did", conv.GroupDID, "did", did)
	}
}

// isGroupJoinIdempotent reports whether err means a join request already exists.
func isGroupJoinIdempotent(err error) bool {
	var xerr *spaces.XRPCError
	if !errors.As(err, &xerr) {
		return false
	}
	_, ok := groupJoinIdempotentNames[xerr.Name]
	return ok
}

// isXRPCName reports whether err is the typed XRPC error named name.
func isXRPCName(err error, name string) bool {
	var xerr *spaces.XRPCError
	return errors.As(err, &xerr) && xerr.Name == name
}

// ConversationMembers handles GET /api/conversations/{id}/members.
func (s *Server) ConversationMembers(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.conversationMembers(w, r, v)
}

func (s *Server) conversationMembers(w http.ResponseWriter, r *http.Request, v Viewer) {
	id := r.PathValue("id")
	if _, ok := s.requireMemberRole(w, id, v); !ok {
		return
	}

	members, err := s.DB.ListATPMembers(id)
	if err != nil {
		slog.Error("list atproto members", "error", err, "conversation_id", id)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	invites, err := s.DB.ListATPInvitesForConversation(id)
	if err != nil {
		slog.Error("list atproto conversation invites", "error", err, "conversation_id", id)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	out := make([]memberResponse, 0, len(members)+len(invites))
	for _, m := range members {
		out = append(out, memberResponse{DID: m.DID, Handle: m.Handle, Role: m.Role})
	}
	for _, inv := range invites {
		out = append(out, memberResponse{DID: inv.InviteeDID, Handle: inv.InviteeHandle, Role: "invited"})
	}
	writeJSON(w, http.StatusOK, struct {
		Members []memberResponse `json:"members"`
	}{Members: out})
}

// MarkSeen handles POST /api/conversations/{id}/seen.
func (s *Server) MarkSeen(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.markSeen(w, r, v)
}

func (s *Server) markSeen(w http.ResponseWriter, r *http.Request, v Viewer) {
	id := r.PathValue("id")
	if _, ok := s.requireMemberRole(w, id, v); !ok {
		return
	}
	if err := s.DB.MarkATPSeen(id, v.DID, s.now()); err != nil {
		slog.Error("mark atproto seen", "error", err, "conversation_id", id, "did", v.DID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// RenameConversation handles POST /api/conversations/{id}/rename.
func (s *Server) RenameConversation(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.renameConversation(w, r, v)
}

func (s *Server) renameConversation(w http.ResponseWriter, r *http.Request, v Viewer) {
	id := r.PathValue("id")
	conv, role, ok := s.requireConversation(w, id, v)
	if !ok {
		return
	}
	if conv.Kind != storage.KindGroup {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "direct_conversation"})
		return
	}
	if role != "owner" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	body := struct {
		Title string `json:"title"`
	}{}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	title := strings.TrimSpace(body.Title)
	if title == "" || len([]rune(title)) > maxConversationTitle {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_title"})
		return
	}

	if err := s.DB.RenameATPConversation(id, title); err != nil {
		slog.Error("rename atproto conversation", "error", err, "conversation_id", id)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"title": title})
}

// RemoveMember handles DELETE /api/conversations/{id}/members/{did}. The path
// value is the target's DID; a member may remove only themselves, the owner can
// never leave, and a 1:1 has no admin to remove the peer.
func (s *Server) RemoveMember(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.removeMember(w, r, v)
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request, v Viewer) {
	id := r.PathValue("id")
	targetDID := r.PathValue("did")
	if targetDID == "" {
		targetDID = r.PathValue("username")
	}
	if targetDID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "member_required"})
		return
	}

	unlock := s.lockConversation(id)
	defer unlock()

	conv, err := s.DB.GetATPConversation(id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		slog.Error("load atproto conversation", "error", err, "conversation_id", id)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	role, isMember, err := s.DB.ATPMemberRole(id, v.DID)
	if err != nil {
		slog.Error("check atproto membership", "error", err, "conversation_id", id)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if !isMember {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}

	targetRole, targetIsMember, err := s.DB.ATPMemberRole(id, targetDID)
	if err != nil {
		slog.Error("check target atproto membership", "error", err, "conversation_id", id)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if targetIsMember && targetRole == "owner" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "owner_cannot_leave"})
		return
	}
	if role != "owner" && targetDID != v.DID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	if !targetIsMember {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if conv.Kind == storage.KindDirect && targetDID != v.DID {
		// A 1:1 has no admin: the owner cannot remove the other person, only
		// leave themselves.
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cannot_remove_direct_peer"})
		return
	}

	if conv.GroupDID != "" {
		s.removeGroupMember(w, r, v, conv, targetDID, role)
		return
	}

	// Revoke remotely first: a local-only delete would leave a space grant
	// behind, so a remote failure keeps the member visible.
	err = s.withAccount(r.Context(), conv.OwnerDID, func(owner spaces.Account) error {
		return s.Spaces.RemoveMember(r.Context(), owner, conv.SpaceURI, targetDID)
	})
	if err != nil {
		var xerr *spaces.XRPCError
		alreadyGone := errors.Is(err, spaces.ErrNotFound) && (!errors.As(err, &xerr) || (xerr.Name != "SpaceNotFound" && xerr.Name != "SpaceDeleted"))
		if !alreadyGone {
			if errors.Is(err, ErrReauthRequired) {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{
					"error":   "owner_reauth_required",
					"message": "conversation owner must sign in again",
				})
				return
			}
			writeUpstreamErr(w, err)
			return
		}
	}

	if err := s.DB.RemoveATPMember(id, targetDID); err != nil {
		slog.Error("remove atproto member", "error", err, "conversation_id", id, "did", targetDID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// removeGroupMember drops a member from a group-owned conversation. A member
// leaving uses their own credentials; an owner removing someone else uses the
// owner's. Both run before the local delete so a remote failure stays visible.
func (s *Server) removeGroupMember(w http.ResponseWriter, r *http.Request, v Viewer, conv *storage.ATPConversation, targetDID, role string) {
	ctx := r.Context()
	if s.Groups == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "group_host_unavailable"})
		return
	}

	selfLeave := targetDID == v.DID && role != "owner"
	if selfLeave {
		err := s.withAccount(ctx, v.DID, func(acct spaces.Account) error {
			return s.Groups.LeaveGroup(ctx, acct, conv.GroupDID)
		})
		if err != nil && !isXRPCName(err, groupErrNotAMember) {
			writeUpstreamErr(w, err)
			return
		}
	} else {
		err := s.withAccount(ctx, conv.OwnerDID, func(owner spaces.Account) error {
			return s.Groups.EjectMember(ctx, owner, conv.GroupDID, targetDID)
		})
		// Only a missing member record means the eject already happened. An
		// unknown group or space is a real failure the caller must see.
		if err != nil && !isXRPCName(err, groupErrRecordNotFound) {
			if errors.Is(err, ErrReauthRequired) {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{
					"error":   "owner_reauth_required",
					"message": "conversation owner must sign in again",
				})
				return
			}
			writeUpstreamErr(w, err)
			return
		}
	}

	if err := s.DB.RemoveATPMember(conv.ID, targetDID); err != nil {
		slog.Error("remove atproto member", "error", err, "conversation_id", conv.ID, "did", targetDID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// requireMemberRole writes 403 unless the viewer belongs to the conversation,
// returning the viewer's role when they do.
func (s *Server) requireMemberRole(w http.ResponseWriter, conversationID string, v Viewer) (string, bool) {
	if conversationID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "conversation_required"})
		return "", false
	}
	role, isMember, err := s.DB.ATPMemberRole(conversationID, v.DID)
	if err != nil {
		slog.Error("check atproto membership", "error", err, "conversation_id", conversationID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return "", false
	}
	if !isMember {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return "", false
	}
	return role, true
}

// requireConversation loads a conversation the viewer belongs to, writing 403
// for a non-member, and returns the viewer's role.
func (s *Server) requireConversation(w http.ResponseWriter, id string, v Viewer) (*storage.ATPConversation, string, bool) {
	role, ok := s.requireMemberRole(w, id, v)
	if !ok {
		return nil, "", false
	}
	conv, err := s.DB.GetATPConversation(id)
	if err != nil {
		slog.Error("load atproto conversation", "error", err, "conversation_id", id)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return nil, "", false
	}
	return conv, role, true
}

// conversationTitle trims a requested title, applies the default and caps the
// length so one long paste cannot bloat the list.
func conversationTitle(title string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return defaultConversationTitle
	}
	runes := []rune(title)
	if len(runes) > maxConversationTitle {
		return string(runes[:maxConversationTitle])
	}
	return title
}

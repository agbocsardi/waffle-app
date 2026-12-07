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
	"waffle-app/internal/atproto/spaces"
	"waffle-app/internal/invitecodes"
	"waffle-app/internal/storage"
)

const (
	// defaultConversationTitle is used when a create request omits a title.
	defaultConversationTitle = "New Conversation"
	// maxConversationTitle bounds the title length stored on a conversation.
	maxConversationTitle = 100
	// inviteCodeAttempts bounds invite-code generation when a code collides.
	inviteCodeAttempts = 5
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

// conversationResponse is the JSON shape of one conversation in a response.
// List additionally fills in NewCount and CreatedAt.
type conversationResponse struct {
	ID         string `json:"id"`
	SpaceURI   string `json:"space_uri,omitempty"`
	Title      string `json:"title"`
	InviteCode string `json:"invite_code"`
	Role       string `json:"role"`
	OwnerDID   string `json:"owner_did"`
	NewCount   int    `json:"new_count"`
	CreatedAt  string `json:"created_at,omitempty"`
	LastSeenAt string `json:"last_seen_at,omitempty"`
}

func toConversationResponses(summaries []storage.ATPConversationSummary) []conversationResponse {
	out := make([]conversationResponse, 0, len(summaries))
	for _, summary := range summaries {
		item := conversationResponse{
			ID:         summary.ID,
			SpaceURI:   summary.SpaceURI,
			Title:      summary.Title,
			InviteCode: summary.InviteCode,
			Role:       summary.Role,
			OwnerDID:   summary.OwnerDID,
			NewCount:   summary.NewCount,
			CreatedAt:  summary.CreatedAt.UTC().Format(time.RFC3339),
		}
		if summary.LastSeenAt != nil {
			item.LastSeenAt = summary.LastSeenAt.UTC().Format(time.RFC3339)
		}
		out = append(out, item)
	}
	return out
}

// memberResponse is one member in a member listing.
type memberResponse struct {
	DID    string `json:"did"`
	Handle string `json:"handle"`
	Role   string `json:"role"`
}

// conversationSummaries loads the conversations the viewer belongs to, with
// their role, unread count and last activity. ListConversations and Me use it.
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

func (s *Server) createConversation(w http.ResponseWriter, r *http.Request, v Viewer) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	body := struct {
		Title string `json:"title"`
	}{}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	title := conversationTitle(body.Title)

	if s.Groups != nil {
		s.createGroupConversation(w, r, v, title)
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

	id := newTID()
	code, err := s.insertConversation(id, spaceURI, title, v)
	if err != nil {
		slog.Error("create atproto conversation", "error", err, "did", v.DID)
		s.deleteSpaceBestEffort(ctx, v.DID, spaceURI)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	writeJSON(w, http.StatusCreated, conversationResponse{
		ID:         id,
		SpaceURI:   spaceURI,
		Title:      title,
		InviteCode: code,
		Role:       "owner",
		OwnerDID:   v.DID,
	})
}

// createGroupConversation creates a group-owned space: the caller becomes the
// group's creator and the conversation is owned by that group.
func (s *Server) createGroupConversation(w http.ResponseWriter, r *http.Request, v Viewer, title string) {
	ctx := r.Context()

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
		created, err := s.Groups.CreateGroup(ctx, acct, handle, title)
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

	id := newTID()
	code, err := s.insertGroupConversation(id, spaceURI, group.DID, title, v)
	if err != nil {
		slog.Error("create atproto conversation", "error", err, "did", v.DID, "group_did", group.DID)
		s.deleteGroupSpaceBestEffort(ctx, v.DID, group.DID, spaceURI)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	writeJSON(w, http.StatusCreated, conversationResponse{
		ID:         id,
		SpaceURI:   spaceURI,
		Title:      title,
		InviteCode: code,
		Role:       "owner",
		OwnerDID:   v.DID,
	})
}

// insertConversation writes the conversation with a fresh invite code,
// retrying when a generated code collides with an existing conversation.
func (s *Server) insertConversation(id, spaceURI, title string, v Viewer) (string, error) {
	return s.insertConversationRow(func(code string) error {
		return s.DB.CreateATPConversation(id, spaceURI, v.DID, v.Handle, title, code)
	})
}

// insertGroupConversation stores a conversation whose space belongs to a group.
func (s *Server) insertGroupConversation(id, spaceURI, groupDID, title string, v Viewer) (string, error) {
	return s.insertConversationRow(func(code string) error {
		return s.DB.CreateATPConversationInGroup(id, spaceURI, groupDID, v.DID, v.Handle, title, code)
	})
}

// insertConversationRow runs insert with fresh invite codes, retrying only when
// a generated code collides with an existing conversation.
func (s *Server) insertConversationRow(insert func(code string) error) (string, error) {
	var lastErr error
	for i := 0; i < inviteCodeAttempts; i++ {
		code, err := invitecodes.Generate()
		if err != nil {
			return "", err
		}
		err = insert(code)
		if err == nil {
			return code, nil
		}
		lastErr = err
		if !isUniqueViolation(err) {
			break
		}
	}
	return "", lastErr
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
	summaries, err := s.conversationSummaries(r.Context(), v)
	if err != nil {
		slog.Error("list atproto conversations", "error", err, "did", v.DID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	writeJSON(w, http.StatusOK, toConversationResponses(summaries))
}

// JoinConversation handles POST /api/conversations/join. The space membership is
// granted with the owner's credentials, so the owner must be signed in.
func (s *Server) JoinConversation(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.joinConversation(w, r, v)
}

func (s *Server) joinConversation(w http.ResponseWriter, r *http.Request, v Viewer) {
	if s.InviteLimiter != nil && !s.InviteLimiter.Allow(v.DID) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	body := struct {
		InviteCode string `json:"invite_code"`
	}{}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	code := strings.TrimSpace(body.InviteCode)
	if code == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invite_code_required"})
		return
	}

	conv, err := s.DB.GetATPConversationByInvite(code)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		slog.Error("look up atproto invite", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	// Serialise with rotate/remove so an invite rotated away from this code
	// cannot be redeemed.
	convID := conv.ID
	unlock := s.lockConversation(convID)
	defer unlock()

	conv, err = s.DB.GetATPConversation(convID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		slog.Error("reload atproto conversation", "error", err, "conversation_id", convID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if conv.InviteCode != code {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}

	role, isMember, err := s.DB.ATPMemberRole(conv.ID, v.DID)
	if err != nil {
		slog.Error("check atproto membership", "error", err, "conversation_id", conv.ID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if isMember {
		writeJSON(w, http.StatusOK, conversationResponse{
			ID:         conv.ID,
			Title:      conv.Title,
			InviteCode: conv.InviteCode,
			Role:       role,
			OwnerDID:   conv.OwnerDID,
		})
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

	if err := s.DB.AddATPMember(conv.ID, v.DID, v.Handle, "member"); err != nil {
		slog.Error("add atproto member", "error", err, "conversation_id", conv.ID, "did", v.DID)
		s.revokeMemberBestEffort(r.Context(), conv, v.DID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	writeJSON(w, http.StatusOK, conversationResponse{
		ID:         conv.ID,
		Title:      conv.Title,
		InviteCode: conv.InviteCode,
		Role:       "member",
		OwnerDID:   conv.OwnerDID,
	})
}

// revokeMemberBestEffort drops a remote membership after the matching local
// write failed, so the space does not keep a grant the app cannot see.
func (s *Server) revokeMemberBestEffort(ctx context.Context, conv *storage.ATPConversation, did string) {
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

	if err := s.DB.AddATPMember(conv.ID, v.DID, v.Handle, "member"); err != nil {
		slog.Error("add atproto member", "error", err, "conversation_id", conv.ID, "did", v.DID)
		if !alreadyUpstreamMember {
			s.ejectGroupMemberBestEffort(ctx, conv, v.DID)
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	writeJSON(w, http.StatusOK, conversationResponse{
		ID:         conv.ID,
		Title:      conv.Title,
		InviteCode: conv.InviteCode,
		Role:       "member",
		OwnerDID:   conv.OwnerDID,
	})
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

// isGroupXRPCName reports whether err is the typed group-host error named name.
func isGroupXRPCName(err error, name string) bool {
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

	out := make([]memberResponse, 0, len(members))
	for _, m := range members {
		out = append(out, memberResponse{DID: m.DID, Handle: m.Handle, Role: m.Role})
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

// RotateInvite handles POST /api/conversations/{id}/rotate-invite.
func (s *Server) RotateInvite(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.rotateInvite(w, r, v)
}

func (s *Server) rotateInvite(w http.ResponseWriter, r *http.Request, v Viewer) {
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

	var code string
	var lastErr error
	for i := 0; i < inviteCodeAttempts; i++ {
		candidate, err := invitecodes.Generate()
		if err != nil {
			lastErr = err
			break
		}
		err = s.DB.RotateATPInviteCode(id, candidate)
		if err == nil {
			code = candidate
			break
		}
		lastErr = err
		if !isUniqueViolation(err) {
			break
		}
	}
	if code == "" {
		slog.Error("rotate atproto invite code", "error", lastErr, "conversation_id", id)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"invite_code": code})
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
	role, ok := s.requireMemberRole(w, id, v)
	if !ok {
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

// RemoveMember handles DELETE /api/conversations/{id}/members/{username}. The
// path value is the target's DID; a member may remove only themselves and the
// owner can never leave.
func (s *Server) RemoveMember(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.removeMember(w, r, v)
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request, v Viewer) {
	id := r.PathValue("id")
	targetDID := r.PathValue("username")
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
		if err != nil && !isGroupXRPCName(err, groupErrNotAMember) {
			writeUpstreamErr(w, err)
			return
		}
	} else {
		err := s.withAccount(ctx, conv.OwnerDID, func(owner spaces.Account) error {
			return s.Groups.EjectMember(ctx, owner, conv.GroupDID, targetDID)
		})
		// Only a missing member record means the eject already happened. An
		// unknown group or space is a real failure the caller must see.
		if err != nil && !isGroupXRPCName(err, groupErrRecordNotFound) {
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

// isUniqueViolation reports whether err is a SQLite UNIQUE constraint failure.
// String matching avoids depending on the driver's typed error.
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint")
}

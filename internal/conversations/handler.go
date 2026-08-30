package conversations

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"waffle-app/internal/auth"
	"waffle-app/internal/invitecodes"
	"waffle-app/internal/storage"
)

type Handler struct {
	DB           *storage.DB
	Sessions     *auth.Store
	CookieConfig auth.CookieConfig
}

func NewHandler(db *storage.DB, sessions *auth.Store) *Handler {
	return &Handler{DB: db, Sessions: sessions}
}

// POST /api/conversations
// Body: { "name": "College Friends" }
// Response: { "id": "...", "invite_code": "..." }
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     string `json:"name"`
		Username string `json:"username"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}

	body.Name = strings.TrimSpace(body.Name)
	body.Username = strings.TrimSpace(body.Username)
	if body.Name == "" {
		http.Error(w, "invalid body: 'name' is required", http.StatusBadRequest)
		return
	}

	username := body.Username
	authenticated := false
	if session, ok := h.sessionFromRequest(r); ok {
		username = session.Username
		authenticated = true
	}
	if username == "" {
		http.Error(w, "invalid body: 'username' is required when creating your first conversation", http.StatusBadRequest)
		return
	}

	id, err := generateID()
	if err != nil {
		slog.Error("failed to generate conversation id", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	inviteCode, err := invitecodes.Generate()
	if err != nil {
		slog.Error("failed to generate invite code", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if err := h.DB.CreateConversation(id, inviteCode, body.Name); err != nil {
		slog.Error("failed to create conversation", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// Creator automatically joins the conversation as its owner.
	if err := h.DB.AddMemberWithRole(id, username, "owner"); err != nil {
		slog.Error("failed to add creator as member", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if !authenticated {
		token, err := h.Sessions.Create(username)
		if err != nil {
			slog.Error("failed to create session", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		auth.SetCookie(w, token, h.CookieConfig)
	}

	slog.Info("conversation created", "id", id, "name", body.Name, "creator", username)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{
		"id":          id,
		"invite_code": inviteCode,
		"name":        body.Name,
		"role":        "owner",
		"owner":       username,
	})
}

type conversationResponse struct {
	ID         string `json:"id"`
	InviteCode string `json:"invite_code"`
	Name       string `json:"name"`
	Role       string `json:"role"`
	Owner      string `json:"owner,omitempty"`
	NewCount   int    `json:"new_count"`
	LastSeenAt string `json:"last_seen_at,omitempty"`
}

func buildConversationResponse(conversations []storage.Conversation, newCounts map[string]int, seen map[string]time.Time) []conversationResponse {
	result := make([]conversationResponse, 0, len(conversations))
	for _, c := range conversations {
		item := conversationResponse{ID: c.ID, InviteCode: c.InviteCode, Name: c.Name, Role: c.Role, Owner: c.Owner}
		if newCounts != nil {
			item.NewCount = newCounts[c.ID]
		}
		if t, ok := seen[c.ID]; ok {
			item.LastSeenAt = t.UTC().Format(time.RFC3339)
		}
		result = append(result, item)
	}
	return result
}

// conversationFeed loads the per-conversation "new" counts and last-seen times
// for a user, used to enrich conversation list responses.
func (h *Handler) conversationFeed(username string) (map[string]int, map[string]time.Time) {
	newCounts, err := h.DB.CountNewVideos(username)
	if err != nil {
		slog.Error("failed to count new videos", "error", err, "username", username)
		newCounts = map[string]int{}
	}
	seen, err := h.DB.GetSeenTimes(username)
	if err != nil {
		slog.Error("failed to load seen times", "error", err, "username", username)
		seen = map[string]time.Time{}
	}
	return newCounts, seen
}

// GET /api/conversations
// Response: [{ "id": "...", "invite_code": "...", "name": "...", "new_count": N }, ...]
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	session, ok := h.requireSession(w, r)
	if !ok {
		return
	}

	feed, ok := h.conversationListFor(w, session.Username)
	if !ok {
		return
	}

	slog.Debug("listed conversations", "username", session.Username, "count", len(feed))

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(feed)
}

// GET /api/me
// Response: { "username": "...", "conversations": [...] }
func (h *Handler) Me(w http.ResponseWriter, r *http.Request) {
	session, ok := h.requireSession(w, r)
	if !ok {
		return
	}

	feed, ok := h.conversationListFor(w, session.Username)
	if !ok {
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct {
		Username      string                 `json:"username"`
		Conversations []conversationResponse `json:"conversations"`
	}{
		Username:      session.Username,
		Conversations: feed,
	})
}

// conversationListFor returns the user's conversations enriched with new-counts
// and last-seen times, writing an HTTP error on failure.
func (h *Handler) conversationListFor(w http.ResponseWriter, username string) ([]conversationResponse, bool) {
	conversations, err := h.DB.GetConversationsByUsername(username)
	if err != nil {
		slog.Error("failed to list conversations", "error", err, "username", username)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, false
	}
	newCounts, seen := h.conversationFeed(username)
	return buildConversationResponse(conversations, newCounts, seen), true
}

// POST /api/conversations/join
// Body: { "invite_code": "...", "username": "..." }
func (h *Handler) Join(w http.ResponseWriter, r *http.Request) {
	var body struct {
		InviteCode string `json:"invite_code"`
		Username   string `json:"username"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.InviteCode == "" || body.Username == "" {
		http.Error(w, "invalid body: 'invite_code' and 'username' are required", http.StatusBadRequest)
		return
	}

	conversation, err := h.DB.GetConversationByInviteCode(body.InviteCode)
	if err != nil {
		slog.Error("failed to look up invite code", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if conversation == nil {
		slog.Warn("invalid invite code used", "invite_code", body.InviteCode, "username", body.Username)
		http.Error(w, "invalid invite code", http.StatusUnauthorized)
		return
	}

	if err := h.DB.AddMember(conversation.ID, body.Username); err != nil {
		slog.Error("failed to add member", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	token, err := h.Sessions.Create(body.Username)
	if err != nil {
		slog.Error("failed to create session", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	auth.SetCookie(w, token, h.CookieConfig)
	slog.Info("user joined conversation", "username", body.Username, "conversation_id", conversation.ID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"conversation_id": conversation.ID,
		"username":        body.Username,
	})
}

// GET /api/conversations/{id}/members
func (h *Handler) Members(w http.ResponseWriter, r *http.Request) {
	session, ok := h.requireSession(w, r)
	if !ok {
		return
	}

	conversationID, ok := h.requireMember(w, r, session.Username)
	if !ok {
		return
	}

	members, err := h.DB.GetMembers(conversationID)
	if err != nil {
		slog.Error("failed to load members", "error", err, "conversation_id", conversationID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(members)
}

// POST /api/conversations/{id}/rotate-invite  (owner only)
// Generates a fresh invite code and invalidates the previous one.
func (h *Handler) RotateInvite(w http.ResponseWriter, r *http.Request) {
	session, ok := h.requireSession(w, r)
	if !ok {
		return
	}
	conversationID, ok := h.requireMember(w, r, session.Username)
	if !ok {
		return
	}
	if !h.requireOwner(w, r, conversationID, session.Username) {
		return
	}

	// ponytail: 3-word codes can collide; retry a few times. The UNIQUE
	// constraint is the guard. Bump attempts if invite list ever feels small.
	var code string
	for i := 0; i < 5; i++ {
		c, err := invitecodes.Generate()
		if err != nil {
			slog.Error("failed to generate invite code", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if err := h.DB.UpdateInviteCode(conversationID, c); err != nil {
			if isUniqueConstraintErr(err) {
				continue
			}
			slog.Error("failed to rotate invite code", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		code = c
		break
	}
	if code == "" {
		slog.Error("could not generate a unique invite code after retries")
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	slog.Info("invite code rotated", "conversation_id", conversationID, "by", session.Username)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"invite_code": code})
}

// POST /api/conversations/{id}/rename  (owner only)
// Body: { "name": "New Name" }
func (h *Handler) Rename(w http.ResponseWriter, r *http.Request) {
	session, ok := h.requireSession(w, r)
	if !ok {
		return
	}
	conversationID, ok := h.requireMember(w, r, session.Username)
	if !ok {
		return
	}
	if !h.requireOwner(w, r, conversationID, session.Username) {
		return
	}

	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if body.Name == "" {
		http.Error(w, "invalid body: 'name' is required", http.StatusBadRequest)
		return
	}

	if err := h.DB.RenameConversation(conversationID, body.Name); err != nil {
		slog.Error("failed to rename conversation", "error", err, "conversation_id", conversationID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	slog.Info("conversation renamed", "conversation_id", conversationID, "by", session.Username)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"name": body.Name})
}

// DELETE /api/conversations/{id}/members/{username}
// Removing yourself = leave (any member). Removing someone else = owner only.
// ponytail: if the last owner leaves, the group becomes unmanageable (no
// rotate/rename/remove). Add ownership transfer if that ever bites.
func (h *Handler) RemoveMember(w http.ResponseWriter, r *http.Request) {
	session, ok := h.requireSession(w, r)
	if !ok {
		return
	}
	conversationID, ok := h.requireMember(w, r, session.Username)
	if !ok {
		return
	}

	target := r.PathValue("username")
	if target == "" {
		http.Error(w, "'username' is required", http.StatusBadRequest)
		return
	}
	if target != session.Username && !h.requireOwner(w, r, conversationID, session.Username) {
		return
	}

	if err := h.DB.RemoveMember(conversationID, target); err != nil {
		slog.Error("failed to remove member", "error", err, "conversation_id", conversationID, "target", target)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	slog.Info("member removed", "conversation_id", conversationID, "target", target, "by", session.Username)
	w.WriteHeader(http.StatusNoContent)
}

// POST /api/conversations/{id}/seen
// Marks the conversation as seen by the caller, advancing their last_seen_at.
func (h *Handler) Seen(w http.ResponseWriter, r *http.Request) {
	session, ok := h.requireSession(w, r)
	if !ok {
		return
	}

	conversationID, ok := h.requireMember(w, r, session.Username)
	if !ok {
		return
	}

	if err := h.DB.MarkConversationSeen(conversationID, session.Username, time.Now()); err != nil {
		slog.Error("failed to mark conversation seen", "error", err, "conversation_id", conversationID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// POST /api/logout
func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	token, ok := auth.FromRequest(r)
	if ok {
		if err := h.Sessions.Delete(token); err != nil {
			slog.Error("failed to delete session", "error", err)
		}
	}
	auth.ClearCookie(w, h.CookieConfig)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) requireSession(w http.ResponseWriter, r *http.Request) (*auth.Session, bool) {
	session, ok := h.sessionFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, false
	}
	return session, true
}

// requireMember validates the path conversation id and that the user belongs to it.
func (h *Handler) requireMember(w http.ResponseWriter, r *http.Request, username string) (string, bool) {
	conversationID := r.PathValue("id")
	if conversationID == "" {
		http.Error(w, "'id' is required", http.StatusBadRequest)
		return "", false
	}
	isMember, err := h.DB.IsMember(conversationID, username)
	if err != nil {
		slog.Error("failed to check membership", "error", err, "conversation_id", conversationID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return "", false
	}
	if !isMember {
		http.Error(w, "forbidden", http.StatusForbidden)
		return "", false
	}
	return conversationID, true
}

func (h *Handler) sessionFromRequest(r *http.Request) (*auth.Session, bool) {
	token, ok := auth.FromRequest(r)
	if !ok {
		return nil, false
	}
	return h.Sessions.Get(token)
}

// requireOwner checks that the user is the owner of the conversation.
func (h *Handler) requireOwner(w http.ResponseWriter, r *http.Request, conversationID, username string) bool {
	role, err := h.DB.MemberRole(conversationID, username)
	if err != nil {
		slog.Error("failed to check member role", "error", err, "conversation_id", conversationID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return false
	}
	if role != "owner" {
		http.Error(w, "forbidden: owner only", http.StatusForbidden)
		return false
	}
	return true
}

func generateID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// isUniqueConstraintErr reports whether err is a SQLite UNIQUE constraint
// failure. ponytail: string match on modernc's error message avoids pulling
// in the driver's typed error; revisit if we switch drivers.
func isUniqueConstraintErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint")
}

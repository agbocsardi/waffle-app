package atbackend

import (
	"context"
	"net/http"

	"waffle-app/internal/storage"
)

// CreateConversation creates a new space and its conversation row.
func (s *Server) CreateConversation(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// ListConversations lists the viewer's conversations.
func (s *Server) ListConversations(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// JoinConversation joins a conversation through its invite code.
func (s *Server) JoinConversation(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// ConversationMembers lists a conversation's members.
func (s *Server) ConversationMembers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// MarkSeen records that the viewer opened a conversation.
func (s *Server) MarkSeen(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// RotateInvite replaces a conversation's invite code.
func (s *Server) RotateInvite(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// RenameConversation renames a conversation.
func (s *Server) RenameConversation(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// RemoveMember removes a member from a conversation.
func (s *Server) RemoveMember(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// conversationList loads the conversations a viewer belongs to.
func conversationList(ctx context.Context, v Viewer) ([]storage.ATPConversation, error) {
	return nil, errNotImplemented
}

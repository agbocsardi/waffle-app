package storage

import (
	"database/sql"
	"fmt"
	"time"
)

type Conversation struct {
	ID         string
	InviteCode string
	Name       string
	CreatedAt  time.Time
	Role       string // caller's role in this conversation ("owner"/"member"); empty when unset
	Owner      string // owner's username; empty when unset
}

func (db *DB) CreateConversation(id, inviteCode, name string) error {
	_, err := db.Exec(
		`INSERT INTO conversations (id, invite_code, name) VALUES (?, ?, ?)`,
		id, inviteCode, name,
	)
	if err != nil {
		return fmt.Errorf("create conversation: %w", err)
	}
	return nil
}

func (db *DB) GetConversationByInviteCode(inviteCode string) (*Conversation, error) {
	row := db.QueryRow(
		`SELECT id, invite_code, name, created_at FROM conversations WHERE invite_code = ?`,
		inviteCode,
	)
	c := &Conversation{}
	err := row.Scan(&c.ID, &c.InviteCode, &c.Name, &c.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get conversation by invite code: %w", err)
	}
	return c, nil
}

func (db *DB) GetConversationsByUsername(username string) ([]Conversation, error) {
	rows, err := db.Query(`
		SELECT c.id, c.invite_code, c.name, c.created_at,
		       m.role,
		       COALESCE((
		           SELECT o.username FROM members o
		           WHERE o.conversation_id = c.id AND o.role = 'owner'
		           LIMIT 1
		       ), '') AS owner
		FROM conversations c
		JOIN members m ON c.id = m.conversation_id
		WHERE m.username = ?
		ORDER BY c.created_at DESC
	`, username)
	if err != nil {
		return nil, fmt.Errorf("get conversations by username: %w", err)
	}
	defer rows.Close()

	var conversations []Conversation
	for rows.Next() {
		c := Conversation{}
		if err := rows.Scan(&c.ID, &c.InviteCode, &c.Name, &c.CreatedAt, &c.Role, &c.Owner); err != nil {
			return nil, fmt.Errorf("scan conversation: %w", err)
		}
		conversations = append(conversations, c)
	}
	return conversations, nil
}

func (db *DB) IsMember(conversationID, username string) (bool, error) {
	var count int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM members WHERE conversation_id = ? AND username = ?`,
		conversationID, username,
	).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("check membership: %w", err)
	}
	return count > 0, nil
}

func (db *DB) AddMember(conversationID, username string) error {
	return db.AddMemberWithRole(conversationID, username, "member")
}

// AddMemberWithRole inserts a member with an explicit role ("owner" or "member").
func (db *DB) AddMemberWithRole(conversationID, username, role string) error {
	_, err := db.Exec(
		`INSERT OR IGNORE INTO members (conversation_id, username, role) VALUES (?, ?, ?)`,
		conversationID, username, role,
	)
	if err != nil {
		return fmt.Errorf("add member: %w", err)
	}
	return nil
}

// MemberRole returns the caller's role in a conversation, or "" if they are
// not a member.
func (db *DB) MemberRole(conversationID, username string) (string, error) {
	var role string
	err := db.QueryRow(
		`SELECT role FROM members WHERE conversation_id = ? AND username = ?`,
		conversationID, username,
	).Scan(&role)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get member role: %w", err)
	}
	return role, nil
}

// UpdateInviteCode rotates a conversation's invite code. Returns an error if
// the conversation does not exist or the new code collides with another.
func (db *DB) UpdateInviteCode(conversationID, code string) error {
	res, err := db.Exec(`UPDATE conversations SET invite_code = ? WHERE id = ?`, code, conversationID)
	if err != nil {
		return fmt.Errorf("update invite code: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("conversation not found")
	}
	return nil
}

// RenameConversation updates a conversation's display name.
func (db *DB) RenameConversation(conversationID, name string) error {
	res, err := db.Exec(`UPDATE conversations SET name = ? WHERE id = ?`, name, conversationID)
	if err != nil {
		return fmt.Errorf("rename conversation: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("conversation not found")
	}
	return nil
}

// RemoveMember deletes a member from a conversation. No-op if not a member.
func (db *DB) RemoveMember(conversationID, username string) error {
	_, err := db.Exec(
		`DELETE FROM members WHERE conversation_id = ? AND username = ?`,
		conversationID, username,
	)
	if err != nil {
		return fmt.Errorf("remove member: %w", err)
	}
	return nil
}

func (db *DB) GetMembers(conversationID string) ([]string, error) {
	rows, err := db.Query(
		`SELECT username FROM members WHERE conversation_id = ? ORDER BY username`,
		conversationID,
	)
	if err != nil {
		return nil, fmt.Errorf("get members: %w", err)
	}
	defer rows.Close()

	var members []string
	for rows.Next() {
		var username string
		if err := rows.Scan(&username); err != nil {
			return nil, fmt.Errorf("scan member: %w", err)
		}
		members = append(members, username)
	}
	return members, nil
}

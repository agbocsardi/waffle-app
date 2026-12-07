package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrATPInviteeIsMember reports that no invite was stored because the invitee
// already belongs to the conversation.
var ErrATPInviteeIsMember = errors.New("atproto invitee is already a member")

// ATPInvite is one pending invitation to a conversation. The invitee is named
// by DID and may not have signed in to Waffle yet.
type ATPInvite struct {
	ConversationID string
	InviteeDID     string
	InviteeHandle  string
	InviterDID     string
	CreatedAt      time.Time
}

// ATPPendingInvite is an invitation as the invitee sees it, with enough of the
// conversation and inviter to render it.
type ATPPendingInvite struct {
	ConversationID string
	Kind           string
	Title          string
	InviterDID     string
	InviterHandle  string
	CreatedAt      time.Time
}

// CreateATPInvite records a pending invitation. Inviting again only refreshes
// the stored handle. A member is never given an invite, so a concurrent accept
// cannot leave a DID both joined and invited; that case reports
// ErrATPInviteeIsMember.
func (db *DB) CreateATPInvite(conversationID, inviteeDID, inviteeHandle, inviterDID string) error {
	res, err := db.Exec(
		`INSERT INTO atp_invites (conversation_id, invitee_did, invitee_handle, inviter_did)
		 SELECT ?, ?, ?, ?
		 WHERE NOT EXISTS (SELECT 1 FROM atp_members WHERE conversation_id = ? AND did = ?)
		 ON CONFLICT (conversation_id, invitee_did) DO UPDATE SET invitee_handle = excluded.invitee_handle`,
		conversationID, inviteeDID, inviteeHandle, inviterDID, conversationID, inviteeDID,
	)
	if err != nil {
		return fmt.Errorf("create atproto invite: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("create atproto invite: %w", err)
	}
	if n == 0 {
		return ErrATPInviteeIsMember
	}
	return nil
}

// GetATPInvite loads one pending invitation, returning sql.ErrNoRows when the
// DID has none for the conversation.
func (db *DB) GetATPInvite(conversationID, inviteeDID string) (*ATPInvite, error) {
	inv := &ATPInvite{}
	err := db.QueryRow(
		`SELECT conversation_id, invitee_did, invitee_handle, inviter_did, created_at
		 FROM atp_invites WHERE conversation_id = ? AND invitee_did = ?`,
		conversationID, inviteeDID,
	).Scan(&inv.ConversationID, &inv.InviteeDID, &inv.InviteeHandle, &inv.InviterDID, &inv.CreatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("get atproto invite: %w", err)
	}
	return inv, nil
}

// ListATPInvitesForDID returns the DID's pending invitations, newest first.
func (db *DB) ListATPInvitesForDID(did string) ([]ATPPendingInvite, error) {
	rows, err := db.Query(`
		SELECT i.conversation_id, c.kind, c.title, i.inviter_did,
		       COALESCE((SELECT m.handle FROM atp_members m
		                 WHERE m.conversation_id = i.conversation_id AND m.did = i.inviter_did),
		                (SELECT a.handle FROM atp_accounts a WHERE a.did = i.inviter_did), ''),
		       i.created_at
		FROM atp_invites i
		JOIN atp_conversations c ON c.id = i.conversation_id
		WHERE i.invitee_did = ?
		ORDER BY i.created_at DESC, i.conversation_id DESC
	`, did)
	if err != nil {
		return nil, fmt.Errorf("list atproto invites: %w", err)
	}
	defer rows.Close()

	out := make([]ATPPendingInvite, 0)
	for rows.Next() {
		var p ATPPendingInvite
		if err := rows.Scan(&p.ConversationID, &p.Kind, &p.Title, &p.InviterDID, &p.InviterHandle, &p.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan atproto invite: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list atproto invites: %w", err)
	}
	return out, nil
}

// ListATPInvitesForConversation returns a conversation's pending invitations,
// oldest first.
func (db *DB) ListATPInvitesForConversation(conversationID string) ([]ATPInvite, error) {
	rows, err := db.Query(`
		SELECT conversation_id, invitee_did, invitee_handle, inviter_did, created_at
		FROM atp_invites WHERE conversation_id = ?
		ORDER BY created_at ASC, invitee_did ASC
	`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("list atproto conversation invites: %w", err)
	}
	defer rows.Close()

	out := make([]ATPInvite, 0)
	for rows.Next() {
		var inv ATPInvite
		if err := rows.Scan(&inv.ConversationID, &inv.InviteeDID, &inv.InviteeHandle, &inv.InviterDID, &inv.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan atproto conversation invite: %w", err)
		}
		out = append(out, inv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list atproto conversation invites: %w", err)
	}
	return out, nil
}

// AcceptATPInvite turns a pending invitation into a membership in one
// transaction. The remote grant must already have succeeded. An invitation that
// was withdrawn or accepted elsewhere reports sql.ErrNoRows and no membership.
func (db *DB) AcceptATPInvite(conversationID, did, handle string) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin accept atproto invite: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.Exec(
		`DELETE FROM atp_invites WHERE conversation_id = ? AND invitee_did = ?`,
		conversationID, did,
	)
	if err != nil {
		return fmt.Errorf("accept atproto invite: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("accept atproto invite: %w", err)
	} else if n == 0 {
		return sql.ErrNoRows
	}

	if _, err := tx.Exec(
		`INSERT INTO atp_members (conversation_id, did, handle, role) VALUES (?, ?, ?, 'member')
		 ON CONFLICT (conversation_id, did) DO UPDATE SET handle = excluded.handle`,
		conversationID, did, handle,
	); err != nil {
		return fmt.Errorf("accept atproto invite: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit accept atproto invite: %w", err)
	}
	return nil
}

// DeleteATPInvite drops a pending invitation (declined or withdrawn) and
// reports whether one existed.
func (db *DB) DeleteATPInvite(conversationID, inviteeDID string) (bool, error) {
	res, err := db.Exec(
		`DELETE FROM atp_invites WHERE conversation_id = ? AND invitee_did = ?`,
		conversationID, inviteeDID,
	)
	if err != nil {
		return false, fmt.Errorf("delete atproto invite: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

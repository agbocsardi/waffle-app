package storage

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// ATPConversationSummary is one conversation as seen by one of its members. It
// carries the caller's role plus the unread count and last activity the home
// screen needs. For a direct conversation, Peer* describe the other person.
type ATPConversationSummary struct {
	ID            string
	SpaceURI      string
	OwnerDID      string
	Title         string
	Kind          string
	Role          string
	CreatedAt     time.Time
	NewCount      int
	LatestVideoAt *time.Time
	LastSeenAt    *time.Time

	PeerDID    string
	PeerHandle string
	// PeerJoined reports the peer is a member; PeerInvited that their invite
	// is still pending. Both false means they declined or left.
	PeerJoined  bool
	PeerInvited bool
}

// conversationColumns is the column list scanned by scanTargets.
const conversationColumns = `id, space_uri, group_did, owner_did, title, kind, peer_did, peer_handle, created_at`

func (c *ATPConversation) scanTargets() []any {
	return []any{&c.ID, &c.SpaceURI, &c.GroupDID, &c.OwnerDID, &c.Title, &c.Kind, &c.PeerDID, &c.PeerHandle, &c.CreatedAt}
}

// IsUniqueViolation reports whether err is a SQLite UNIQUE constraint failure.
// String matching avoids depending on the driver's typed error.
func IsUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint")
}

// CreateATPConversation inserts a personal-space group conversation and its
// owner membership in one transaction.
func (db *DB) CreateATPConversation(id, spaceURI, ownerDID, ownerHandle, title string) error {
	return db.CreateATPConversationInGroup(id, spaceURI, "", ownerDID, ownerHandle, title)
}

// CreateATPConversationInGroup inserts a group conversation (optionally owned
// by an atgrp group DID) and its owner membership in one transaction.
func (db *DB) CreateATPConversationInGroup(id, spaceURI, groupDID, ownerDID, ownerHandle, title string) error {
	return db.createConversation(ATPConversation{
		ID: id, SpaceURI: spaceURI, GroupDID: groupDID, OwnerDID: ownerDID, Title: title, Kind: KindGroup,
	}, ownerHandle)
}

// CreateATPDirectConversation inserts a 1:1 between the owner and peer: the
// conversation, the owner's membership and the peer's pending invite, in one
// transaction. A second 1:1 for the same pair fails with a UNIQUE violation.
func (db *DB) CreateATPDirectConversation(id, spaceURI, groupDID, ownerDID, ownerHandle, peerDID, peerHandle string) error {
	return db.createConversation(ATPConversation{
		ID: id, SpaceURI: spaceURI, GroupDID: groupDID, OwnerDID: ownerDID,
		Kind: KindDirect, PeerDID: peerDID, PeerHandle: peerHandle,
	}, ownerHandle)
}

func (db *DB) createConversation(c ATPConversation, ownerHandle string) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin create atproto conversation: %w", err)
	}
	defer tx.Rollback()

	var directKey any
	if c.Kind == KindDirect {
		directKey = DirectPairKey(c.OwnerDID, c.PeerDID)
	}
	if _, err := tx.Exec(
		`INSERT INTO atp_conversations (id, space_uri, group_did, owner_did, title, kind, peer_did, peer_handle, direct_key)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.SpaceURI, c.GroupDID, c.OwnerDID, c.Title, c.Kind, c.PeerDID, c.PeerHandle, directKey,
	); err != nil {
		return fmt.Errorf("create atproto conversation: %w", err)
	}
	if _, err := tx.Exec(
		`INSERT INTO atp_members (conversation_id, did, handle, role) VALUES (?, ?, ?, 'owner')`,
		c.ID, c.OwnerDID, ownerHandle,
	); err != nil {
		return fmt.Errorf("create atproto conversation owner: %w", err)
	}
	if c.Kind == KindDirect {
		if _, err := tx.Exec(
			`INSERT INTO atp_invites (conversation_id, invitee_did, invitee_handle, inviter_did) VALUES (?, ?, ?, ?)`,
			c.ID, c.PeerDID, c.PeerHandle, c.OwnerDID,
		); err != nil {
			return fmt.Errorf("create atproto direct invite: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit atproto conversation: %w", err)
	}
	return nil
}

// DirectPairKey is the order-independent key of a DID pair, so a 1:1 has one
// row whichever side started it. It is also the namespace of the lock that
// serialises provisioning a 1:1.
func DirectPairKey(a, b string) string {
	if b < a {
		a, b = b, a
	}
	return a + " " + b
}

// GetATPDirectConversation finds the 1:1 between two DIDs in either direction,
// returning sql.ErrNoRows when there is none.
func (db *DB) GetATPDirectConversation(a, b string) (*ATPConversation, error) {
	conv := &ATPConversation{}
	err := db.QueryRow(
		`SELECT `+conversationColumns+` FROM atp_conversations WHERE direct_key = ?`,
		DirectPairKey(a, b),
	).Scan(conv.scanTargets()...)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("get atproto direct conversation: %w", err)
	}
	return conv, nil
}

// ListATPConversationsForDID returns the conversations the DID belongs to, with
// the caller's role, unread count and last upload time.
//
// A video counts as new when it was not authored by the caller, its author is
// still a member, and it is either the caller's first visit or newer than their
// last_seen_at.
//
// Timestamps are compared through julianday(substr(..., 1, 19)): the sqlite
// driver stores a bound time.Time as Go's "2006-01-02 15:04:05 +0000 UTC"
// string, which julianday() cannot parse, while CURRENT_TIMESTAMP and RFC3339
// text are parseable. All three agree on their leading 19 characters, which
// julianday() reads as UTC, so comparisons have one-second resolution.
func (db *DB) ListATPConversationsForDID(did string) ([]ATPConversationSummary, error) {
	rows, err := db.Query(`
		SELECT c.id, c.space_uri, c.owner_did, c.title, c.kind, c.created_at, m.role, m.last_seen_at,
		       (
		           SELECT COUNT(*)
		           FROM atp_videos v
		           WHERE v.conversation_id = c.id
		             AND v.author_did <> m.did
		             AND EXISTS (
		                 SELECT 1 FROM atp_members am
		                 WHERE am.conversation_id = c.id AND am.did = v.author_did
		             )
		             AND (
		                 m.last_seen_at IS NULL
		                 OR julianday(substr(v.created_at, 1, 19)) > julianday(substr(m.last_seen_at, 1, 19))
		             )
		       ) AS new_count,
		       (
		           SELECT v.created_at
		           FROM atp_videos v
		           WHERE v.conversation_id = c.id
		           ORDER BY julianday(substr(v.created_at, 1, 19)) DESC, v.id DESC
		           LIMIT 1
		       ) AS latest_video_at,
		       CASE WHEN c.kind = 'direct' THEN
		           CASE WHEN c.owner_did = m.did THEN c.peer_did ELSE c.owner_did END
		       ELSE '' END AS peer_did,
		       CASE WHEN c.kind = 'direct' THEN
		           CASE WHEN c.owner_did = m.did THEN c.peer_handle
		                ELSE COALESCE((SELECT o.handle FROM atp_members o
		                               WHERE o.conversation_id = c.id AND o.did = c.owner_did), '') END
		       ELSE '' END AS peer_handle,
		       CASE WHEN c.kind = 'direct' THEN EXISTS (
		           SELECT 1 FROM atp_members p WHERE p.conversation_id = c.id AND p.did <> m.did
		       ) ELSE 0 END AS peer_joined,
		       CASE WHEN c.kind = 'direct' THEN EXISTS (
		           SELECT 1 FROM atp_invites i WHERE i.conversation_id = c.id AND i.invitee_did <> m.did
		       ) ELSE 0 END AS peer_invited
		FROM atp_conversations c
		JOIN atp_members m ON m.conversation_id = c.id
		WHERE m.did = ?
		ORDER BY c.created_at DESC, c.id DESC
	`, did)
	if err != nil {
		return nil, fmt.Errorf("list atproto conversations: %w", err)
	}
	defer rows.Close()

	summaries := make([]ATPConversationSummary, 0)
	for rows.Next() {
		s := ATPConversationSummary{}
		var lastSeen, latest sql.NullTime
		if err := rows.Scan(
			&s.ID, &s.SpaceURI, &s.OwnerDID, &s.Title, &s.Kind, &s.CreatedAt, &s.Role, &lastSeen,
			&s.NewCount, &latest, &s.PeerDID, &s.PeerHandle, &s.PeerJoined, &s.PeerInvited,
		); err != nil {
			return nil, fmt.Errorf("scan atproto conversation: %w", err)
		}
		if lastSeen.Valid {
			at := lastSeen.Time
			s.LastSeenAt = &at
		}
		if latest.Valid {
			at := latest.Time
			s.LatestVideoAt = &at
		}
		summaries = append(summaries, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list atproto conversations: %w", err)
	}
	return summaries, nil
}

// AddATPMember records a conversation membership. Repeated adds only refresh the
// stored handle; the existing role is kept so an owner is never demoted.
func (db *DB) AddATPMember(conversationID, did, handle, role string) error {
	_, err := db.Exec(
		`INSERT INTO atp_members (conversation_id, did, handle, role) VALUES (?, ?, ?, ?)
		 ON CONFLICT (conversation_id, did) DO UPDATE SET handle = excluded.handle`,
		conversationID, did, handle, role,
	)
	if err != nil {
		return fmt.Errorf("add atproto member: %w", err)
	}
	return nil
}

// RemoveATPMember deletes a membership and any invitation the DID still held,
// so a removed member is not left with a stale invite. It is a no-op when the
// DID is not a member.
func (db *DB) RemoveATPMember(conversationID, did string) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin remove atproto member: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`DELETE FROM atp_members WHERE conversation_id = ? AND did = ?`,
		conversationID, did,
	); err != nil {
		return fmt.Errorf("remove atproto member: %w", err)
	}
	if _, err := tx.Exec(
		`DELETE FROM atp_invites WHERE conversation_id = ? AND invitee_did = ?`,
		conversationID, did,
	); err != nil {
		return fmt.Errorf("remove atproto member: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit remove atproto member: %w", err)
	}
	return nil
}

// MarkATPSeen records the last time a member opened a conversation.
func (db *DB) MarkATPSeen(conversationID, did string, seenAt time.Time) error {
	_, err := db.Exec(
		`UPDATE atp_members SET last_seen_at = ? WHERE conversation_id = ? AND did = ?`,
		atpTimestamp(seenAt), conversationID, did,
	)
	if err != nil {
		return fmt.Errorf("mark atproto seen: %w", err)
	}
	return nil
}

// RenameATPConversation updates a conversation's title.
func (db *DB) RenameATPConversation(conversationID, title string) error {
	res, err := db.Exec(
		`UPDATE atp_conversations SET title = ? WHERE id = ?`,
		title, conversationID,
	)
	if err != nil {
		return fmt.Errorf("rename atproto conversation: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("atproto conversation not found")
	}
	return nil
}

// UpdateATPMemberHandle refreshes the cached handle for every membership of a
// DID, so member lists show handles rather than DIDs after a handle change.
func (db *DB) UpdateATPMemberHandle(did, handle string) error {
	_, err := db.Exec(`UPDATE atp_members SET handle = ? WHERE did = ?`, handle, did)
	if err != nil {
		return fmt.Errorf("update atproto member handle: %w", err)
	}
	return nil
}

// atpTimestamp renders a time as an RFC3339 UTC string, so last_seen_at stays
// parseable by SQLite's date functions instead of Go's default text form.
func atpTimestamp(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

package waffle

import (
	"errors"
	"strings"
)

// ErrPermissionDenied reports that the caller's role or conversation kind does
// not allow the requested lifecycle operation.
var ErrPermissionDenied = errors.New("waffle: permission denied")

// ErrGroupHostRequired reports that an atgrp group operation cannot be
// authorized or resolved because no group host client is configured.
var ErrGroupHostRequired = errors.New("waffle: group host not configured")

// IsValidDID reports whether did conforms to strict AT Protocol DID syntax:
// "did:<method>:<id>" with lowercase ASCII method, non-empty ASCII printable
// identifier characters, no whitespace/control/slash/query/fragment, max 2048 bytes.
func IsValidDID(did string) bool {
	if len(did) < len("did:a:b") || len(did) > 2048 {
		return false
	}
	if !strings.HasPrefix(did, "did:") {
		return false
	}
	rest := did[len("did:"):]
	sep := strings.IndexByte(rest, ':')
	if sep <= 0 || sep == len(rest)-1 {
		return false
	}
	method := rest[:sep]
	for i := 0; i < len(method); i++ {
		c := method[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	id := rest[sep+1:]
	if id[len(id)-1] == ':' || id[len(id)-1] == '%' {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '-' || c == '_' || c == ':' || c == '%'
		if !ok {
			return false
		}
	}
	return true
}

// MemberRole returns actorDID's standing in a conversation owned by ownerDID
// when membership is known. Non-members hold no role ("").
func MemberRole(ownerDID, actorDID string, isMember bool) Role {
	if !isMember || actorDID == "" {
		return ""
	}
	if ownerDID != "" && actorDID == ownerDID {
		return RoleOwner
	}
	return RoleMember
}

// ConversationRole returns actorDID's standing assuming actorDID is a known
// member of a conversation owned by ownerDID. Empty actorDID yields no role.
func ConversationRole(ownerDID, actorDID string) Role {
	return MemberRole(ownerDID, actorDID, actorDID != "")
}

// Kind is a conversation kind. It is an alias of string so the shared
// snapshot package can store a kind without importing this package.
type Kind = string

const (
	// KindGroup is a named group conversation, owned by an atgrp group.
	KindGroup Kind = "group"
	// KindDirect is a 1:1 between two accounts.
	KindDirect Kind = "direct"
)

// Role is a person's standing in a conversation.
type Role string

const (
	// RoleOwner runs the conversation.
	RoleOwner Role = "owner"
	// RoleMember has joined the conversation.
	RoleMember Role = "member"
	// RoleInvited holds a pending invitation and is not a member yet.
	RoleInvited Role = "invited"
)

const (
	// DefaultTitle is the title a group gets when its creator gives none.
	DefaultTitle = "New Conversation"
	// MaxTitleLength bounds a conversation title, in runes.
	MaxTitleLength = 100
	// UntitledGroupName stands in for a group whose title is empty.
	UntitledGroupName = "Untitled group"
)

// DirectPairKey is the order-independent key of a DID pair, so a 1:1 has one
// identity whichever side started it. The web prototype stored this exact
// format ("<lower DID> <higher DID>"), so existing keys stay valid.
func DirectPairKey(a, b string) string {
	if b < a {
		a, b = b, a
	}
	return a + " " + b
}

// CreateTitle applies the title rules for a new conversation: trim the request,
// fall back to DefaultTitle, and cap the length so one long paste cannot bloat
// every conversation list.
func CreateTitle(title string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return DefaultTitle
	}
	return truncateTitle(title)
}

// RenameTitle trims a requested new title and reports whether it may be used.
// Unlike CreateTitle it never substitutes a default: a blank or over-long
// rename is rejected so the caller can keep the old title.
func RenameTitle(title string) (string, bool) {
	title = strings.TrimSpace(title)
	if title == "" || len([]rune(title)) > MaxTitleLength {
		return "", false
	}
	return title, true
}

// ConversationName is what a conversation is called on screen: in a 1:1 the
// other person's display name, or their bare handle when the display name is
// blank; otherwise the group's title. A display name is untrusted profile text,
// so it is trimmed and a blank one counts as none. A 1:1 whose peer is unknown
// falls back like a group. Decorations such as an "@" prefix are left to each
// app.
func ConversationName(kind Kind, title, peerDisplayName, peerHandle string) string {
	if kind == KindDirect {
		if name := strings.TrimSpace(peerDisplayName); name != "" {
			return name
		}
		if peerHandle != "" {
			return peerHandle
		}
	}
	if title == "" {
		return UntitledGroupName
	}
	return title
}

// The permission rules below are the ones the web prototype's handlers
// enforced. Each takes the caller's role, and an unknown kind or an empty role
// (a non-member) grants nothing.

// CanRename reports whether role may change the title. A 1:1 has no title, so
// only the owner of a group may rename it.
func CanRename(kind Kind, role Role) bool {
	return kind == KindGroup && role == RoleOwner
}

// CanInvite reports whether role may invite an account. A 1:1 has no admin, so
// only the owner of a group may invite.
func CanInvite(kind Kind, role Role) bool {
	return kind == KindGroup && role == RoleOwner
}

// CanWithdrawInvite reports whether role may cancel a pending invitation. The
// old handler checked the owner role only, so a 1:1 owner may withdraw the
// peer's invite too. Only the owner starting the 1:1 again re-issues it; the
// peer starting it is refused until then.
func CanWithdrawInvite(role Role) bool {
	return role == RoleOwner
}

// CanRemoveOthers reports whether role may remove another member. A 1:1 has no
// admin: its owner can only leave, never drop the peer.
func CanRemoveOthers(kind Kind, role Role) bool {
	return kind == KindGroup && role == RoleOwner
}

// CanLeave reports whether role may remove themselves. The owner cannot leave,
// because the conversation would be left without one; this holds for a 1:1 and
// a group alike.
func CanLeave(role Role) bool {
	return role == RoleMember
}

// truncateTitle shortens title to MaxTitleLength runes.
func truncateTitle(title string) string {
	runes := []rune(title)
	if len(runes) > MaxTitleLength {
		return string(runes[:MaxTitleLength])
	}
	return title
}

package waffle

import (
	"strings"
	"testing"
)

func TestDirectPairKey(t *testing.T) {
	// Both directions of a pair share one key, in the web prototype's format.
	aliceToBob := DirectPairKey("did:plc:alice", "did:plc:bob")
	bobToAlice := DirectPairKey("did:plc:bob", "did:plc:alice")
	if aliceToBob != bobToAlice {
		t.Fatalf("pair keys differ: %q != %q", aliceToBob, bobToAlice)
	}
	if want := "did:plc:alice did:plc:bob"; aliceToBob != want {
		t.Fatalf("pair key = %q, want %q", aliceToBob, want)
	}

	if got := DirectPairKey("did:plc:alice", "did:plc:carol"); got == aliceToBob {
		t.Fatalf("different pairs share a key: %q", got)
	}
	if got, want := DirectPairKey("did:plc:alice", "did:plc:alice"), "did:plc:alice did:plc:alice"; got != want {
		t.Fatalf("self pair key = %q, want %q", got, want)
	}
}

func TestCreateTitle(t *testing.T) {
	cases := map[string]struct{ in, want string }{
		"trimmed":     {"  Friends  ", "Friends"},
		"empty":       {"", DefaultTitle},
		"blank":       {"   \t\n ", DefaultTitle},
		"at limit":    {strings.Repeat("x", MaxTitleLength), strings.Repeat("x", MaxTitleLength)},
		"over limit":  {strings.Repeat("x", MaxTitleLength+20), strings.Repeat("x", MaxTitleLength)},
		"multibyte":   {strings.Repeat("é", MaxTitleLength+1), strings.Repeat("é", MaxTitleLength)},
		"inner space": {"  Old   Friends ", "Old   Friends"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := CreateTitle(c.in); got != c.want {
				t.Fatalf("CreateTitle(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestRenameTitle(t *testing.T) {
	valid := map[string]string{
		"  Old Friends  ":                   "Old Friends",
		"Friends":                           "Friends",
		strings.Repeat("é", MaxTitleLength): strings.Repeat("é", MaxTitleLength),
	}
	for in, want := range valid {
		got, ok := RenameTitle(in)
		if !ok {
			t.Fatalf("RenameTitle(%q) rejected a valid title", in)
		}
		if got != want {
			t.Fatalf("RenameTitle(%q) = %q, want %q", in, got, want)
		}
	}

	invalid := map[string]string{
		"blank":                "   ",
		"empty":                "",
		"over limit":           strings.Repeat("x", MaxTitleLength+1),
		"multibyte over limit": strings.Repeat("é", MaxTitleLength+1),
	}
	for name, in := range invalid {
		t.Run(name, func(t *testing.T) {
			if _, ok := RenameTitle(in); ok {
				t.Fatalf("RenameTitle(%q) accepted an invalid title", in)
			}
		})
	}
}

func TestConversationName(t *testing.T) {
	// A 1:1 is named by the other person, never by a title: their display
	// name, or their handle when they have none.
	if got := ConversationName(KindDirect, "ignored", "Bob", "bob.test"); got != "Bob" {
		t.Fatalf("direct name = %q, want Bob", got)
	}
	if got := ConversationName(KindDirect, "ignored", "", "bob.test"); got != "bob.test" {
		t.Fatalf("direct name without display name = %q, want bob.test", got)
	}
	// A display name is untrusted profile text: blank counts as none.
	if got := ConversationName(KindDirect, "", " \t\n", "bob.test"); got != "bob.test" {
		t.Fatalf("direct name with blank display name = %q, want bob.test", got)
	}
	if got := ConversationName(KindDirect, "", "  Bob  ", "bob.test"); got != "Bob" {
		t.Fatalf("direct name = %q, want trimmed Bob", got)
	}
	// A 1:1 without a known peer falls back like a group, as the web app did.
	if got := ConversationName(KindDirect, "", "", ""); got != UntitledGroupName {
		t.Fatalf("peerless direct name = %q, want %q", got, UntitledGroupName)
	}
	if got := ConversationName(KindGroup, "Friends", "Bob", "bob.test"); got != "Friends" {
		t.Fatalf("group name = %q, want Friends", got)
	}
	if got := ConversationName(KindGroup, "", "Bob", "bob.test"); got != UntitledGroupName {
		t.Fatalf("untitled group name = %q, want %q", got, UntitledGroupName)
	}
}

func TestConversationPermissions(t *testing.T) {
	cases := []struct {
		kind        Kind
		role        Role
		rename      bool
		invite      bool
		withdraw    bool
		removeOther bool
		leave       bool
	}{
		{KindGroup, RoleOwner, true, true, true, true, false},
		{KindGroup, RoleMember, false, false, false, false, true},
		{KindGroup, RoleInvited, false, false, false, false, false},
		{KindGroup, "", false, false, false, false, false},
		{KindDirect, RoleOwner, false, false, true, false, false},
		{KindDirect, RoleMember, false, false, false, false, true},
		{KindDirect, RoleInvited, false, false, false, false, false},
		{"", "", false, false, false, false, false},
	}

	for _, c := range cases {
		label := string(c.kind) + "/" + string(c.role)
		if got := CanRename(c.kind, c.role); got != c.rename {
			t.Errorf("%s CanRename = %v, want %v", label, got, c.rename)
		}
		if got := CanInvite(c.kind, c.role); got != c.invite {
			t.Errorf("%s CanInvite = %v, want %v", label, got, c.invite)
		}
		if got := CanWithdrawInvite(c.role); got != c.withdraw {
			t.Errorf("%s CanWithdrawInvite = %v, want %v", label, got, c.withdraw)
		}
		if got := CanRemoveOthers(c.kind, c.role); got != c.removeOther {
			t.Errorf("%s CanRemoveOthers = %v, want %v", label, got, c.removeOther)
		}
		if got := CanLeave(c.role); got != c.leave {
			t.Errorf("%s CanLeave = %v, want %v", label, got, c.leave)
		}
	}
}

// Command verifyoracle replays traces emitted by spec/lean's `traces` binary
// against the real Go core packages (core/waffle and core/groupkeys) and fails
// on the first divergence.
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agbocsardi/waffle-app/core/groupkeys"
	"github.com/agbocsardi/waffle-app/core/waffle"
)

const (
	numUsers      = 4
	baseUnix      = int64(1766000000)
	keyPoolSize   = 64
	fullCryptoMax = 20 // run full real ML-KEM-768 + X25519 wrap/unwrap on seeds 0..20
	spaceURI      = "at:space/did:plc:group0/app.waffle.temp.conversation/3k7x2ab3cd4ef"
)

var userDIDs = [numUsers]string{
	"did:plc:user0",
	"did:plc:user1",
	"did:plc:user2",
	"did:plc:user3",
}

type videoRec struct {
	video    waffle.Video
	envelope []byte            // real PQ envelope bytes for seeds <= fullCryptoMax
	wrapped  map[string]string // did -> keyID (for fast seeds > fullCryptoMax)
}

type simState struct {
	seed        int
	isMember    [numUsers]bool
	declKeys    [numUsers][]waffle.PublicKeyEntry
	memberKeys  [numUsers][]waffle.PublicKeyEntry
	keyring     [numUsers][]*groupkeys.KeyPair
	keyIDToNum  map[string]int
	settings    [numUsers]*waffle.SettingsRecord
	videos      []videoRec
	lastSeen    [numUsers]*time.Time
	nextKeyID   int
	nextVideoID int
}

func newSimState(seed int) *simState {
	s := &simState{
		seed:        seed,
		keyIDToNum:  make(map[string]int),
		nextKeyID:   1,
		nextVideoID: 1,
	}
	s.isMember[0] = true
	return s
}

func ts(t int) time.Time {
	return time.Unix(baseUnix+int64(t), 0).UTC()
}

func daysFromMask(mask int) []int {
	var out []int
	for d := 0; d < 7; d++ {
		if (mask & (1 << d)) != 0 {
			out = append(out, d)
		}
	}
	return out
}

func maskFromDays(days []int) int {
	mask := 0
	for _, d := range days {
		if d >= 0 && d < 7 {
			mask |= 1 << d
		}
	}
	return mask
}

func didIndex(did string) int {
	for i, d := range userDIDs {
		if d == did {
			return i
		}
	}
	return -1
}

func buildKeyPool() []*groupkeys.KeyPair {
	now := ts(0)
	pool := make([]*groupkeys.KeyPair, keyPoolSize)
	for i := range pool {
		kp, err := groupkeys.GenerateKeyPair(now)
		if err != nil {
			fatal("generate key pool: %v", err)
		}
		pool[i] = kp
	}
	// Sort ascending by KeyID so Lean's integer keyId order (1 < 2 < 3 ...)
	// matches Go's lexicographical KeyID tie-breaker identically.
	slices.SortFunc(pool, func(a, b *groupkeys.KeyPair) int {
		return strings.Compare(a.KeyID, b.KeyID)
	})
	return pool
}

func (s *simState) activeKey(u int) (waffle.PublicKeyEntry, bool) {
	var mk *waffle.MemberKeyRecord
	if len(s.memberKeys[u]) > 0 {
		mk = &waffle.MemberKeyRecord{Type: waffle.CollectionMemberKey, Keys: s.memberKeys[u]}
	}
	var decl *waffle.DeclarationRecord
	if len(s.declKeys[u]) > 0 {
		decl = &waffle.DeclarationRecord{Type: waffle.CollectionDeclaration, Keys: s.declKeys[u]}
	}
	return waffle.SelectActiveKey(mk, decl)
}

func (s *simState) currentMembers() []string {
	var out []string
	for u := 0; u < numUsers; u++ {
		if s.isMember[u] {
			out = append(out, userDIDs[u])
		}
	}
	return out
}

func (s *simState) apply(pool []*groupkeys.KeyPair, op, u, a1, a2, t int) {
	switch op {
	case 0: // addMember
		if u < numUsers {
			s.isMember[u] = true
		}
	case 1: // removeMember
		if u > 0 && u < numUsers {
			s.isMember[u] = false
		}
	case 2, 4: // publishDeclKey (2) / publishMemberKey (4)
		if u < numUsers {
			kidNum := s.nextKeyID
			s.nextKeyID++
			kp := pool[kidNum-1]
			var entry waffle.PublicKeyEntry
			if a1 == 1 {
				entry = waffle.PublicKeyEntry{
					KeyID:     kp.KeyID,
					Algorithm: kp.Algorithm,
					PublicKey: kp.PublicKey(),
					CreatedAt: ts(t).Format(time.RFC3339),
				}
				s.keyIDToNum[kp.KeyID] = kidNum
				s.keyring[u] = append([]*groupkeys.KeyPair{kp}, s.keyring[u]...)
			} else {
				// Unsupported future algorithm: still valid in the list, ignored by SelectActiveKey.
				entry = waffle.PublicKeyEntry{
					KeyID:     fmt.Sprintf("unsupported-key-%016d", kidNum),
					Algorithm: "app.waffle.temp.defs#futureAlgV99",
					PublicKey: bytes.Repeat([]byte{0x99}, 64),
					CreatedAt: ts(t).Format(time.RFC3339),
				}
			}
			if op == 2 {
				s.declKeys[u] = append([]waffle.PublicKeyEntry{entry}, s.declKeys[u]...)
			} else {
				s.memberKeys[u] = append([]waffle.PublicKeyEntry{entry}, s.memberKeys[u]...)
			}
		}
	case 3: // revokeDeclKey
		if u < numUsers && len(s.declKeys[u]) > 0 {
			s.declKeys[u][0].RevokedAt = ts(t).Format(time.RFC3339)
		}
	case 5: // revokeMemberKey
		if u < numUsers && len(s.memberKeys[u]) > 0 {
			s.memberKeys[u][0].RevokedAt = ts(t).Format(time.RFC3339)
		}
	case 6: // writeSettings
		if u < numUsers {
			var rec waffle.SettingsRecord
			if a2 == 0 {
				// Invalid settings record (weekday 7 fails Validate).
				rec = waffle.SettingsRecord{
					Type:      waffle.CollectionSettings,
					Title:     strconv.Itoa(a1),
					Days:      []int{7},
					UpdatedAt: ts(t).Format(time.RFC3339),
				}
			} else {
				rec = waffle.SettingsRecord{
					Type:      waffle.CollectionSettings,
					Title:     strconv.Itoa(a1),
					Days:      daysFromMask(a2),
					UpdatedAt: ts(t).Format(time.RFC3339),
				}
			}
			s.settings[u] = &rec
		}
	case 7: // postVideo
		if u < numUsers && s.isMember[u] {
			vidNum := s.nextVideoID
			s.nextVideoID++
			rkey := fmt.Sprintf("3k7x2ab3c%04d", vidNum)
			v := waffle.Video{
				ID:        rkey,
				AuthorDID: userDIDs[u],
				RKey:      rkey,
				CreatedAt: ts(t),
			}
			var recipients []groupkeys.Recipient
			wrappedMap := make(map[string]string)
			for m := 0; m < numUsers; m++ {
				if !s.isMember[m] {
					continue
				}
				if active, ok := s.activeKey(m); ok {
					recipients = append(recipients, groupkeys.Recipient{
						DID:       userDIDs[m],
						KeyID:     active.KeyID,
						Algorithm: active.Algorithm,
						PublicKey: active.PublicKey,
					})
					wrappedMap[userDIDs[m]] = active.KeyID
				}
			}
			rec := videoRec{video: v, wrapped: wrappedMap}
			if s.seed <= fullCryptoMax && len(recipients) > 0 {
				cek := bytes.Repeat([]byte{byte(vidNum)}, groupkeys.CEKSize)
				env, err := groupkeys.WrapCEK(groupkeys.WrapContext{
					SpaceURI:  spaceURI,
					AuthorDID: userDIDs[u],
					RKey:      rkey,
				}, cek, recipients)
				if err != nil {
					fatal("seed %d WrapCEK: %v", s.seed, err)
				}
				rec.envelope = env
			}
			s.videos = append([]videoRec{rec}, s.videos...)
		}
	case 8: // markRead
		if u < numUsers {
			tm := ts(t)
			s.lastSeen[u] = &tm
		}
	}
}

func (s *simState) check(stepIdx int, want []int) {
	// 1. Effective settings (5 ints: valid, did, title, daysMask, updatedAt)
	var entries []waffle.MemberSettings
	for u := 0; u < numUsers; u++ {
		if s.isMember[u] && s.settings[u] != nil {
			entries = append(entries, waffle.MemberSettings{
				DID:    userDIDs[u],
				Record: *s.settings[u],
			})
		}
	}
	eff, ok := waffle.ResolveSettings(entries)
	var gotEff [5]int
	if ok {
		gotEff[0] = 1
		// Find which member DID owns the resolved record (matched by updatedAt + title + days).
		for u := numUsers - 1; u >= 0; u-- {
			if s.isMember[u] && s.settings[u] != nil &&
				s.settings[u].UpdatedAt == eff.UpdatedAt &&
				s.settings[u].Title == eff.Title &&
				maskFromDays(s.settings[u].Days) == maskFromDays(eff.Days) {
				gotEff[1] = u
				break
			}
		}
		gotEff[2], _ = strconv.Atoi(eff.Title)
		gotEff[3] = maskFromDays(eff.Days)
		tm, _ := time.Parse(time.RFC3339, eff.UpdatedAt)
		gotEff[4] = int(tm.Unix() - baseUnix)
	}
	for i := 0; i < 5; i++ {
		if gotEff[i] != want[i] {
			fatal("seed %d step %d: effectiveSettings[%d] = %d, want %d (got=%v want=%v)",
				s.seed, stepIdx, i, gotEff[i], want[i], gotEff, want[:5])
		}
	}

	// 2. Active keyId per user (4 ints)
	for u := 0; u < numUsers; u++ {
		gotKid := 0
		if active, ok := s.activeKey(u); ok {
			gotKid = s.keyIDToNum[active.KeyID]
		}
		if gotKid != want[5+u] {
			fatal("seed %d step %d: user %d activeKey = %d, want %d", s.seed, stepIdx, u, gotKid, want[5+u])
		}
	}

	// 3. Readable video count per user (4 ints) — real PQ UnwrapCEK on seeds 0..20!
	for u := 0; u < numUsers; u++ {
		gotRead := 0
		if s.isMember[u] {
			for _, vr := range s.videos {
				authorIdx := didIndex(vr.video.AuthorDID)
				if authorIdx < 0 || !s.isMember[authorIdx] {
					continue
				}
				if s.seed <= fullCryptoMax {
					if len(vr.envelope) == 0 {
						continue
					}
					_, err := groupkeys.UnwrapCEK(groupkeys.WrapContext{
						SpaceURI:  spaceURI,
						AuthorDID: vr.video.AuthorDID,
						RKey:      vr.video.RKey,
					}, userDIDs[u], s.keyring[u], vr.envelope)
					if err == nil {
						gotRead++
					}
				} else {
					kid, ok := vr.wrapped[userDIDs[u]]
					if !ok {
						continue
					}
					for _, kp := range s.keyring[u] {
						if kp.KeyID == kid {
							gotRead++
							break
						}
					}
				}
			}
		}
		if gotRead != want[9+u] {
			fatal("seed %d step %d: user %d readableCount = %d, want %d", s.seed, stepIdx, u, gotRead, want[9+u])
		}
	}

	// 4. Unread count per user via real waffle.UnreadCount (4 ints)
	videos := make([]waffle.Video, len(s.videos))
	for i, vr := range s.videos {
		videos[i] = vr.video
	}
	members := s.currentMembers()
	for u := 0; u < numUsers; u++ {
		gotUnread := waffle.UnreadCount(videos, members, userDIDs[u], s.lastSeen[u])
		if gotUnread != want[13+u] {
			fatal("seed %d step %d: user %d unreadCount = %d, want %d", s.seed, stepIdx, u, gotUnread, want[13+u])
		}
	}
}

func checkPermission(k, r, a, want int) {
	kind := waffle.KindGroup
	if k != 0 {
		kind = waffle.KindDirect
	}
	var role waffle.Role
	switch r {
	case 0:
		role = ""
	case 1:
		role = waffle.RoleOwner
	case 2:
		role = waffle.RoleMember
	default:
		role = waffle.RoleInvited
	}
	var got bool
	switch a {
	case 0:
		got = waffle.CanRename(kind, role)
	case 1:
		got = waffle.CanInvite(kind, role)
	case 2:
		got = waffle.CanWithdrawInvite(role)
	case 3:
		got = waffle.CanRemoveOthers(kind, role)
	default:
		got = waffle.CanLeave(role)
	}
	wantBool := want == 1
	if got != wantBool {
		fatal("permission mismatch kind=%q role=%q action=%d: got %v, want %v", kind, role, a, got, wantBool)
	}
}

func parseInts(line string) []int {
	fields := strings.Fields(line)
	out := make([]int, len(fields))
	for i, f := range fields {
		v, err := strconv.Atoi(f)
		if err != nil {
			fatal("parse int %q: %v", f, err)
		}
		out[i] = v
	}
	return out
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "FAIL verifyoracle: "+format+"\n", args...)
	os.Exit(1)
}

func main() {
	pool := buildKeyPool()
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)

	var state *simState
	permChecks := 0
	traceCount := 0
	stepCount := 0
	stepInTrace := 0
	sawDone := false

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		nums := parseInts(line)
		switch nums[0] {
		case 90:
			if len(nums) != 5 {
				fatal("bad perm line: %v", nums)
			}
			checkPermission(nums[1], nums[2], nums[3], nums[4])
			permChecks++
		case 91:
			if len(nums) != 2 {
				fatal("bad reset line: %v", nums)
			}
			state = newSimState(nums[1])
			traceCount++
			stepInTrace = 0
		case 92:
			if len(nums) != 3 {
				fatal("bad done line: %v", nums)
			}
			if traceCount != nums[1] || stepCount != nums[2] {
				fatal("summary mismatch: got %d traces / %d steps, want %d / %d", traceCount, stepCount, nums[1], nums[2])
			}
			sawDone = true
		default:
			if state == nil || len(nums) != 22 {
				fatal("bad step line (len %d): %v", len(nums), nums)
			}
			state.apply(pool, nums[0], nums[1], nums[2], nums[3], nums[4])
			state.check(stepInTrace, nums[5:])
			stepCount++
			stepInTrace++
		}
	}
	if err := scanner.Err(); err != nil {
		fatal("read stdin: %v", err)
	}
	if !sawDone {
		fatal("truncated trace stream: missing sentinel 92")
	}
	fmt.Printf("PASS verifyoracle: %d permission checks, %d traces, %d transitions (seeds 0..%d with real ML-KEM-768+X25519 crypto)\n",
		permChecks, traceCount, stepCount, fullCryptoMax)
}

namespace Sippy

/-!
# Sippy formal oracle

Executable specification and machine-checked invariants for Sippy's core rules:
1. Conversation roles and permissions (`spec/conversations.md`)
2. Shared settings latest-wins resolution (`spec/lexicon.md`)
3. Post-quantum key discovery, in-space override, rotation and revocation (`spec/group-keys.md`)
4. Per-video membership wrapping ("new videos only") and unread counts (`spec/conversations.md`)
-/

inductive Kind where
  | group | direct
  deriving DecidableEq, Repr

inductive Role where
  | none | owner | member | invited
  deriving DecidableEq, Repr

inductive Action where
  | rename | invite | withdraw | removeOthers | leave
  deriving DecidableEq, Repr

def allowed (k : Kind) (r : Role) (a : Action) : Bool :=
  match a with
  | .rename => k == .group && r == .owner
  | .invite => k == .group && r == .owner
  | .withdraw => r == .owner
  | .removeOthers => k == .group && r == .owner
  | .leave => r == .member

theorem nonmember_denied (k : Kind) (a : Action) :
    allowed k .none a = false := by
  cases a <;> cases k <;> rfl

theorem owner_cannot_leave (k : Kind) :
    allowed k .owner .leave = false := by
  cases k <;> rfl

theorem direct_no_admin (r : Role) :
    allowed .direct r .rename = false ∧
    allowed .direct r .invite = false ∧
    allowed .direct r .removeOthers = false := by
  cases r <;> simp [allowed]

theorem member_only_leaves (k : Kind) (a : Action) :
    allowed k .member a = (a == .leave) := by
  cases a <;> cases k <;> rfl

/-! ## Shared conversation settings (latest-wins) -/

structure SettingsEntry where
  did : Nat
  title : Nat
  daysMask : Nat
  updatedAt : Nat
  valid : Bool
  deriving DecidableEq, Repr

def settingsBetter (a b : SettingsEntry) : Bool :=
  a.updatedAt > b.updatedAt || (a.updatedAt == b.updatedAt && a.did > b.did)

def resolveSettingsStep (best : Option SettingsEntry) (e : SettingsEntry) : Option SettingsEntry :=
  if !e.valid then best
  else match best with
    | none => some e
    | some b => if settingsBetter e b then some e else some b

def resolveSettings (entries : List SettingsEntry) : Option SettingsEntry :=
  entries.foldl resolveSettingsStep none

theorem resolveSettings_foldl_valid (entries : List SettingsEntry) (init : Option SettingsEntry)
    (hinit : ∀ b, init = some b → b.valid = true) :
    ∀ r, entries.foldl resolveSettingsStep init = some r → r.valid = true := by
  induction entries generalizing init with
  | nil =>
    intro r hr
    exact hinit r hr
  | cons e es ih =>
    intro r hr
    apply ih (resolveSettingsStep init e) _ r hr
    intro b hb
    unfold resolveSettingsStep at hb
    cases hv : e.valid with
    | false =>
      simp [hv] at hb
      exact hinit b hb
    | true =>
      simp [hv] at hb
      cases hcur : init with
      | none =>
        simp [hcur] at hb
        subst hb
        exact hv
      | some cur =>
        simp [hcur] at hb
        split at hb
        · cases hb; exact hv
        · cases hb; exact hinit b hcur

theorem resolveSettings_valid (entries : List SettingsEntry) (r : SettingsEntry)
    (h : resolveSettings entries = some r) : r.valid = true :=
  resolveSettings_foldl_valid entries none (fun _ h => by cases h) r h

theorem settingsBetter_irrefl (a : SettingsEntry) : settingsBetter a a = false := by
  simp [settingsBetter]

theorem settingsBetter_asym (a b : SettingsEntry) (h : settingsBetter a b = true) :
    settingsBetter b a = false := by
  simp [settingsBetter] at h ⊢
  omega

theorem resolveSettings_pair_comm (a b : SettingsEntry)
    (hne : a.valid = true → b.valid = true → a.did ≠ b.did) :
    resolveSettings [a, b] = resolveSettings [b, a] := by
  unfold resolveSettings
  simp [List.foldl, resolveSettingsStep]
  cases ha : a.valid <;> cases hb : b.valid <;> simp
  have hd : a.did ≠ b.did := hne ha hb
  by_cases h1 : settingsBetter b a = true
  · have h2 : settingsBetter a b = false := settingsBetter_asym b a h1
    simp [h1, h2]
  · have h1f : settingsBetter b a = false := Bool.eq_false_iff.mpr h1
    simp [settingsBetter] at h1
    have h2 : settingsBetter a b = true := by
      simp [settingsBetter]
      omega
    simp [h1f, h2]

/-! ## PQ key discovery, in-space override, rotation & revocation -/

structure KeyEntry where
  keyId : Nat
  supported : Bool
  revoked : Bool
  createdAt : Nat
  deriving DecidableEq, Repr

def keyActive (k : KeyEntry) : Bool :=
  k.supported && !k.revoked

def keyBetter (a b : KeyEntry) : Bool :=
  a.createdAt > b.createdAt || (a.createdAt == b.createdAt && a.keyId > b.keyId)

def selectKeyStep (best : Option KeyEntry) (k : KeyEntry) : Option KeyEntry :=
  if !keyActive k then best
  else match best with
    | none => some k
    | some b => if keyBetter k b then some k else some b

def newestActiveKey (keys : List KeyEntry) : Option KeyEntry :=
  keys.foldl selectKeyStep none

def selectActiveKey (memberKeys declKeys : List KeyEntry) : Option KeyEntry :=
  match newestActiveKey memberKeys with
  | some k => some k
  | none => newestActiveKey declKeys

theorem newestActiveKey_foldl_active (keys : List KeyEntry) (init : Option KeyEntry)
    (hinit : ∀ b, init = some b → keyActive b = true) :
    ∀ r, keys.foldl selectKeyStep init = some r → keyActive r = true := by
  induction keys generalizing init with
  | nil =>
    intro r hr
    exact hinit r hr
  | cons k ks ih =>
    intro r hr
    apply ih (selectKeyStep init k) _ r hr
    intro b hb
    unfold selectKeyStep at hb
    cases ha : keyActive k with
    | false =>
      simp [ha] at hb
      exact hinit b hb
    | true =>
      simp [ha] at hb
      cases hcur : init with
      | none =>
        simp [hcur] at hb
        subst hb
        exact ha
      | some cur =>
        simp [hcur] at hb
        split at hb
        · cases hb; exact ha
        · cases hb; exact hinit b hcur

theorem newestActiveKey_active (keys : List KeyEntry) (r : KeyEntry)
    (h : newestActiveKey keys = some r) : keyActive r = true :=
  newestActiveKey_foldl_active keys none (fun _ h => by cases h) r h

theorem selectActiveKey_never_revoked_or_unsupported (mk decl : List KeyEntry) (r : KeyEntry)
    (h : selectActiveKey mk decl = some r) :
    r.supported = true ∧ r.revoked = false := by
  unfold selectActiveKey at h
  cases hmk : newestActiveKey mk with
  | some k =>
    simp [hmk] at h
    subst h
    have ha := newestActiveKey_active mk k hmk
    simp [keyActive] at ha
    exact ha
  | none =>
    simp [hmk] at h
    have ha := newestActiveKey_active decl r h
    simp [keyActive] at ha
    exact ha

theorem selectActiveKey_prefers_memberKey (mk decl : List KeyEntry) (k : KeyEntry)
    (hmk : newestActiveKey mk = some k) :
    selectActiveKey mk decl = some k := by
  simp [selectActiveKey, hmk]

/-! ## Conversation + PQ Wrapping + Unread State Machine -/

def numUsers : Nat := 4
def allUsers : List Nat := [0, 1, 2, 3]

structure PostedVideo where
  id : Nat
  author : Nat
  createdAt : Nat
  recipients : List (Nat × Nat) -- (did, keyId) wrapped at post time
  deriving DecidableEq, Repr

structure State where
  isMember : Nat → Bool := fun u => u == 0
  declKeys : Nat → List KeyEntry := fun _ => []
  memberKeys : Nat → List KeyEntry := fun _ => []
  keyring : Nat → List Nat := fun _ => [] -- retained private keyIds per user
  settings : Nat → Option SettingsEntry := fun _ => none
  videos : List PostedVideo := []
  lastSeen : Nat → Option Nat := fun _ => none
  nextKeyId : Nat := 1
  nextVideoId : Nat := 1

def updateFn {α : Type} (f : Nat → α) (u : Nat) (v : α) : Nat → α :=
  fun x => if x == u then v else f x

def currentMembers (s : State) : List Nat :=
  allUsers.filter s.isMember

def activeKeyOf (s : State) (u : Nat) : Option KeyEntry :=
  selectActiveKey (s.memberKeys u) (s.declKeys u)

def canDecrypt (s : State) (u : Nat) (v : PostedVideo) : Bool :=
  s.isMember u &&
    v.recipients.any (fun (did, kid) => did == u && (s.keyring u).contains kid)

def readableCount (s : State) (u : Nat) : Nat :=
  (s.videos.filter (fun v => s.isMember v.author && canDecrypt s u v)).length

def unreadCount (s : State) (viewer : Nat) : Nat :=
  (s.videos.filter fun v =>
    v.author != viewer &&
    s.isMember v.author &&
    match s.lastSeen viewer with
    | none => true
    | some seenAt => v.createdAt > seenAt).length

def effectiveSettings (s : State) : Option SettingsEntry :=
  let entries := allUsers.filterMap fun u =>
    if s.isMember u then s.settings u else none
  resolveSettings entries

inductive Event where
  | addMember (u : Nat)
  | removeMember (u : Nat)
  | publishDeclKey (u : Nat) (supported : Bool) (t : Nat)
  | revokeDeclKey (u : Nat)
  | publishMemberKey (u : Nat) (supported : Bool) (t : Nat)
  | revokeMemberKey (u : Nat)
  | writeSettings (u : Nat) (title : Nat) (daysMask : Nat) (t : Nat) (valid : Bool)
  | postVideo (author : Nat) (t : Nat)
  | markRead (viewer : Nat) (t : Nat)
  deriving DecidableEq, Repr

def revokeNewest (ks : List KeyEntry) : List KeyEntry :=
  match ks with
  | [] => []
  | k :: rest => { k with revoked := true } :: rest

def wrapRecipients (s : State) : List (Nat × Nat) :=
  (currentMembers s).filterMap fun u =>
    match activeKeyOf s u with
    | some k => some (u, k.keyId)
    | none => none

def step (s : State) (ev : Event) : State :=
  match ev with
  | .addMember u =>
    if u < numUsers then { s with isMember := updateFn s.isMember u true } else s
  | .removeMember u =>
    if u > 0 && u < numUsers then { s with isMember := updateFn s.isMember u false } else s
  | .publishDeclKey u sup t =>
    if u < numUsers then
      let kid := s.nextKeyId
      let entry : KeyEntry := ⟨kid, sup, false, t⟩
      let kr := if sup then kid :: s.keyring u else s.keyring u
      { s with
        declKeys := updateFn s.declKeys u (entry :: s.declKeys u)
        keyring := updateFn s.keyring u kr
        nextKeyId := kid + 1 }
    else s
  | .revokeDeclKey u =>
    if u < numUsers then
      { s with declKeys := updateFn s.declKeys u (revokeNewest (s.declKeys u)) }
    else s
  | .publishMemberKey u sup t =>
    if u < numUsers then
      let kid := s.nextKeyId
      let entry : KeyEntry := ⟨kid, sup, false, t⟩
      let kr := if sup then kid :: s.keyring u else s.keyring u
      { s with
        memberKeys := updateFn s.memberKeys u (entry :: s.memberKeys u)
        keyring := updateFn s.keyring u kr
        nextKeyId := kid + 1 }
    else s
  | .revokeMemberKey u =>
    if u < numUsers then
      { s with memberKeys := updateFn s.memberKeys u (revokeNewest (s.memberKeys u)) }
    else s
  | .writeSettings u title daysMask t valid =>
    if u < numUsers then
      let e : SettingsEntry := ⟨u, title, daysMask, t, valid⟩
      { s with settings := updateFn s.settings u (some e) }
    else s
  | .postVideo author t =>
    if author < numUsers && s.isMember author then
      let vid : PostedVideo := ⟨s.nextVideoId, author, t, wrapRecipients s⟩
      { s with videos := vid :: s.videos, nextVideoId := s.nextVideoId + 1 }
    else s
  | .markRead viewer t =>
    if viewer < numUsers then
      { s with lastSeen := updateFn s.lastSeen viewer (some t) }
    else s

/-! ### Security & Product Invariants -/

theorem wrapRecipients_only_current_members (s : State) (u kid : Nat)
    (h : (u, kid) ∈ wrapRecipients s) : s.isMember u = true := by
  unfold wrapRecipients currentMembers at h
  rw [List.mem_filterMap] at h
  rcases h with ⟨x, hx, hmatch⟩
  rw [List.mem_filter] at hx
  cases hact : activeKeyOf s x with
  | none => simp [hact] at hmatch
  | some k =>
    simp [hact] at hmatch
    rcases hmatch with ⟨rfl, _⟩
    exact hx.2

theorem removed_member_excluded_from_future_video (s : State) (u author t kid : Nat)
    (hu : u > 0 ∧ u < numUsers) (hauth : author < numUsers) :
    let s1 := step s (.removeMember u)
    let s2 := step s1 (.postVideo author t)
    ∀ v, v ∈ s2.videos → v ∉ s1.videos → (u, kid) ∉ v.recipients := by
  intro s1 s2 v hv hnot hmem
  have hrm : s1.isMember u = false := by
    simp [s1, step, hu.1, hu.2, updateFn]
  simp only [s2, step, hauth] at hv
  split at hv
  · simp only [List.mem_cons] at hv
    rcases hv with rfl | hold
    · have hm := wrapRecipients_only_current_members s1 u kid hmem
      rw [hrm] at hm
      cases hm
    · exact hnot hold
  · exact hnot hv

theorem rotation_preserves_past_readability (s : State) (u t : Nat) (v : PostedVideo)
    (hu : u < numUsers) (hdec : canDecrypt s u v = true) :
    canDecrypt (step s (.publishDeclKey u true t)) u v = true := by
  simp only [canDecrypt, Bool.and_eq_true, List.any_eq_true] at hdec ⊢
  rcases hdec with ⟨hmem, ⟨⟨did, kid⟩, hrec, hpair⟩⟩
  simp only [beq_iff_eq] at hpair
  rcases hpair with ⟨rfl, hkr⟩
  have hmemKey : kid ∈ s.keyring did := List.contains_iff_mem.mp hkr
  refine ⟨?_, ⟨(did, kid), hrec, ?_⟩⟩
  · simp [step, hu, hmem]
  · simp [step, hu, updateFn, hmemKey]

theorem revoke_public_preserves_past_readability (s : State) (u : Nat) (v : PostedVideo)
    (hu : u < numUsers) (hdec : canDecrypt s u v = true) :
    canDecrypt (step s (.revokeDeclKey u)) u v = true := by
  simpa [canDecrypt, step, hu] using hdec

end Sippy

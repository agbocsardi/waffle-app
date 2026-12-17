import Sippy
open Sippy

def decodeKind : Nat → Kind
  | 0 => .group
  | _ => .direct

def decodeRole : Nat → Role
  | 0 => .none
  | 1 => .owner
  | 2 => .member
  | _ => .invited

def decodeAction : Nat → Action
  | 0 => .rename
  | 1 => .invite
  | 2 => .withdraw
  | 3 => .removeOthers
  | _ => .leave

def decodeEvent (op u a1 a2 t : Nat) : Event :=
  match op with
  | 0 => .addMember u
  | 1 => .removeMember u
  | 2 => .publishDeclKey u (a1 == 1) t
  | 3 => .revokeDeclKey u
  | 4 => .publishMemberKey u (a1 == 1) t
  | 5 => .revokeMemberKey u
  | 6 => .writeSettings u a1 a2 t (a2 != 0)
  | 7 => .postVideo u t
  | _ => .markRead u t

def encodeState (s : State) : List Nat :=
  let eff := match effectiveSettings s with
    | none => [0, 0, 0, 0, 0]
    | some e => [1, e.did, e.title, e.daysMask, e.updatedAt]
  let act := allUsers.map fun u =>
    match activeKeyOf s u with
    | none => 0
    | some k => k.keyId
  let rd := allUsers.map (readableCount s)
  let un := allUsers.map (unreadCount s)
  eff ++ act ++ rd ++ un

def emitLine (xs : List Nat) : IO Unit :=
  IO.println (String.intercalate " " (xs.map toString))

def emitStep (s : State) (op u a1 a2 t : Nat) : IO State := do
  let next := step s (decodeEvent op u a1 a2 t)
  emitLine ([op, u, a1, a2, t] ++ encodeState next)
  return next

def lcg (r : Nat) : Nat := (1664525 * r + 1013904223) % 4294967296

def main (args : List String) : IO Unit := do
  let base := ((args.headD "0").toNat?).getD 0

  -- 1. Exhaustive permission matrix: 2 kinds × 4 roles × 5 actions = 40 checks.
  for k in [:2] do
    for r in [:4] do
      for a in [:5] do
        let ok := allowed (decodeKind k) (decodeRole r) (decodeAction a)
        emitLine [90, k, r, a, ok.toNat]

  -- 2. Handcrafted edge-case trace (seed 0):
  --    tinfoil-hat memberKey override, key rotation + revocation preserving old video
  --    decryption, late joiner excluded from past videos, removed member excluded from
  --    future videos & unread, and settings timestamp tie-break + invalid write ignored.
  emitLine [91, 0]
  let mut s : State := {}
  let mut totalSteps : Nat := 0
  let scripted : List (Nat × Nat × Nat × Nat × Nat) := [
    (2, 0, 1, 0, 10), -- alice publishes decl key #1
    (0, 1, 0, 0, 11), -- bob joins
    (2, 1, 1, 0, 12), -- bob publishes decl key #2
    (7, 0, 0, 0, 15), -- alice posts video #1 (wrapped to alice#1, bob#2)
    (2, 1, 1, 0, 20), -- bob rotates decl key -> #3
    (3, 1, 0, 0, 21), -- bob revokes newest decl key (#3), falls back to #2
    (4, 1, 1, 0, 22), -- bob publishes in-space memberKey #4 (overrides decl)
    (0, 2, 0, 0, 23), -- charlie joins LATE (cannot read video #1)
    (4, 2, 1, 0, 24), -- charlie (tinfoil hat) publishes memberKey #5 only
    (7, 1, 0, 0, 25), -- bob posts video #2 (wrapped to alice#1, bob#4, charlie#5)
    (6, 0, 1, 8, 30), -- alice writes settings (title=1, Wed, t=30)
    (6, 1, 2, 9, 30), -- bob ties at t=30 -> higher DID wins!
    (6, 2, 3, 0, 99), -- charlie writes invalid settings (daysMask=0) -> ignored!
    (8, 2, 0, 0, 25), -- charlie marks read at t=25 (exact same second -> 0 unread)
    (1, 2, 0, 0, 35), -- charlie removed
    (7, 0, 0, 0, 40)  -- alice posts video #3 (charlie excluded!)
  ]
  for (op, u, a1, a2, t) in scripted do
    s ← emitStep s op u a1 a2 t
    totalSteps := totalSteps + 1

  -- 3. Seeded differential fuzzer: 1,000 random traces × 30 steps = 30,000 transitions.
  let numTraces : Nat := 1000
  for seed in [1 : numTraces + 1] do
    emitLine [91, seed]
    s := {}
    let mut r := lcg (seed + base * 7919)
    for n in [:30] do
      r := lcg r
      let op := #[0, 0, 1, 2, 2, 3, 4, 4, 5, 6, 6, 7, 7, 7, 8][r / 256 % 15]!
      r := lcg r
      let u := r / 256 % numUsers
      r := lcg r
      let x := r / 256
      let a1 :=
        if op == 2 || op == 4 then (if x % 5 == 0 then 0 else 1) -- 20% unsupported alg
        else x % 8
      r := lcg r
      let y := r / 256
      let a2 := if op == 6 then (if y % 6 == 0 then 0 else 1 + y % 127) else 0
      r := lcg r
      let z := r / 256
      let t := if z % 4 == 0 then 10 + (z / 4) % 5 else 10 + n
      s ← emitStep s op u a1 a2 t
      totalSteps := totalSteps + 1

  emitLine [92, numTraces + 1, totalSteps]

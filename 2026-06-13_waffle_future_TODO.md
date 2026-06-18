# Waffle App — Continuation Plan

Picked up from the polish pass on 2026-06-13. Current state: backups, human-readable invites, auth flow, member list, video deletion, and copy-invite-code are all in.

## Next Up (high value, doable next session)

1. **Lazy-load videos / thumbnails**
   - Only load the first video automatically; others get a poster/tap-to-play.
   - Helps mobile data and scroll performance when a group has many waffles.

2. **Manual refresh + pull-to-refresh**
   - Add a refresh button on the conversation detail.
   - Consider pull-to-refresh for the home list and detail feed.
   - [x] DONE (2026-06-18): pull-to-refresh + a Refresh button on both home and conversation views, sharing one `refresh()`.

3. **"New" indicators for unwatched videos**
   - Track last-seen timestamp per user/conversation.
   - Show a dot or "New" label on videos uploaded after that time.
   - [x] DONE (2026-06-18)

4. **Invite code rotation**
   - Add `POST /api/conversations/{id}/rotate-invite` (owner only).
   - Update the displayed code and invalidate old invite links.

5. **Rate-limit join attempts**
   - Protect against brute-force guessing of invite codes.
   - Per-IP or global bucket for `/api/conversations/join`.

## Medium-term polish

6. **Leave / rename group**
   - Allow a user to leave a conversation.
   - Allow the creator to rename the group.

7. **Remove members**
   - Creator can remove a member from the group.

8. **Video duration and better metadata**
   - Extract duration during transcoding or upload.
   - Show it in the feed alongside uploader/time.

9. **Owner / admin role**
   - Add `role` to members table (`owner`, `member`).
   - Restrict rotate-invite, rename, remove-member to owner.

10. **Push notifications (PWA)**
    - Notify members when a new waffle is uploaded.
    - Requires service worker push subscription and a backend trigger.

## Dev / ops

11. **Add Quadlet example**
    - We have systemd units; add a Podman Quadlet variant for rootless container deployment.

12. **Health endpoint**
    - Add `GET /api/health` for monitoring: DB reachable, videos dir writable.

13. **Frontend tests**
    - Add basic JS unit tests or Rodney-based E2E smoke tests.

14. **Fixture improvements**
    - Add a script to seed a dev database with users, groups, and videos for quick UI testing.

---

When resuming, run `go test ./...` and check Rodney screenshots on `390x844` before committing.

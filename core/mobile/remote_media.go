package mobile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

// Int64List is a gomobile-friendly list of int64 values.
type Int64List struct {
	items []int64
}

// NewInt64List makes an empty list.
func NewInt64List() *Int64List {
	return &Int64List{}
}

func (l *Int64List) add(v int64) {
	l.items = append(l.items, v)
}

// Len reports how many values the list holds.
func (l *Int64List) Len() int {
	if l == nil {
		return 0
	}
	return len(l.items)
}

// Get returns the value at i, or 0 when i is out of range.
func (l *Int64List) Get(i int) int64 {
	if l == nil || i < 0 || i >= len(l.items) {
		return 0
	}
	return l.items[i]
}

// NextReminders returns up to count upcoming due-day local midnights for the
// cached conversations, strictly after nowMs, as unix milliseconds. The list
// is never nil on success; an invalid time zone returns an error.
func (c *WaffleClient) NextReminders(nowMs int64, tz string, count int) (*Int64List, error) {
	loc, err := loadLocation(tz)
	if err != nil {
		return nil, err
	}
	view := c.snapshotView()
	now := time.UnixMilli(nowMs)
	out := NewInt64List()
	for _, t := range waffle.NextReminders(view.dayConversations(), now, loc, count) {
		out.add(t.UnixMilli())
	}
	return out, nil
}

// latestLocallySeenAt finds the newest CreatedAt among locally seen videos of
// conversationID.
func (c *WaffleClient) latestLocallySeenAt(conversationID string) (time.Time, bool) {
	view := c.snapshotView()
	var latest time.Time
	found := false
	for _, i := range view.byConversation[conversationID] {
		video := view.snap.Videos[i]
		if !c.store.Seen(video.ID) {
			continue
		}
		if !found || video.CreatedAt.After(latest) {
			latest = video.CreatedAt
			found = true
		}
	}
	return latest, found
}

// PushReadState computes the viewer's latest locally seen video time for
// conversationID under the session lock and pushes it monotonically to their
// personal-space readState sidecar (never regressing a newer pushed cursor).
func (c *WaffleClient) PushReadState(conversationID string) error {
	if c == nil || c.remote == nil || c.store == nil {
		return errors.New("mobile: client has no signed-in session")
	}
	if canonical, ok := waffle.CanonicalConversationSpace(conversationID); ok {
		conversationID = canonical
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	return c.runOp(ctx, func(r *remoteClient) error {
		latest, ok := c.latestLocallySeenAt(conversationID)
		if !ok {
			return nil
		}
		if prev, hasPrev := r.lastPushedReadState[conversationID]; hasPrev && !latest.After(prev) {
			return nil
		}
		if err := r.engine(nil).PushReadState(ctx, r.account, conversationID, "", latest); err != nil {
			return err
		}
		r.lastPushedReadState[conversationID] = latest
		return nil
	})
}

// MarkSeenAndSync records waffles as watched locally first, then pushes the
// conversation readState cursor for each affected conversation when signed in.
// A local write failure is returned directly; a remote push failure is
// returned after the local state has already been saved.
func (c *WaffleClient) MarkSeenAndSync(ids *StringList) error {
	if c == nil || c.store == nil || ids == nil || ids.Len() == 0 {
		return nil
	}
	if err := c.MarkSeen(ids); err != nil {
		return err
	}
	if c.remote == nil {
		return nil
	}
	view := c.snapshotView()
	seen := make(map[string]struct{})
	var conversations []string
	for i := 0; i < ids.Len(); i++ {
		idx, ok := view.videos[ids.Get(i)]
		if !ok {
			continue
		}
		convID := view.snap.Videos[idx].ConversationID
		if convID == "" {
			continue
		}
		if _, ok := seen[convID]; ok {
			continue
		}
		seen[convID] = struct{}{}
		conversations = append(conversations, convID)
	}
	var errs []error
	for _, convID := range conversations {
		if err := c.PushReadState(convID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// OpenRemoteMedia fetches and opens one encrypted waffle from the network: it
// reads the video record, fetches and caches the key envelope, unwraps the
// per-video CEK with the attached keyring, and returns a MediaSource whose
// missing init/segment/metadata blobs are downloaded and verified on demand.
func (c *WaffleClient) OpenRemoteMedia(waffleID string) (*MediaSource, error) {
	if c == nil || c.remote == nil || c.store == nil {
		return nil, errors.New("mobile: client has no signed-in session")
	}
	keyring := c.remote.currentKeyring()
	if keyring == nil {
		return nil, errors.New("mobile: OpenRemoteMedia needs an attached keyring")
	}
	space, authorDID, rkey, ok := waffle.ParseVideoID(waffleID)
	if !ok {
		return nil, fmt.Errorf("mobile: invalid waffle ID %q", waffleID)
	}
	if c.cacheDir == "" {
		return nil, errors.New("mobile: OpenRemoteMedia needs a cache directory")
	}
	blobDir := filepath.Join(c.cacheDir, "blobs")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		return nil, fmt.Errorf("mobile: create blob cache: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	var record waffle.VideoRecord
	var viewerDID string
	err := c.runOp(ctx, func(r *remoteClient) error {
		viewerDID = r.account.DID
		var err error
		record, err = r.engine(nil).FetchVideoRecord(ctx, r.account, space, authorDID, rkey)
		return err
	})
	if err != nil {
		return nil, err
	}
	if record.Media.Kind != waffle.MediaKindEncrypted {
		return nil, fmt.Errorf("mobile: media is %s, not encrypted", record.Media.Kind)
	}
	if !record.Media.Playable() {
		return nil, fmt.Errorf("mobile: media scheme %q is not playable", record.Media.Scheme)
	}
	if record.Media.Key == nil || record.Media.Key.Kind != waffle.MediaKeyKindRecipientEnvelope {
		return nil, errors.New("mobile: video record has no supported PQ key envelope")
	}

	envRef := record.Media.Key.Envelope
	cached := &MediaSource{blobDir: blobDir}
	envBytes, err := cached.readBlob(envRef)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("mobile: read key envelope: %w", err)
		}
		fetchCtx, fetchCancel := context.WithTimeout(context.Background(), opTimeout)
		defer fetchCancel()
		if err := c.runOp(fetchCtx, func(r *remoteClient) error {
			var err error
			envBytes, err = r.engine(nil).DownloadVerifiedBlob(fetchCtx, r.account, space, authorDID, envRef)
			return err
		}); err != nil {
			return nil, fmt.Errorf("mobile: fetch key envelope: %w", err)
		}
		if err := waffle.VerifyBlob(envRef, envBytes); err != nil {
			return nil, fmt.Errorf("%w: %s", err, envRef.Ref.Link)
		}
		if err := writeBlobAtomic(blobDir, envRef.Ref.Link, envBytes); err != nil {
			return nil, fmt.Errorf("mobile: cache key envelope: %w", err)
		}
	}

	cek, err := keyring.UnwrapVideoKey(space, authorDID, rkey, viewerDID, envBytes)
	if err != nil {
		return nil, err
	}

	fetcher := func(ref spaces.BlobRef) ([]byte, error) {
		fetchCtx, fetchCancel := context.WithTimeout(context.Background(), opTimeout)
		defer fetchCancel()
		var data []byte
		err := c.runOp(fetchCtx, func(r *remoteClient) error {
			var err error
			data, err = r.engine(nil).DownloadVerifiedBlob(fetchCtx, r.account, space, authorDID, ref)
			return err
		})
		if err != nil {
			return nil, err
		}
		return data, nil
	}
	return newMediaSource(record, blobDir, cek, fetcher)
}

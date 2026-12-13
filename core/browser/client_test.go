package browser

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/agbocsardi/waffle-app/core/atproto/oauth"
	"github.com/agbocsardi/waffle-app/core/waffle"
)

func TestPendingBoundToTabAndOrigin(t *testing.T) {
	c, err := New("https://free.example")
	if err != nil {
		t.Fatal(err)
	}
	p := Pending{State: "one", Expires: time.Now().Add(time.Minute), Login: oauth.StoredState{RedirectURI: "https://free.example/oauth/callback", ClientID: "https://free.example/oauth/client-metadata.json"}}
	for _, cb := range []string{"https://other.example/oauth/callback?state=one&code=a", "https://free.example/oauth/callback?state=two&code=a", "https://free.example/oauth/callback?state=one&code=a&code=b"} {
		if _, err := c.Complete(context.Background(), p, cb); !errors.Is(err, oauth.ErrInvalidInput) && !errors.Is(err, oauth.ErrMixUp) {
			t.Fatalf("bad callback reached exchange: %v", err)
		}
	}
	p.Expires = time.Time{}
	if _, err := c.Complete(context.Background(), p, "https://free.example/oauth/callback?state=one&code=a"); !errors.Is(err, oauth.ErrInvalidInput) {
		t.Fatal(err)
	}
	for _, origin := range []string{"http://free.example", "https://free.example:123", "https://free.example/path", "http://localhost:3000"} {
		if _, err := New(origin); err == nil {
			t.Fatal(origin)
		}
	}
}

func TestUploadReceipt(t *testing.T) {
	s, _ := waffle.NewSealer([]int64{22})
	s.Add(-1, []byte("init"))
	s.Add(0, []byte("segment"))
	r, _, _ := s.Finish()
	ref := r.Media.Init
	if err := checkReceipt(ref, ref); err != nil {
		t.Fatal(err)
	}
	if err := checkReceipt(ref, r.Media.Segments[0].Blob); err == nil {
		t.Fatal("unrelated receipt accepted")
	}
	ref.MimeType = "video/mp4"
	if err := checkReceipt(r.Media.Init, ref); err == nil {
		t.Fatal("wrong mime accepted")
	}
}

func TestRecordKey(t *testing.T) {
	if got := recordKey(1, 1); got != "2222222222323" {
		t.Fatal(got)
	}
	if recordKey(1, 1023) >= recordKey(2, 0) {
		t.Fatal("not chronological")
	}
}

func TestVerifiedDownload(t *testing.T) {
	s, _ := waffle.NewSealer([]int64{1000})
	init, _ := s.Add(-1, []byte("init"))
	s.Add(0, []byte("video"))
	r, key, _ := s.Finish()
	for _, offline := range []bool{false, true} {
		want := []byte("init")
		if offline {
			want = init
		}
		got, err := verifiedDownload(r, key, -1, init, offline)
		if err != nil || string(got) != string(want) {
			t.Fatalf("offline=%v, got %x, err %v", offline, got, err)
		}
		wrong := append([]byte(nil), key...)
		wrong[0] ^= 1
		if data, err := verifiedDownload(r, wrong, -1, init, offline); err == nil || data != nil {
			t.Fatal("returned unauthenticated data")
		}
	}
}

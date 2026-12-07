package waffle

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"testing/iotest"
)

func TestNewGroupHandle(t *testing.T) {
	// Bytes below the alphabet length map straight onto it, so the handle is
	// predictable for a fixed reader.
	handle, err := NewGroupHandle(bytes.NewReader([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}), ".groups.example")
	if err != nil {
		t.Fatalf("NewGroupHandle: %v", err)
	}
	// The generated part is the prefix plus GroupHandleLength characters, and
	// the caller's domain is appended unchanged.
	if want := "wfabcdefghij.groups.example"; handle != want {
		t.Fatalf("handle = %q, want %q", handle, want)
	}

	// Bytes beyond the alphabet length wrap around, never out of range.
	wide := make([]byte, GroupHandleLength)
	for i := range wide {
		wide[i] = byte(255 - i)
	}
	handle, err = NewGroupHandle(bytes.NewReader(wide), ".groups.example")
	if err != nil {
		t.Fatalf("NewGroupHandle: %v", err)
	}
	generated := strings.TrimPrefix(strings.TrimSuffix(handle, ".groups.example"), GroupHandlePrefix)
	if len(generated) != GroupHandleLength {
		t.Fatalf("generated part = %q, want %d characters", generated, GroupHandleLength)
	}
	for _, r := range generated {
		if !strings.ContainsRune(groupHandleAlphabet, r) {
			t.Fatalf("handle %q carries %q outside the alphabet", handle, r)
		}
	}
}

func TestNewGroupHandleRandomnessError(t *testing.T) {
	if _, err := NewGroupHandle(iotest.ErrReader(errors.New("no randomness")), ".groups.example"); err == nil {
		t.Fatal("NewGroupHandle ignored a failing random source")
	}
}

func TestRandomGroupHandle(t *testing.T) {
	handle, err := RandomGroupHandle(".groups.example")
	if err != nil {
		t.Fatalf("RandomGroupHandle: %v", err)
	}
	generated, ok := strings.CutSuffix(handle, ".groups.example")
	if !ok {
		t.Fatalf("handle = %q, want the domain suffix", handle)
	}
	generated, ok = strings.CutPrefix(generated, GroupHandlePrefix)
	if !ok || len(generated) != GroupHandleLength {
		t.Fatalf("handle = %q, want the prefix and %d generated characters", handle, GroupHandleLength)
	}
}

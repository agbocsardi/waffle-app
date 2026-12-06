package blobcache

import (
	"bytes"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"strings"
	"testing"
)

const (
	// Raw CIDv1 for the empty input.
	emptyCID = "bafkreihdwdcefgh4dqkjv67uzcmw7ojee6xedzdetojuzjevtenxquvyku"
	// Raw CIDv1 for the 64 KiB spike MP4 (ftypmp42 header + 'A' padding).
	spikeCID = "bafkreieefsekxj2tfugl5o6uhlpizzi6sozvvctewxcore5zrfziojtmta"
)

// spikeMP4 mirrors the 64 KiB MP4 used for the upload spike.
func spikeMP4() []byte {
	b := append([]byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), bytes.Repeat([]byte("A"), 65512)...)
	return b
}

func TestCIDForRawEmptyInput(t *testing.T) {
	cid, err := CIDForRaw(bytes.NewReader(nil))
	if err != nil {
		t.Fatalf("CIDForRaw: %v", err)
	}
	if cid != emptyCID {
		t.Fatalf("empty CID = %q, want %q", cid, emptyCID)
	}
	if len(cid) != rawCIDChars {
		t.Fatalf("CID length = %d, want %d", len(cid), rawCIDChars)
	}
}

func TestCIDForRawSpikeMP4(t *testing.T) {
	in := spikeMP4()
	if len(in) != 65536 {
		t.Fatalf("spike length = %d, want 65536", len(in))
	}
	cid, err := CIDForRaw(bytes.NewReader(in))
	if err != nil {
		t.Fatalf("CIDForRaw: %v", err)
	}
	if cid != spikeCID {
		t.Fatalf("spike CID = %q, want %q", cid, spikeCID)
	}
	if len(cid) != rawCIDChars {
		t.Fatalf("CID length = %d, want %d", len(cid), rawCIDChars)
	}
	if err := validateCID(cid); err != nil {
		t.Fatalf("validateCID(%q) = %v, want nil", cid, err)
	}
}

func TestCIDForRawMatchesManualConstruction(t *testing.T) {
	in := []byte("waffle-app blob")
	cid, err := CIDForRaw(bytes.NewReader(in))
	if err != nil {
		t.Fatalf("CIDForRaw: %v", err)
	}
	sum := sha256.Sum256(in)
	raw := append([]byte{cidVersion, rawCodec, sha256Codec, sha256Len}, sum[:]...)
	want := "b" + base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding).EncodeToString(raw)
	if cid != want {
		t.Fatalf("CID = %q, want %q", cid, want)
	}
}

func TestCIDForRawReaderError(t *testing.T) {
	if _, err := CIDForRaw(errReader{}); !errors.Is(err, errBoom) {
		t.Fatalf("CIDForRaw error = %v, want %v", err, errBoom)
	}
}

var errBoom = errors.New("boom")

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errBoom }

func TestValidateCIDAcceptsCanonical(t *testing.T) {
	for _, cid := range []string{emptyCID, spikeCID} {
		if err := validateCID(cid); err != nil {
			t.Errorf("validateCID(%q) = %v, want nil", cid, err)
		}
	}
}

func TestValidateCIDRejectsNonCanonical(t *testing.T) {
	encode := func(b []byte) string {
		return "b" + base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding).EncodeToString(b)
	}
	dagCBOR := make([]byte, rawCIDLength)
	dagCBOR[0], dagCBOR[1], dagCBOR[2], dagCBOR[3] = cidVersion, 0x71, sha256Codec, sha256Len
	wrongVersion := make([]byte, rawCIDLength)
	wrongVersion[0], wrongVersion[1], wrongVersion[2], wrongVersion[3] = 0x02, rawCodec, sha256Codec, sha256Len
	blake := make([]byte, rawCIDLength)
	blake[0], blake[1], blake[2], blake[3] = cidVersion, rawCodec, 0xb2, sha256Len

	cases := []struct {
		name string
		cid  string
	}{
		{"empty", ""},
		{"path traversal", emptyCID[:20] + "/../" + emptyCID[24:]},
		{"traversal prefix", "../" + emptyCID[3:]},
		{"dotdot file name", strings.Repeat(".", 59)},
		{"uppercase", strings.ToUpper(emptyCID)},
		{"uppercase prefix", "B" + emptyCID[1:]},
		{"wrong codec dag-cbor", encode(dagCBOR)},
		{"wrong version", encode(wrongVersion)},
		{"wrong hash function", encode(blake)},
		{"too short", emptyCID[:58]},
		{"too long", emptyCID + "a"},
		{"padding", "b" + base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").EncodeToString([]byte(emptyCID[1:]))},
		{"non-canonical tail bits v", emptyCID[:58] + "v"},
		{"non-canonical tail bits w", emptyCID[:58] + "w"},
		{"non-canonical tail bits x", emptyCID[:58] + "x"},
		{"no multibase prefix", emptyCID[1:]},
		{"cidv0", "QmYwAPJzv5CZsnA625s3Xf2nemtYgPpHdWEz79ojWnPbdG"},
		{"nul byte", emptyCID[:58] + "\x00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateCID(tc.cid); !errors.Is(err, ErrInvalidCID) {
				t.Fatalf("validateCID(%q) = %v, want ErrInvalidCID", tc.cid, err)
			}
		})
	}
}

func TestEncodeRawCIDRoundTrip(t *testing.T) {
	for _, digest := range [][]byte{
		make([]byte, sha256.Size),
		bytes.Repeat([]byte{0xff}, sha256.Size),
	} {
		cid := encodeRawCID(digest)
		if len(cid) != rawCIDChars {
			t.Fatalf("len = %d, want %d", len(cid), rawCIDChars)
		}
		if err := validateCID(cid); err != nil {
			t.Fatalf("validateCID(%q) = %v, want nil", cid, err)
		}
		decoded, err := base32Lower.DecodeString(cid[1:])
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if !bytes.Equal(decoded[4:], digest) {
			t.Fatalf("digest round trip mismatch: %x != %x", decoded[4:], digest)
		}
	}
}

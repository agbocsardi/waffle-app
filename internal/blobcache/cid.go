package blobcache

import (
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"io"
)

// ErrInvalidCID is returned when a CID is not a canonical raw CIDv1 string.
var ErrInvalidCID = errors.New("invalid cid")

// raw CIDv1 layout: <version 0x01><raw codec 0x55><sha2-256 0x12><len 0x20><digest ...>
const (
	cidVersion   = 0x01
	rawCodec     = 0x55
	sha256Codec  = 0x12
	sha256Len    = 0x20
	rawCIDLength = 36
	rawCIDChars  = 59 // len("b") + base32(len 36 bytes) without padding
)

// base32Lower is RFC 4648 base32 (lowercase, no padding), the multibase 'b'
// alphabet.
var base32Lower = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// CIDForRaw streams r through SHA-256 and returns the raw CIDv1 for the
// content, e.g. "bafkrei...".
func CIDForRaw(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return encodeRawCID(h.Sum(nil)), nil
}

// encodeRawCID turns a 32-byte SHA-256 digest into the canonical raw CIDv1
// string form.
func encodeRawCID(digest []byte) string {
	buf := make([]byte, rawCIDLength)
	buf[0] = cidVersion
	buf[1] = rawCodec
	buf[2] = sha256Codec
	buf[3] = sha256Len
	copy(buf[4:], digest)
	return "b" + base32Lower.EncodeToString(buf)
}

// validateCID accepts only canonical raw CIDv1 strings: exactly 59 lowercase
// base32 characters prefixed with 'b', with the raw+sha2-256 multihash prefix,
// and whose 36 decoded bytes re-encode to the input (rejecting non-canonical
// trailing bits, padding, uppercase, traversal characters and wrong codecs).
func validateCID(cid string) error {
	if len(cid) != rawCIDChars || cid[0] != 'b' {
		return ErrInvalidCID
	}
	decoded, err := base32Lower.DecodeString(cid[1:])
	if err != nil || len(decoded) != rawCIDLength {
		return ErrInvalidCID
	}
	if decoded[0] != cidVersion || decoded[1] != rawCodec || decoded[2] != sha256Codec || decoded[3] != sha256Len {
		return ErrInvalidCID
	}
	if "b"+base32Lower.EncodeToString(decoded) != cid {
		return ErrInvalidCID
	}
	return nil
}

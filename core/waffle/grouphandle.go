package waffle

import (
	"crypto/rand"
	"io"
)

const (
	// GroupHandleLength is the number of random characters in a group handle.
	GroupHandleLength = 10
	// GroupHandlePrefix marks a group handle as created by Waffle.
	GroupHandlePrefix = "wf"
)

// groupHandleAlphabet is the lowercase base32 set group handles use. Its length
// divides 256, so picking a character by byte modulo the length is unbiased.
const groupHandleAlphabet = "abcdefghijklmnopqrstuvwxyz234567"

// NewGroupHandle returns a group handle like "wfabc234567.groups.example",
// reading GroupHandleLength random bytes from random (crypto/rand.Reader in
// production). domain must include its leading dot.
func NewGroupHandle(random io.Reader, domain string) (string, error) {
	var buf [GroupHandleLength]byte
	if _, err := io.ReadFull(random, buf[:]); err != nil {
		return "", err
	}

	handle := make([]byte, 0, len(GroupHandlePrefix)+len(buf)+len(domain))
	handle = append(handle, GroupHandlePrefix...)
	for _, b := range buf {
		handle = append(handle, groupHandleAlphabet[int(b)%len(groupHandleAlphabet)])
	}
	return string(handle) + domain, nil
}

// RandomGroupHandle is NewGroupHandle with the system's cryptographic random
// source, the only source an app should use for a real group.
func RandomGroupHandle(domain string) (string, error) {
	return NewGroupHandle(rand.Reader, domain)
}

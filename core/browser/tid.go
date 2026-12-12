package browser

import (
	"crypto/rand"
	"encoding/binary"
	"time"
)

// Allocate once before upload so a retry uses the same AT record key.
func NewRecordKey() string {
	var clock [2]byte
	rand.Read(clock[:])
	return recordKey(uint64(time.Now().UnixMicro()), binary.BigEndian.Uint16(clock[:]))
}

func recordKey(micros uint64, clock uint16) string {
	const alphabet = "234567abcdefghijklmnopqrstuvwxyz"
	value := micros<<10 | uint64(clock&1023)
	var out [13]byte
	for i := len(out) - 1; i >= 0; i-- {
		out[i] = alphabet[value&31]
		value >>= 5
	}
	return string(out[:])
}

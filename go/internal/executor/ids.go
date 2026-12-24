package executor

import (
	"crypto/rand"
	"encoding/hex"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/constants"
)

// NewID is a fresh random id: a version 4 UUID as 32 hex digits.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("zamp-sdk: the system gives no random bytes: " + err.Error()) // Python's uuid4 raises too
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return hex.EncodeToString(b[:])
}

// NewEmitID is a fresh id that pairs a tool_use block with its tool_result.
func NewEmitID() string { return constants.EmitIDPrefix + NewID() }

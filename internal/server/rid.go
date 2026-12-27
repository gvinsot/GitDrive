package server

import (
	"crypto/rand"
	"encoding/hex"
)

// rid returns a random correlation identifier.
func rid() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

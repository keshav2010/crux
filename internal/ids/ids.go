// Package ids generates short, prefixed, random identifiers.
package ids

import (
	"crypto/rand"
	"encoding/hex"
)

// New returns an identifier such as "msg_1f0a9c...". The prefix names the entity kind.
func New(prefix string) string {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		panic("ids: crypto/rand unavailable: " + err.Error())
	}
	return prefix + "_" + hex.EncodeToString(b)
}

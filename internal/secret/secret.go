// Package secret encrypts what must not be readable from the data volume
// alone. The key lives in a separate file, never in the database.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Box seals values with AES-256-GCM.
type Box struct{ aead cipher.AEAD }

// Load reads the key file, which holds 32 bytes in base64.
func Load(file string) (*Box, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%s: 32 bytes in base64 are expected", file)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	return &Box{aead}, err
}

// Create writes a new random key. It never replaces an existing file.
func Create(file string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	_, err = f.WriteString(base64.StdEncoding.EncodeToString(key) + "\n")
	return errors.Join(err, f.Sync(), f.Close())
}

// Seal encrypts data. The context must be given again to open it, so a value
// cannot be moved to another record.
func (b *Box) Seal(data []byte, context string) []byte {
	return b.aead.Seal(nil, nil, data, []byte(context))
}

// Open decrypts a sealed value.
func (b *Box) Open(sealed []byte, context string) ([]byte, error) {
	out, err := b.aead.Open(nil, nil, sealed, []byte(context))
	if err != nil {
		return nil, errors.New("cannot decrypt a secret: wrong key file or altered data")
	}
	return out, nil
}

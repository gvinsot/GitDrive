package control

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
)

const consoleSchema = `
CREATE TABLE IF NOT EXISTS console_key (
  id INTEGER PRIMARY KEY CHECK (id = 1), hash TEXT NOT NULL
) STRICT;`

// NewConsoleKey replaces the key giving access to the console. It is random,
// returned once, and only its hash is stored.
func (s *Store) NewConsoleKey(ctx context.Context) (string, error) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	key := "gdc_" + base64.RawURLEncoding.EncodeToString(b)
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO console_key (id, hash) VALUES (1, ?)`, hashToken(key))
	return key, err
}

// ConsoleKeyHash returns the hash of the current key, or ErrNotFound.
func (s *Store) ConsoleKeyHash(ctx context.Context) (string, error) {
	var h string
	err := s.db.QueryRowContext(ctx, `SELECT hash FROM console_key`).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return h, err
}

// CheckConsoleKey compares a key with the hash of the current one.
func CheckConsoleKey(key, hash string) bool {
	return subtle.ConstantTimeCompare([]byte(hashToken(key)), []byte(hash)) == 1
}

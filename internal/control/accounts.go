package control

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gvinsot/GitDrive/internal/manifest"
)

const accountsSchema = `
CREATE TABLE IF NOT EXISTS accounts (
  alias TEXT PRIMARY KEY, id TEXT NOT NULL UNIQUE, provider TEXT NOT NULL, identity TEXT NOT NULL,
  sealed BLOB NOT NULL, created INTEGER NOT NULL
) STRICT;`

// Account is a cloud account, designated by its alias in manifests. ID changes
// each time the account is connected again. Sealed holds its encrypted tokens.
type Account struct {
	Alias, ID, Provider, Identity string
	Sealed                        []byte
	Created                       time.Time
}

// Title designates the account in the history, where it outlives its alias.
func (a *Account) Title() string { return a.Provider + titleSeparator + a.Identity }

const titleSeparator = " · "

// SplitTitle returns the provider and the identity of an account title.
func SplitTitle(title string) (provider, identity string) {
	provider, identity, _ = strings.Cut(title, titleSeparator)
	return provider, identity
}

// NewAccountID returns an identifier for SaveAccount.
func NewAccountID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "acc_" + hex.EncodeToString(b)
}

// ErrAccountChanged is returned when another account took an alias meanwhile.
var ErrAccountChanged = errors.New("the account of this alias changed meanwhile")

// SaveAccount adds an account, or replaces the one having the same alias if
// previous is its ID. Otherwise, it returns ErrAccountChanged: what is mounted
// from an account must not silently move to another one.
func (s *Store) SaveAccount(ctx context.Context, a *Account, previous string) error {
	if !manifest.ValidAlias(a.Alias) {
		return fmt.Errorf("invalid account alias %q", a.Alias)
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO accounts (alias, id, provider, identity, sealed, created)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (alias) DO UPDATE SET id = excluded.id, provider = excluded.provider, identity = excluded.identity,
  sealed = excluded.sealed, created = excluded.created
WHERE accounts.id = ?`, a.Alias, a.ID, a.Provider, a.Identity, a.Sealed, time.Now().Unix(), previous)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		err = ErrAccountChanged
	}
	return err
}

// UpdateSecret stores rotated tokens, unless the account was replaced since.
func (s *Store) UpdateSecret(ctx context.Context, id string, sealed []byte) error {
	_, err := s.db.ExecContext(ctx, `UPDATE accounts SET sealed = ? WHERE id = ?`, sealed, id)
	return err
}

// Account returns an account by alias.
func (s *Store) Account(ctx context.Context, alias string) (*Account, error) {
	all, err := s.accounts(ctx, ` WHERE alias = ?`, alias)
	if err == nil && len(all) == 0 {
		err = fmt.Errorf("account %q: %w", alias, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	return all[0], nil
}

// Accounts lists all accounts.
func (s *Store) Accounts(ctx context.Context) ([]*Account, error) {
	return s.accounts(ctx, ` ORDER BY alias`)
}

func (s *Store) accounts(ctx context.Context, tail string, args ...any) ([]*Account, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT alias, id, provider, identity, sealed, created FROM accounts`+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Account
	for rows.Next() {
		var a Account
		var created int64
		if err := rows.Scan(&a.Alias, &a.ID, &a.Provider, &a.Identity, &a.Sealed, &created); err != nil {
			return nil, err
		}
		a.Created = time.Unix(created, 0)
		out = append(out, &a)
	}
	return out, rows.Err()
}

// RemoveAccount forgets an account and its tokens.
func (s *Store) RemoveAccount(ctx context.Context, alias string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM accounts WHERE alias = ?`, alias)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		err = fmt.Errorf("account %q: %w", alias, ErrNotFound)
	}
	return err
}

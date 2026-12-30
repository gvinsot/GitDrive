// Package control stores private server state: approved policies, MCP
// connections and history. None of it is ever written to a workspace repository.
package control

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite" // SQLite driver, pure Go.

	"github.com/gvinsot/GitDrive/internal/manifest"
)

// Scopes of MCP connections.
const (
	ScopeCatalog = "catalog.read"
	ScopeContent = "content.read"
	ScopeJobs    = "jobs.run"
	ScopeWrite   = "content.write"
)

// Scopes lists the scopes that can be granted by this version.
var Scopes = []string{ScopeCatalog, ScopeContent, ScopeJobs, ScopeWrite}

// DefaultScopes are granted unless the owner chooses: none changes a file.
var DefaultScopes = []string{ScopeCatalog, ScopeContent, ScopeJobs}

// ErrNotFound is returned for unknown, expired or revoked objects.
var ErrNotFound = errors.New("not found")

// Store is the control database.
type Store struct{ db *sql.DB }

// Connection is an MCP client authorized on exactly one workspace.
type Connection struct {
	ID, Name, Workspace string
	Scopes              []string
	Created, Expires    time.Time
	Revoked             bool
}

// Has reports whether the connection was granted a scope.
func (c *Connection) Has(scope string) bool { return slices.Contains(c.Scopes, scope) }

// Usable reports whether the connection is neither revoked nor expired.
func (c *Connection) Usable() bool { return !c.Revoked && time.Now().Before(c.Expires) }

// OpenSQLite opens a database with the settings shared by all VDrive files.
func OpenSQLite(file string) (*sql.DB, error) {
	// In a file: URI, a relative path would be read as a host name.
	file, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	q := url.Values{"_txlock": {"immediate"}, "_pragma": {
		"busy_timeout(10000)", "journal_mode(WAL)", "synchronous(NORMAL)", "foreign_keys(ON)"}}
	return sql.Open("sqlite", (&url.URL{Scheme: "file", Path: file, RawQuery: q.Encode()}).String())
}

// Open opens or creates the control database.
func Open(file string) (*Store, error) {
	db, err := OpenSQLite(file)
	if err != nil {
		return nil, err
	}
	_, err = db.Exec(`
CREATE TABLE IF NOT EXISTS workspaces (
  name TEXT PRIMARY KEY, manifest BLOB NOT NULL, approved_at TEXT NOT NULL
) STRICT;
CREATE TABLE IF NOT EXISTS connections (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, workspace TEXT NOT NULL, scopes TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE, created INTEGER NOT NULL, expires INTEGER NOT NULL,
  revoked INTEGER NOT NULL DEFAULT 0
) STRICT;` + accountsSchema + consoleSchema + eventsSchema)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open %s: %w", file, err)
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Approve makes a manifest the active policy of its workspace.
func (s *Store) Approve(ctx context.Context, raw []byte) (*manifest.Manifest, error) {
	m, err := manifest.Parse(raw)
	if err != nil {
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO workspaces (name, manifest, approved_at) VALUES (?, ?, ?)
ON CONFLICT (name) DO UPDATE SET manifest = excluded.manifest, approved_at = excluded.approved_at`,
		m.Workspace, raw, time.Now().UTC().Format(time.RFC3339))
	return m, err
}

// Policy returns the approved manifest of a workspace.
func (s *Store) Policy(ctx context.Context, workspace string) (*manifest.Manifest, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT manifest FROM workspaces WHERE name = ?`, workspace).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("approved policy of %q: %w", workspace, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	return manifest.Parse(raw)
}

// Workspaces lists the workspaces that have an approved policy.
func (s *Store) Workspaces(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM workspaces ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func checkScopes(scopes []string) error {
	if len(scopes) == 0 {
		return errors.New("at least one scope is required")
	}
	for _, sc := range scopes {
		if !slices.Contains(Scopes, sc) {
			return fmt.Errorf("unknown scope %q", sc)
		}
	}
	return nil
}

// CreateConnection returns a new connection and its token. The token is
// random, shown once, and only its hash is stored.
func (s *Store) CreateConnection(ctx context.Context, workspace, name string, scopes []string, ttl time.Duration) (*Connection, string, error) {
	if _, err := s.Policy(ctx, workspace); err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(name) == "" {
		return nil, "", errors.New("a connection name is required")
	}
	if ttl < time.Minute {
		return nil, "", errors.New("the lifetime must be at least one minute")
	}
	if err := checkScopes(scopes); err != nil {
		return nil, "", err
	}
	secret := make([]byte, 38)
	_, _ = rand.Read(secret) // Never fails since Go 1.24.
	token := "gd_" + base64.RawURLEncoding.EncodeToString(secret[:32])
	now := time.Now().Truncate(time.Second)
	c := &Connection{ID: "conn_" + hex.EncodeToString(secret[32:]), Name: name, Workspace: workspace,
		Scopes: scopes, Created: now, Expires: now.Add(ttl)}
	_, err := s.db.ExecContext(ctx, `INSERT INTO connections (id, name, workspace, scopes, token_hash, created, expires)
VALUES (?, ?, ?, ?, ?, ?, ?)`, c.ID, name, workspace, strings.Join(scopes, " "), hashToken(token), c.Created.Unix(), c.Expires.Unix())
	if err != nil {
		return nil, "", err
	}
	return c, token, nil
}

const (
	connFields  = `id, name, workspace, scopes, created, expires, revoked`
	connColumns = `SELECT ` + connFields + ` FROM connections `
)

func scanConnection(scan func(...any) error) (*Connection, error) {
	var c Connection
	var scopes string
	var created, expires int64
	if err := scan(&c.ID, &c.Name, &c.Workspace, &scopes, &created, &expires, &c.Revoked); err != nil {
		return nil, err
	}
	c.Scopes = strings.Fields(scopes)
	c.Created, c.Expires = time.Unix(created, 0), time.Unix(expires, 0)
	return &c, nil
}

// Connection returns a usable connection of a workspace by identifier.
func (s *Store) Connection(ctx context.Context, workspace, id string) (*Connection, error) {
	row := s.db.QueryRowContext(ctx, connColumns+`WHERE id = ? AND workspace = ? AND revoked = 0 AND expires > ?`,
		id, workspace, time.Now().Unix())
	c, err := scanConnection(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("connection %q: %w", id, ErrNotFound)
	}
	return c, err
}

// Authenticate resolves a token. It reads the database on every call, so a
// revocation applies to the next request.
func (s *Store) Authenticate(ctx context.Context, token string) (*Connection, error) {
	row := s.db.QueryRowContext(ctx, connColumns+`WHERE token_hash = ? AND revoked = 0 AND expires > ?`,
		hashToken(token), time.Now().Unix())
	c, err := scanConnection(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// Connections lists all connections, including inactive ones.
func (s *Store) Connections(ctx context.Context) ([]*Connection, error) {
	rows, err := s.db.QueryContext(ctx, connColumns+`ORDER BY created, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Connection
	for rows.Next() {
		c, err := scanConnection(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetScopes replaces the scopes of a usable connection, whose token does not
// change. They apply to its next request.
func (s *Store) SetScopes(ctx context.Context, id string, scopes []string) (*Connection, error) {
	if err := checkScopes(scopes); err != nil {
		return nil, err
	}
	row := s.db.QueryRowContext(ctx, `UPDATE connections SET scopes = ? WHERE id = ? AND revoked = 0 AND expires > ? RETURNING `+connFields,
		strings.Join(scopes, " "), id, time.Now().Unix())
	c, err := scanConnection(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("connection %q: %w", id, ErrNotFound)
	}
	return c, err
}

// Revoke permanently disables a connection.
func (s *Store) Revoke(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE connections SET revoked = 1 WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, fmt.Errorf("connection %q: %w", id, ErrNotFound))
	}
	return nil
}

package control

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/gvinsot/GitDrive/internal/manifest"
)

// The history of a workspace: who connected, and what was done to which path.
// It never holds a token, a query nor a text. As it holds paths, it is only for
// the owner: no MCP tool reads it.
const eventsSchema = `
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY, at INTEGER NOT NULL, count INTEGER NOT NULL DEFAULT 1, hour INTEGER,
  workspace TEXT NOT NULL, connection TEXT NOT NULL, person TEXT NOT NULL, action TEXT NOT NULL,
  path TEXT NOT NULL, target TEXT NOT NULL, detail TEXT NOT NULL, result TEXT NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS events_at ON events (at);
CREATE UNIQUE INDEX IF NOT EXISTS events_repeated
  ON events (hour, workspace, connection, person, action, path, target, detail, result) WHERE hour IS NOT NULL;`

// What is kept of the history.
const (
	HistoryDays = 30
	// HistoryEvents bounds the rows of a workspace, the oldest leaving first.
	HistoryEvents = 100_000
)

// Actions of the owner and connections. Those of assistants are named after
// their tool, and so are the same ones done in the console. Copies and renamings
// are only made by jobs.
const (
	ActionConnect           = "connect"
	ActionCreateFile        = "create_file"
	ActionUpdateFile        = "update_file"
	ActionDeleteFile        = "delete_file"
	ActionCreateFolder      = "create_folder"
	ActionDeleteFolder      = "delete_folder"
	ActionMoveItems         = "move_items"
	ActionCopyItem          = "copy_item"
	ActionRenameItem        = "rename_item"
	ActionCreateSpace       = "create_space"
	ActionApprove           = "approve"
	ActionSetRights         = "set_rights"
	ActionRemoveRights      = "remove_rights"
	ActionAddMount          = "add_mount"
	ActionRemoveMount       = "remove_mount"
	ActionRenameMount       = "rename_mount"
	ActionExcludeFolders    = "exclude_folders"
	ActionRefreshMount      = "refresh_mount"
	ActionCreateConnection  = "create_connection"
	ActionRevokeConnection  = "revoke_connection"
	ActionSetScopes         = "set_scopes"
	ActionConnectAccount    = "connect_account"
	ActionRemoveAccount     = "remove_account"
	ActionReplaceConsoleKey = "replace_console_key"
)

// Persons who are not known by an address.
const (
	ByKey     = "key"     // Whoever holds the key of the console.
	ByCommand = "command" // The administrator of the server.
)

// Refused is the result of a connection that was not accepted.
const Refused = "refused"

// Event is an entry of the history.
type Event struct {
	Workspace  string // Empty if it concerns all of them.
	Connection string // Identifier of the assistant, empty for the owner.
	Person     string // Address of the owner, ByKey or ByCommand.
	Action     string
	// Path is what the action is about, Target where it moved or was copied to, or
	// its new path, if any.
	Path, Target string
	Detail       string // Name of an account, of a client or of a connection.
	Result       string // Empty if the action was done, else why not.
	// Repeats counts together the same events of an hour, such as the readings
	// of a long document: they would hide the others.
	Repeats bool

	// Only set when reading the history.
	ID     int64
	At     time.Time // The last one, for events counted together.
	Count  int
	Client string // Name of the connection.
}

const maxDetail = 120

// printable bounds a text chosen by a client, and removes what could disguise it.
func printable(s string) string {
	r := []rune(strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)))
	if len(r) > maxDetail {
		return string(r[:maxDetail]) + "…"
	}
	return string(r)
}

// Record adds events that just happened to the history, all or none.
func (s *Store) Record(ctx context.Context, events ...Event) error {
	return s.recordAt(ctx, time.Now(), events)
}

func (s *Store) recordAt(ctx context.Context, now time.Time, events []Event) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, e := range events {
		var hour sql.NullInt64
		if e.Repeats {
			hour = sql.NullInt64{Int64: now.Unix() / 3600, Valid: true}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO events (at, hour, workspace, connection, person, action, path, target, detail, result)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (hour, workspace, connection, person, action, path, target, detail, result) WHERE hour IS NOT NULL
DO UPDATE SET count = count + 1, at = excluded.at`,
			now.UnixMilli(), hour, e.Workspace, e.Connection, e.Person, e.Action, e.Path, e.Target, printable(e.Detail), e.Result); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PurgeEvents forgets what the history no longer keeps.
func (s *Store) PurgeEvents(ctx context.Context) error {
	return s.purgeEvents(ctx, time.Now(), HistoryEvents)
}

func (s *Store) purgeEvents(ctx context.Context, now time.Time, keep int) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE at < ? OR id IN (
  SELECT id FROM (SELECT id, row_number() OVER (PARTITION BY workspace ORDER BY at DESC, id DESC) AS rank FROM events) WHERE rank > ?)`,
		oldest(now), keep)
	return err
}

func oldest(now time.Time) int64 { return now.AddDate(0, 0, -HistoryDays).UnixMilli() }

// EventPosition is where a page of the history ends. The next one starts from
// it, the zero value being the most recent event.
type EventPosition struct{ At, ID int64 }

// Events lists the history of a workspace, the most recent first: what concerns
// a folder and all it holds or, if it is empty, everything. more is true if
// older events follow the last one.
func (s *Store) Events(ctx context.Context, workspace, folder string, from EventPosition, limit int) (out []Event, more bool, err error) {
	args := []any{workspace, oldest(time.Now())}
	where := `(e.workspace = ? OR e.workspace = '') AND e.at >= ?`
	if folder != "" && folder != manifest.SpacePath {
		where = `e.workspace = ? AND e.at >= ? AND (e.path = ? OR e.path > ? AND e.path < ? OR e.target = ? OR e.target > ? AND e.target < ?)`
		first, last := manifest.Below(folder)
		args = append(args, folder, first, last, folder, first, last)
	}
	if from != (EventPosition{}) {
		where += ` AND (e.at, e.id) < (?, ?)`
		args = append(args, from.At, from.ID)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.id, e.at, e.count, e.workspace, e.connection, e.person, e.action, e.path, e.target, e.detail, e.result,
  coalesce(c.name, '') FROM events e LEFT JOIN connections c ON c.id = e.connection
WHERE `+where+` ORDER BY e.at DESC, e.id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Event
		var at int64
		if err := rows.Scan(&e.ID, &at, &e.Count, &e.Workspace, &e.Connection, &e.Person, &e.Action, &e.Path, &e.Target, &e.Detail, &e.Result, &e.Client); err != nil {
			return nil, false, err
		}
		e.At = time.UnixMilli(at)
		out = append(out, e)
	}
	if more = len(out) > limit; more {
		out = out[:limit]
	}
	return out, more, rows.Err()
}

// Position returns where the history goes on after an event.
func (e *Event) Position() EventPosition { return EventPosition{e.At.UnixMilli(), e.ID} }

// Closed returns the connection of a token that is revoked or expired, for the
// history: it gives no access. It returns ErrNotFound for any other token.
func (s *Store) Closed(ctx context.Context, token string) (*Connection, error) {
	row := s.db.QueryRowContext(ctx, connColumns+`WHERE token_hash = ? AND (revoked <> 0 OR expires <= ?)`, hashToken(token), time.Now().Unix())
	c, err := scanConnection(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

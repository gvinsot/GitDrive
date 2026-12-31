package jobs

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/gvinsot/GitDrive/internal/control"
)

// States of an item in a job that changes files.
const (
	ItemPending = "pending"
	ItemDone    = "done"
	ItemFailed  = "failed"
	ItemSkipped = "skipped" // Left as it was, on purpose or because the job stopped.
)

// ReasonUnconfirmed is the cause of failure of an item that may have been
// changed: the outcome was never known.
const ReasonUnconfirmed = "WRITE_UNCONFIRMED"

// An item is marked as attempted before anything is changed, and its outcome
// recorded after. One found attempted was interrupted in between.
const itemsSchema = `
CREATE TABLE items (
  job_id TEXT NOT NULL REFERENCES jobs (id) ON DELETE CASCADE, seq INTEGER NOT NULL,
  item_id TEXT NOT NULL, version TEXT NOT NULL,
  state TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', new_id TEXT NOT NULL DEFAULT '',
  attempted INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (job_id, seq), UNIQUE (job_id, item_id)
) STRICT, WITHOUT ROWID;`

// Item is a file or a folder that a job changes.
type Item struct {
	Seq         int // Position in the request.
	ID, Version string
	State       string
	Reason      string // Why it failed or was skipped.
	NewID       string // Identifier at the destination.
	// Attempted means that an earlier attempt may have changed the item.
	Attempted bool
}

// addItems records what a new job changes. Nothing else has to be frozen.
func addItems(ctx context.Context, tx *sql.Tx, id string, items []Item) error {
	if len(items) == 0 {
		return nil
	}
	for i, it := range items {
		if _, err := tx.ExecContext(ctx, `INSERT INTO items (job_id, seq, item_id, version, state, attempted) VALUES (?, ?, ?, ?, ?, ?)`,
			id, i, it.ID, it.Version, ItemPending, it.Attempted); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE jobs SET selected = 1 WHERE id = ?`, id)
	return err
}

// Find returns the job created with a key, control.ErrNotFound if there is
// none, or ErrConflict if its request was another one.
func (s *Store) Find(ctx context.Context, conn, key, hash string) (*Job, error) {
	var known string
	err := s.db.QueryRowContext(ctx, `SELECT body_hash FROM jobs WHERE connection = ? AND idem_key = ? AND expires > ?`,
		conn, key, s.now().Unix()).Scan(&known)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, control.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if known != hash {
		return nil, ErrConflict
	}
	return scan(s.db.QueryRowContext(ctx, columns+`WHERE connection = ? AND idem_key = ?`, conn, key))
}

const itemColumns = `SELECT seq, item_id, version, state, reason, new_id, attempted FROM items `

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func listItems(ctx context.Context, q queryer, where string, args ...any) ([]Item, error) {
	rows, err := q.QueryContext(ctx, itemColumns+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.Seq, &it.ID, &it.Version, &it.State, &it.Reason, &it.NewID, &it.Attempted); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// PendingItems returns the items that remain to be processed, in their order.
func (s *Store) PendingItems(ctx context.Context, id string) ([]Item, error) {
	return listItems(ctx, s.db, `WHERE job_id = ? AND state = ? ORDER BY seq`, id, ItemPending)
}

// Attempt records that items are about to be changed. It returns ErrNotActive
// if the job was stopped meanwhile: nothing may be changed then.
func (s *Store) Attempt(ctx context.Context, id string, items []Item) error {
	return s.update(ctx, id, func(tx *sql.Tx) error {
		for _, it := range items {
			if _, err := tx.ExecContext(ctx, `UPDATE items SET attempted = 1 WHERE job_id = ? AND seq = ?`, id, it.Seq); err != nil {
				return err
			}
		}
		return nil
	}, `state = ?, reason = '', resume = 0`, Running)
}

// SaveItems records the outcome of attempted items, even if the job was stopped
// meanwhile: what was changed must be reported. Those still pending were not
// changed. unsynced tells that the index does not show all the changes yet, and
// failures how many times in a row the job had to wait.
func (s *Store) SaveItems(ctx context.Context, id string, items []Item, unsynced bool, failures int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, it := range items {
		if _, err := tx.ExecContext(ctx, `UPDATE items SET state = ?, reason = ?, new_id = ?, attempted = ? WHERE job_id = ? AND seq = ? AND state = ?`,
			it.State, it.Reason, it.NewID, it.Attempted && it.State == ItemPending, id, it.Seq, ItemPending); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET updated = ?, revision = revision + 1, unsynced = max(unsynced, ?), failures = ? WHERE id = ?`,
		s.now().Unix(), unsynced, failures, id); err != nil {
		return err
	}
	if err := skipRest(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

// skipRest gives an outcome to the pending items of a job that is stopped,
// except those being changed: SaveItems will.
func skipRest(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, `UPDATE items SET state = ?, reason = (SELECT reason FROM jobs WHERE id = items.job_id)
WHERE job_id = ? AND state = ? AND attempted = 0 AND job_id IN (SELECT id FROM jobs WHERE state NOT IN `+active+`)`, ItemSkipped, id, ItemPending)
	return err
}

// settle gives an outcome to the items being changed when the server stopped,
// if their job was stopped too. The others are tried again.
func (s *Store) settle() error {
	_, err := s.db.Exec(`UPDATE items SET state = ?, reason = ?, attempted = 0
WHERE state = ? AND attempted = 1 AND job_id IN (SELECT id FROM jobs WHERE state NOT IN `+active+`)`, ItemFailed, ReasonUnconfirmed, ItemPending)
	return err
}

// Delay suspends a job that changes files until a time.
func (s *Store) Delay(ctx context.Context, id, reason string, until time.Time) error {
	return s.update(ctx, id, nil, `state = ?, reason = ?, resume = ?`, Paused, reason, until.Unix())
}

// Items lists the items of a job in the order of the request: all or, if
// undone is set, only those that failed or were skipped.
func (v *Snapshot) Items(ctx context.Context, undone bool, limit, offset int) ([]Item, error) {
	where, args := `WHERE job_id = ?`, []any{v.ID}
	if undone {
		where += ` AND state IN (?, ?)`
		args = append(args, ItemFailed, ItemSkipped)
	}
	return listItems(ctx, v.tx, where+` ORDER BY seq LIMIT ? OFFSET ?`, append(args, limit, offset)...)
}

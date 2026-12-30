package index

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/extract"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// records lists the items changed by GitDrive while a poll may be running: its
// result, prepared before the change, must not undo it.
type records struct {
	mu   sync.Mutex
	seq  int
	list []record
}

type record struct {
	seq      int
	root, id string
}

// errRecorded means that an item was recorded since the poll last looked.
var errRecorded = errors.New("an item was recorded meanwhile")

func (l *records) last() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seq
}

func (l *records) add(root, id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	l.list = append(l.list, record{l.seq, root, id})
}

func (l *records) since(root string, seen int) (out []record) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.list {
		if r.root == root && r.seq > seen {
			out = append(out, r)
		}
	}
	return out
}

func (l *records) forget(root string, seen int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = slices.DeleteFunc(l.list, func(r record) bool { return r.root == root && r.seq <= seen })
}

// catchUp brings the items recorded since seen to their current state.
func (r *Remote) catchUp(ctx context.Context, c cloud.Connector, t *tree, seen int) (int, error) {
	var items []cloud.Item
	for _, rec := range r.Index.recorded.since(r.Root.Path, seen) {
		it, err := c.Get(ctx, rec.id)
		if errors.Is(err, cloud.ErrNotFound) {
			it, err = cloud.Item{ID: rec.id, Removed: true}, nil
		}
		if err != nil {
			return seen, err
		}
		items, seen = append(items, it), rec.seq
	}
	return seen, t.apply(ctx, c, items)
}

// PathID returns the identifier of a file or folder kept in a repository.
func (x *Index) PathID(p string, folder bool) string {
	if folder {
		return x.id("fld_", p)
	}
	return x.id("doc_", p)
}

// ItemID returns the provider's identifier of an indexed folder or document,
// or sql.ErrNoRows.
func (r *Remote) ItemID(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	if id == r.Index.id("fld_", r.Root.Path) {
		return r.Root.Mount().FolderID, nil
	}
	var remote string
	err := tx.QueryRowContext(ctx, `SELECT remote_id FROM documents WHERE id = ? AND root = ?`, id, r.Root.Path).Scan(&remote)
	if !errors.Is(err, sql.ErrNoRows) {
		return remote, err
	}
	ids := map[string]string{id: ""}
	if err := r.FolderIDs(ctx, tx, ids); err != nil {
		return "", err
	}
	return ids[id], nil
}

// FolderIDs resolves a batch of opaque identifiers in a single scan.
func (r *Remote) FolderIDs(ctx context.Context, tx *sql.Tx, ids map[string]string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM remote_items WHERE root = ?`, r.Root.Path)
	if err != nil {
		return err
	}
	defer rows.Close()
	left := len(ids)
	for rows.Next() {
		var remote string
		if err := rows.Scan(&remote); err != nil {
			return err
		}
		id := r.id("fld_", remote)
		if _, ok := ids[id]; ok {
			ids[id] = remote
			left--
			if left == 0 {
				return nil
			}
		}
	}
	return errors.Join(rows.Err(), sql.ErrNoRows)
}

// Record indexes a change that GitDrive just made, without waiting for the
// provider to announce it. The change feed will repeat it later. content is
// the text of a new or replaced file. It returns the path of the item, empty
// if it was removed.
func (r *Remote) Record(ctx context.Context, c cloud.Change, content []byte) (p string, err error) {
	return r.RecordBatch(ctx, []cloud.Change{c}, map[string][]byte{c.Item.ID: content})
}

// RecordBatch rebuilds the layout just once per mount. Only new bytes need
// extraction. A native move keeps the existing fragments and version.
func (r *Remote) RecordBatch(ctx context.Context, changes []cloud.Change, contents map[string][]byte) (string, error) {
	if len(changes) == 0 {
		return "", nil
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	row, t, err := r.loadFrom(ctx, tx)
	if err != nil {
		return "", err
	}
	if row.cursor == "" {
		return "", errors.New("the folder is not indexed yet")
	}
	for _, c := range changes {
		t.id = c.Folder
		if t.items[c.Item.ID] = c.Item; c.Item.Removed {
			delete(t.items, c.Item.ID)
		}
	}
	list := t.layout()
	changed, err := r.storeItems(ctx, tx, t)
	if err != nil {
		return "", err
	}
	if changed {
		if err := r.storeDocuments(ctx, tx, list); err != nil {
			return "", err
		}
		if err := bump(ctx, tx); err != nil {
			return "", err
		}
	}
	for _, c := range changes {
		r.Index.recorded.add(r.Root.Path, c.Item.ID) // Before any poll can store its result.
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	var first string
	var batch []extracted
	decoded := 0
	for _, it := range list {
		if it.ID == changes[0].Item.ID {
			first = it.path
		}
		content, ok := contents[it.ID]
		if !ok || it.Folder || r.Root.Index != manifest.IndexFulltext {
			continue
		}
		e := extracted{id: r.RemoteID(it.Item), version: it.Revision()}
		if e.frags, e.reason, err = extract.Document(ctx, it.Format, content); err != nil {
			return first, err
		}
		batch = append(batch, e)
		for _, frag := range e.frags {
			decoded += len(frag.Text)
		}
		if len(batch) >= batchDocuments || decoded >= batchBytes {
			if err := r.save(ctx, batch); err != nil {
				return first, err
			}
			batch, decoded = nil, 0
		}
	}
	return first, r.save(ctx, batch)
}

// RemoteID returns the identifier of a cloud item in the index.
func (r *Remote) RemoteID(it cloud.Item) string {
	if it.Folder {
		return r.id("fld_", it.ID)
	}
	return r.id("doc_", it.ID)
}

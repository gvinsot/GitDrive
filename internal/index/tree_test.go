package index

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
)

// folders is a drive that only lists folders.
type folders struct {
	cloud.Connector
	list                 func(id string) ([]cloud.Item, error)
	running, most, calls atomic.Int32
}

func (f *folders) Children(ctx context.Context, id string, fn func([]cloud.Item) error) error {
	f.calls.Add(1)
	n := f.running.Add(1)
	defer f.running.Add(-1)
	for most := f.most.Load(); n > most && !f.most.CompareAndSwap(most, n); most = f.most.Load() {
	}
	select {
	case <-time.After(2 * time.Millisecond):
	case <-ctx.Done():
		return ctx.Err()
	}
	items, err := f.list(id)
	if err != nil {
		return err
	}
	for _, it := range items { // One item per page.
		if err := fn([]cloud.Item{it}); err != nil {
			return err
		}
	}
	return nil
}

func TestReadFolders(t *testing.T) {
	var ids []string
	for i := range 40 {
		ids = append(ids, fmt.Sprintf("d%02d", i))
	}
	failure := errors.New("failure")
	failing := map[string]error{}
	open := func() *folders {
		return &folders{list: func(id string) ([]cloud.Item, error) {
			return []cloud.Item{{ID: id + "a"}, {ID: id + "b"}}, failing[id]
		}}
	}
	tr := &tree{id: "top"}

	// In order whatever answers first, without the folder that vanished.
	failing["d03"] = cloud.ErrNotFound
	f := open()
	items, err := tr.readFolders(t.Context(), f, ids)
	if err != nil || len(items) != 78 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	for i := 1; i < len(items); i++ {
		if items[i-1].ID >= items[i].ID {
			t.Errorf("%s before %s", items[i-1].ID, items[i].ID)
		}
	}
	if most := f.most.Load(); most < 2 || most > crawlers {
		t.Errorf("%d simultaneous requests", most)
	}
	// A failure is returned, and ends the reading.
	failing["d05"] = failure
	f = open()
	if items, err := tr.readFolders(t.Context(), f, ids); !errors.Is(err, failure) || items != nil {
		t.Errorf("%d items, %v", len(items), err)
	}
	if n := f.calls.Load(); int(n) == len(ids) {
		t.Error("the reading went on after a failure")
	}
	// The mounted folder itself cannot be missing.
	failing["top"] = cloud.ErrNotFound
	if _, err := tr.readFolders(t.Context(), open(), []string{"top"}); !errors.Is(err, cloud.ErrNotFound) {
		t.Error(err)
	}
	// The caller can end the reading.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := tr.readFolders(ctx, open(), ids); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

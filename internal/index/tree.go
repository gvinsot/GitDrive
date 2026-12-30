package index

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// tree is the known content of a cloud mount. It only holds items inside the
// mounted folder that are not excluded: nothing else is ever stored.
type tree struct {
	root  manifest.Root
	id    string // Identifier of the mounted folder.
	items map[string]cloud.Item
}

const maxDepth = 200

// names returns the original names that lead to an item, on which exclusions
// apply, or false if the item is not below the mounted folder.
func (t *tree) names(it cloud.Item) ([]string, bool) {
	var names []string
	for range maxDepth {
		names = append(names, it.Name)
		if it.ParentID == t.id {
			slices.Reverse(names)
			return names, true
		}
		parent, ok := t.items[it.ParentID]
		if !ok || !parent.Folder {
			return nil, false
		}
		it = parent
	}
	return nil, false
}

// hidden reports whether an item must stay unknown. A folder is hidden as soon
// as all it may contain is excluded, as "/RH/**" does: its name would leak.
func (t *tree) hidden(it cloud.Item, names []string) bool {
	return t.root.Mount().Skips(it.ID) || HiddenItem(t.root, names, it.Folder)
}

// Hidden reports whether an item of a root is never indexed, because of its
// exclusions or because it usually holds secrets.
func Hidden(root manifest.Root, raw string, folder bool) bool {
	return root.Excluded(raw) || sensitive(raw) || folder && root.Excluded(raw+"/\x00")
}

// HiddenItem is Hidden for an item of a drive, given the names that lead to it
// from the mounted folder. A name may hold "/": exclusions apply to the path
// that it makes, and to the one shown, where it remains a single segment. Else
// "/*.xlsx" would let "Paie 01/2026.xlsx" through.
func HiddenItem(root manifest.Root, names []string, folder bool) bool {
	raw, shown := manifest.Join(root.Path, strings.Join(names, "/")), Path(root.Path, names...)
	return Hidden(root, raw, folder) || shown != raw && Hidden(root, shown, folder)
}

// crawlers bounds the simultaneous requests of a crawl. A whole drive may hold
// thousands of folders, each of which takes one request.
const crawlers = 6

// crawl reads a folder and all its descendants, except excluded ones.
func (t *tree) crawl(ctx context.Context, c cloud.Connector, folder string) error {
	level, seen := []string{folder}, map[string]bool{folder: true}
	for len(level) > 0 {
		found, err := t.readFolders(ctx, c, level)
		if err != nil {
			return err
		}
		level = nil
		for _, it := range found {
			if it.Removed || it.ID == t.id {
				continue
			}
			names, ok := t.names(it)
			if !ok || t.hidden(it, names) {
				delete(t.items, it.ID)
				continue
			}
			t.items[it.ID] = it
			if it.Folder && !seen[it.ID] {
				seen[it.ID] = true
				level = append(level, it.ID)
			}
		}
	}
	return nil
}

// readFolders returns the direct children of folders, in their order. The first
// failure ends the other requests.
func (t *tree) readFolders(ctx context.Context, c cloud.Connector, folders []string) ([]cloud.Item, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	lists := make([][]cloud.Item, len(folders))
	next := make(chan int)
	var running sync.WaitGroup
	for range min(crawlers, len(folders)) {
		running.Go(func() {
			for i := range next {
				err := c.Children(ctx, folders[i], func(items []cloud.Item) error {
					lists[i] = append(lists[i], items...)
					return nil
				})
				// A folder may vanish meanwhile: the change feed will tell.
				if err != nil && (folders[i] == t.id || !errors.Is(err, cloud.ErrNotFound)) {
					cancel(err)
				}
			}
		})
	}
	for i := range folders {
		if ctx.Err() != nil {
			break
		}
		next <- i
	}
	close(next)
	running.Wait()
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	return slices.Concat(lists...), nil
}

// apply replays changes. They cover the whole drive, in any order, and do not
// mention the descendants of a folder that is moved, renamed or restored:
// such a folder is read again.
func (t *tree) apply(ctx context.Context, c cloud.Connector, changes []cloud.Item) error {
	var folders []string
	for _, it := range changes {
		if it.ID == t.id {
			continue
		}
		old, known := t.items[it.ID]
		if it.Removed {
			delete(t.items, it.ID)
			continue
		}
		names, ok := t.names(it)
		if !ok || t.hidden(it, names) {
			// Outside the mount. If its parent is announced later in the
			// same feed, reading that parent will bring it back.
			delete(t.items, it.ID)
			continue
		}
		if !it.Folder && it.Version == "" {
			full, err := c.Get(ctx, it.ID)
			if errors.Is(err, cloud.ErrNotFound) || err == nil && full.Removed {
				delete(t.items, it.ID)
				continue
			}
			if err != nil {
				return err
			}
			if names, ok := t.names(full); !ok || t.hidden(full, names) {
				delete(t.items, it.ID)
				continue
			}
			it = full
		}
		t.items[it.ID] = it
		if it.Folder && (!known || old.ParentID != it.ParentID || old.Name != it.Name) {
			folders = append(folders, it.ID)
		}
	}
	for _, id := range folders {
		it, ok := t.items[id]
		if !ok {
			continue
		}
		if names, ok := t.names(it); ok && !t.hidden(it, names) {
			if err := t.crawl(ctx, c, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// placed is an item with its unique virtual path.
type placed struct {
	cloud.Item
	path, parent string
}

// layout gives every reachable item a path, and forgets the others. Homonyms
// are legal in a drive: all but the first get a suffix taken from their ID.
func (t *tree) layout() []placed {
	children := map[string][]cloud.Item{}
	for _, it := range t.items {
		children[it.ParentID] = append(children[it.ParentID], it)
	}
	type dir struct {
		id, path string
		names    []string
	}
	var out []placed
	kept := map[string]cloud.Item{}
	queue := []dir{{t.id, t.root.Path, nil}}
	for len(queue) > 0 {
		d := queue[0]
		queue = queue[1:]
		list := children[d.id]
		slices.SortFunc(list, func(a, b cloud.Item) int { return strings.Compare(a.ID, b.ID) })
		used := map[string]bool{}
		for _, it := range list {
			names := append(slices.Clip(d.names), it.Name)
			if _, dup := kept[it.ID]; dup || t.hidden(it, names) {
				continue
			}
			kept[it.ID] = it
			it.Name = clean(it.Name)
			name := segment(it.Name)
			for base, n := name, 8; used[name]; n += 8 {
				name = base + " (" + shortHash(it.ID, n) + ")"
			}
			used[name] = true
			p := placed{Item: it, path: d.path + "/" + name, parent: d.path}
			out = append(out, p)
			if it.Folder {
				queue = append(queue, dir{it.ID, p.path, names})
			}
		}
	}
	t.items = kept
	return out
}

// segment is the name of an item in a path.
func segment(name string) string { return strings.ReplaceAll(clean(name), "/", "_") }

// Path returns the path of an item of a mount from its names in the drive. Only
// a homonym may have another one, see layout.
func Path(mount string, names ...string) string {
	for _, name := range names {
		mount += "/" + segment(name)
	}
	return mount
}

// clean removes control characters from a displayed name.
func clean(name string) string {
	name = strings.ToValidUTF8(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, name), "_")
	if name == "" || name == "." || name == ".." {
		return "_"
	}
	return name
}

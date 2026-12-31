package cloud

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
)

// Transfer holds an original item and its path relative to the destination.
// A tree is parent-first, including the selected item. Native moves need no bytes.
type Transfer struct {
	Item
	Path string
	Data []byte
}

// InspectMove snapshots the live subtree, including empty folders. Shortcuts
// and excluded items must never disappear as a side effect of moving a parent.
func (v *Volume) InspectMove(ctx context.Context, id string, folder bool, version string, allow Allow, limit int) ([]Transfer, error) {
	c, names, err := v.find(ctx, id, folder, allow)
	if err != nil {
		return nil, err
	}
	if !folder && c.Item.Revision() != version {
		return nil, ErrConflict
	}
	if !ValidName(c.Item.Name) {
		return nil, ErrName
	}
	if limit < 1 {
		return nil, ErrTooLarge
	}
	tree := []Transfer{{Item: c.Item, Path: c.Item.Name}}
	prefix := names[: len(names)-1 : len(names)-1]
	seen := map[string]bool{id: true}
	folders := 0
	for i := 0; i < len(tree); i++ {
		dir := tree[i]
		if !dir.Folder {
			continue
		}
		folders++
		if folders > maxInspected {
			return nil, ErrTooLarge
		}
		err := v.w.Children(ctx, dir.ID, func(items []Item) error {
			for _, it := range items {
				if len(tree) >= limit {
					return ErrTooLarge
				}
				if it.Removed || it.ID == "" || seen[it.ID] || v.mount.Skips(it.ID) || !ValidName(it.Name) {
					return ErrHolds
				}
				p := dir.Path + "/" + it.Name
				below := append(prefix, strings.Split(p, "/")...)
				if len(below) > maxDepth || !allow(below, it.Folder) {
					return ErrHolds
				}
				seen[it.ID] = true
				tree = append(tree, Transfer{Item: it, Path: p})
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return tree, nil
}

// ReadMove downloads original bytes only. An export of a native document
// cannot replace the original.
func (v *Volume) ReadMove(ctx context.Context, t Transfer, allow Allow) ([]byte, error) {
	c, err := v.file(ctx, t.ID, t.Revision(), allow)
	if err != nil {
		return nil, err
	}
	it := c.Item
	if it.ParentID != t.ParentID || it.Name != t.Name || it.Size != t.Size {
		return nil, ErrConflict
	}
	if it.Format == "" || it.Version == "" || it.Size < 0 || strings.HasPrefix(it.MIME, "application/vnd.google-apps.") {
		return nil, ErrDenied
	}
	data, err := v.w.Read(ctx, it, it.Size)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != it.Size {
		return nil, ErrConflict
	}
	// The download was not conditional.
	if _, err = v.file(ctx, it.ID, t.Revision(), allow); err != nil {
		return nil, err
	}
	return data, nil
}

// checkedTree rejects even a newly added child before trashing a copied tree.
func (v *Volume) checkedTree(ctx context.Context, tree []Transfer, allow Allow) (Change, error) {
	first := tree[0]
	if first.Folder {
		live, err := v.InspectMove(ctx, first.ID, true, "", allow, len(tree)+1)
		if err != nil {
			return Change{}, err
		}
		if len(live) != len(tree) {
			return Change{}, ErrConflict
		}
		byID := make(map[string]Transfer, len(tree))
		for _, t := range tree {
			byID[t.ID] = t
		}
		for _, t := range live {
			old, ok := byID[t.ID]
			if !ok || t.Path != old.Path || t.ParentID != old.ParentID || t.Folder != old.Folder || t.Revision() != old.Revision() {
				return Change{}, ErrConflict
			}
		}
	}
	c, _, err := v.find(ctx, first.ID, first.Folder, allow)
	if err != nil {
		return Change{}, err
	}
	if c.Item.ParentID != first.ParentID || c.Item.Name != first.Name || c.Item.Revision() != first.Revision() {
		return Change{}, ErrConflict
	}
	return c, nil
}

// TrashMove retires a confirmed copy, never permanently.
func (v *Volume) TrashMove(ctx context.Context, tree []Transfer, allow Allow) (Change, error) {
	end, err := v.begin(ctx)
	if err != nil {
		return Change{}, err
	}
	defer end()
	c, err := v.checkedTree(ctx, tree, allow)
	if err != nil {
		return Change{}, err
	}
	if err = v.w.trash(ctx, c.Item); err != nil {
		return Change{}, err
	}
	c.Item.Removed = true
	return c, nil
}

// Incoming describes one selected item.
type Incoming struct {
	Tree []Transfer
	// Native means that it belongs to this mount and leaves its place in it.
	Native bool
	// Clone means that the provider copies its files, which belong to this mount:
	// they have no Data. See Clones.
	Clone bool
}

// Clones reports whether the provider copies the files of this mount by itself.
// OneDrive does so later, whatever the version is by then, and personal accounts
// ignore how to treat a conflict: its files are read and sent instead.
func (v *Volume) Clones() bool {
	_, ok := v.w.(copier)
	return ok
}

// clone has the provider copy a file. As this cannot depend on its version, it
// is checked before and after.
func (v *Volume) clone(ctx context.Context, t Transfer, parent string, allow Allow) (Item, error) {
	c, err := v.file(ctx, t.ID, t.Revision(), allow)
	if err != nil {
		return Item{}, err
	}
	if c.Item.ParentID != t.ParentID || c.Item.Name != t.Name {
		return Item{}, ErrConflict
	}
	w, ok := v.w.(copier)
	if !ok {
		return Item{}, ErrRejected
	}
	it, err := w.copyFile(ctx, c.Item, parent)
	if err != nil {
		return Item{}, err
	}
	if now, err := v.w.Get(ctx, t.ID); err != nil || now.Revision() != t.Revision() {
		return Item{}, ErrUncertain // Copied, but maybe in another version.
	}
	return it, nil
}

func (v *Volume) destination(ctx context.Context, parent string, allow Allow) (string, string, []string, error) {
	top, below, err := Trail(ctx, v.w, v.mount, parent)
	if err != nil {
		return "", "", nil, err
	}
	names := namesOf(below)
	in := top.ID
	for i, it := range below {
		if !it.Folder || !allow(names[:i+1], true) {
			return "", "", nil, ErrNotFound
		}
		in = it.ID
	}
	return top.ID, in, names, nil
}

// Receive holds the account lock across the collision check and all writes.
// It returns confirmed changes even if the remaining requests fail.
func (v *Volume) Receive(ctx context.Context, parent string, allow Allow, batch []Incoming) ([][]Change, error) {
	end, err := v.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	top, in, names, err := v.destination(ctx, parent, allow)
	if err != nil {
		return nil, err
	}
	names = slices.Clip(names)
	wanted := map[string]bool{}
	for _, src := range batch {
		wanted[strings.ToUpper(src.Tree[0].Name)] = true
		for _, t := range src.Tree {
			below := append(names, strings.Split(t.Path, "/")...)
			if !ValidName(t.Name) || len(below) > maxDepth || !allow(below, t.Folder) {
				return nil, ErrName
			}
			if src.Native && t.ID == in {
				return nil, ErrRejected
			}
		}
	}
	err = v.w.Children(ctx, in, func(items []Item) error {
		for _, it := range items {
			if !wanted[strings.ToUpper(it.Name)] {
				continue
			}
			if it.Removed || v.mount.Skips(it.ID) || !allow(append(names, it.Name), it.Folder) {
				return ErrName
			}
			return ErrExists
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([][]Change, len(batch))
	for i, src := range batch {
		dirs := map[string]string{".": in}
		for _, t := range src.Tree {
			dir := path.Dir(t.Path)
			target := dirs[dir]
			var item Item
			if src.Native {
				c, err := v.checkedTree(ctx, src.Tree, allow)
				if err != nil {
					return out, err
				}
				item = c.Item
			}
			// The provider may have moved a parent since preflight.
			root, id, trail, err := v.destination(ctx, target, allow)
			if err != nil {
				return out, err
			}
			expected := names
			if dir != "." {
				expected = append(names, strings.Split(dir, "/")...)
			}
			if root != top || id != target || !slices.Equal(trail, expected) {
				return out, ErrConflict
			}
			switch {
			case src.Native:
				item, err = v.w.move(ctx, item, target)
			case t.Folder:
				item, err = v.w.createFolder(ctx, target, t.Name)
			case src.Clone:
				item, err = v.clone(ctx, t, target, allow)
			default:
				item, err = v.w.uploadFile(ctx, target, t.Name, "application/octet-stream", t.Data)
			}
			if err != nil {
				return out, err
			}
			size := int64(len(t.Data))
			if src.Clone {
				size = t.Size
			}
			if item.ID == "" || item.Removed || item.ParentID != target || item.Name != t.Name || item.Folder != t.Folder ||
				src.Native && item.ID != t.ID || !src.Native && !t.Folder && item.Size != size {
				return out, ErrUncertain
			}
			out[i] = append(out[i], Change{Folder: top, Item: item})
			if src.Native {
				break
			}
			if item.Folder {
				dirs[t.Path] = item.ID
			}
		}
	}
	return out, nil
}

func (g *google) move(ctx context.Context, it Item, parent string) (Item, error) {
	q := url.Values{"addParents": {parent}, "removeParents": {it.ParentID}, "fields": {googleFields}, "supportsAllDrives": {"true"}}
	var f googleFile
	err := g.send(ctx, http.MethodPatch, g.base+"/files/"+url.PathEscape(it.ID)+"?"+q.Encode(), http.Header{"Content-Type": {jsonType}}, []byte("{}"), &f)
	return f.item(), err
}

func (o *onedrive) move(ctx context.Context, it Item, parent string) (Item, error) {
	body, _ := json.Marshal(map[string]any{"parentReference": map[string]string{"id": parent}})
	var d driveItem
	err := o.send(ctx, http.MethodPatch, o.path(it.ID), ifMatch(it, http.Header{"Content-Type": {jsonType}}), body, &d)
	return d.item(), err
}

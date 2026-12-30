package index

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// PreviewItem is an item found in a folder that is not mounted yet.
type PreviewItem struct {
	Path     string
	Folder   bool
	Excluded bool // Hidden, with all it contains.
}

var errPreviewFull = errors.New("preview limit reached")

// Preview lists what a cloud mount would hold, breadth first, applying the
// same exclusions as the index. Nothing is stored. Excluded folders are listed
// but not read. complete is false if the limit was reached.
func Preview(ctx context.Context, c cloud.Connector, root manifest.Root, limit int) (out []PreviewItem, complete bool, err error) {
	type dir struct {
		id    string
		names []string
	}
	first := root.Mount().FolderID
	queue, seen := []dir{{first, nil}}, map[string]bool{first: true}
	for len(queue) > 0 {
		d := queue[0]
		queue = queue[1:]
		err := c.Children(ctx, d.id, func(items []cloud.Item) error {
			for _, it := range items {
				if it.Removed || seen[it.ID] {
					continue
				}
				if len(out) == limit {
					return errPreviewFull
				}
				seen[it.ID] = true
				names := append(slices.Clip(d.names), it.Name)
				p := PreviewItem{Path: manifest.Join(root.Path, strings.Join(names, "/")), Folder: it.Folder,
					Excluded: root.Mount().Skips(it.ID) || HiddenItem(root, names, it.Folder)}
				out = append(out, p)
				if it.Folder && !p.Excluded {
					queue = append(queue, dir{it.ID, names})
				}
			}
			return nil
		})
		if errors.Is(err, errPreviewFull) {
			return out, false, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
	return out, true, nil
}

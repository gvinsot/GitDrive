package cloud

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type onedrive struct {
	*client
	drive string
}

const graphFields = "id,name,size,cTag,eTag,webUrl,parentReference,file,folder,package,remoteItem,deleted,root,lastModifiedDateTime"

type driveItem struct {
	ID, Name, CTag, ETag, WebURL string
	Size                         *int64
	LastModifiedDateTime         time.Time
	ParentReference              struct{ ID string }
	File                         *struct{ MimeType string }
	// Facets matter by their presence only.
	Folder, Package, RemoteItem, Deleted, Root *struct{}
}

func (d *driveItem) item() Item {
	it := Item{ID: d.ID, ParentID: d.ParentReference.ID, Name: d.Name, Folder: d.Folder != nil || d.Root != nil,
		Removed: d.Deleted != nil || d.RemoteItem != nil, Size: -1, Modified: d.LastModifiedDateTime, URL: d.WebURL, ETag: d.ETag}
	if d.Root != nil {
		it.ParentID = "" // Personal accounts may give it one, which cannot be opened.
	}
	if it.Folder {
		return it
	}
	if d.Size != nil {
		it.Size = *d.Size
	}
	// cTag follows the content, eTag also changes with the metadata.
	it.Version = strings.Trim(d.CTag, `"`)
	mime := ""
	if d.File != nil {
		mime = d.File.MimeType
	}
	it.Extension, it.Format = format(d.Name, mime)
	if d.File == nil { // A OneNote package, for instance.
		it.Format = ""
	}
	return it
}

func (o *onedrive) root() string {
	if o.drive == "" {
		return o.base + "/me/drive"
	}
	return o.base + "/drives/" + url.PathEscape(o.drive)
}

func (o *onedrive) path(id string) string {
	if id == "root" {
		return o.root() + "/root"
	}
	return o.root() + "/items/" + url.PathEscape(id)
}

func (o *onedrive) Get(ctx context.Context, id string) (Item, error) {
	var d driveItem
	if err := o.json(ctx, o.path(id)+"?$select="+graphFields, &d); err != nil {
		return Item{}, err
	}
	return d.item(), nil
}

type graphPage struct {
	Value     []driveItem
	NextLink  string `json:"@odata.nextLink"`
	DeltaLink string `json:"@odata.deltaLink"`
}

func (o *onedrive) Children(ctx context.Context, id string, fn func([]Item) error) error {
	for next := o.path(id) + "/children?$top=200&$select=" + graphFields; next != ""; {
		var page graphPage
		if err := o.json(ctx, next, &page); err != nil {
			return err
		}
		items := make([]Item, len(page.Value))
		for i := range page.Value {
			items[i] = page.Value[i].item()
			items[i].ParentID = id
		}
		if err := fn(items); err != nil {
			return err
		}
		next = page.NextLink
	}
	return nil
}

func (o *onedrive) Cursor(ctx context.Context) (string, error) {
	_, next, err := o.Changes(ctx, o.root()+"/root/delta?token=latest")
	return next, err
}

// Changes follows the delta feed. Its cursor is the address given by Graph.
func (o *onedrive) Changes(ctx context.Context, cursor string) ([]Item, string, error) {
	var items []Item
	for {
		var page graphPage
		if err := o.json(ctx, cursor, &page); err != nil {
			var api *apiError
			if errors.As(err, &api) && (api.status == http.StatusGone || api.status == http.StatusBadRequest) {
				err = ErrCursorInvalid
			}
			return nil, "", err
		}
		for i := range page.Value {
			if page.Value[i].Root == nil {
				items = append(items, page.Value[i].item())
			}
		}
		if page.NextLink == "" {
			if page.DeltaLink == "" {
				return nil, "", errors.New("cloud: change feed without cursor")
			}
			return items, page.DeltaLink, nil
		}
		cursor = page.NextLink
	}
}

// content is the address of the content of a file, or of one of its versions.
func (o *onedrive) content(it Item) string {
	if it.past != "" {
		return o.path(it.ID) + "/versions/" + url.PathEscape(it.past) + "/content"
	}
	return o.path(it.ID) + "/content"
}

func (o *onedrive) Read(ctx context.Context, it Item, limit int64) ([]byte, error) {
	return o.bytes(ctx, o.content(it), limit)
}

func (o *onedrive) Stream(ctx context.Context, it Item, offset int64) (io.ReadCloser, error) {
	return o.stream(ctx, o.content(it), offset)
}

func (o *onedrive) Identity(ctx context.Context) (string, string, error) {
	var out struct {
		ID    string
		Owner struct {
			User struct{ DisplayName, Email string }
		}
	}
	err := o.json(ctx, o.root()+"?$select=id,owner", &out)
	name := out.Owner.User.DisplayName
	if out.Owner.User.Email != "" {
		name = out.Owner.User.Email
	}
	return name, out.ID, err
}

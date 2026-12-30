package cloud

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type google struct{ *client }

const (
	googleFolder   = "application/vnd.google-apps.folder"
	googleShortcut = "application/vnd.google-apps.shortcut"
	googleFields   = "id,name,mimeType,parents,trashed,size,modifiedTime,headRevisionId,md5Checksum,webViewLink,capabilities/canDownload"
	googleMedia    = "?alt=media&supportsAllDrives=true"
	// maxExport is the limit of files.export.
	maxExport = 10 << 20
)

// googleExports maps native documents to their display extension, the format
// they are read in, and its MIME type.
var googleExports = map[string][3]string{
	"application/vnd.google-apps.document":     {"gdoc", "docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
	"application/vnd.google-apps.spreadsheet":  {"gsheet", "xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
	"application/vnd.google-apps.presentation": {"gslides", "txt", "text/plain"},
}

type googleFile struct {
	ID, Name, MimeType, Size, HeadRevisionID, Md5Checksum, WebViewLink string
	Parents                                                            []string
	Trashed                                                            bool
	ModifiedTime                                                       time.Time
	Capabilities                                                       struct{ CanDownload *bool }
}

func (f *googleFile) item() Item {
	it := Item{ID: f.ID, Name: f.Name, Folder: f.MimeType == googleFolder, Size: -1,
		Removed: f.Trashed || f.MimeType == googleShortcut, Modified: f.ModifiedTime, URL: f.WebViewLink, MIME: f.MimeType}
	if len(f.Parents) > 0 {
		it.ParentID = f.Parents[0]
	}
	if it.Folder {
		return it
	}
	if n, err := strconv.ParseInt(f.Size, 10, 64); err == nil {
		it.Size = n
	}
	if e, ok := googleExports[f.MimeType]; ok {
		it.Extension, it.Format = e[0], e[1]
		it.Size = -1 // The size of the export is unknown.
	} else if !strings.HasPrefix(f.MimeType, "application/vnd.google-apps.") {
		it.Extension, it.Format = format(f.Name, f.MimeType)
	}
	if ok := f.Capabilities.CanDownload; ok != nil && !*ok {
		it.Format = ""
	}
	switch {
	case f.HeadRevisionID != "":
		it.Version = f.HeadRevisionID
	case f.Md5Checksum != "":
		it.Version = "md5-" + f.Md5Checksum
	default:
		// Native documents expose no content revision to readers.
		it.Version = googleDate(f.ModifiedTime)
	}
	return it
}

func googleDate(t time.Time) string { return "m-" + t.UTC().Format("20060102T150405.000Z") }

// media is the address of the content of a file, or of one of its versions.
func (g *google) media(it Item) string {
	if it.past != "" {
		return g.base + "/files/" + url.PathEscape(it.ID) + "/revisions/" + url.PathEscape(it.past) + "?alt=media"
	}
	return g.base + "/files/" + url.PathEscape(it.ID) + googleMedia
}

func (g *google) Get(ctx context.Context, id string) (Item, error) {
	var f googleFile
	q := url.Values{"fields": {googleFields}, "supportsAllDrives": {"true"}}
	if err := g.json(ctx, g.base+"/files/"+url.PathEscape(id)+"?"+q.Encode(), &f); err != nil {
		return Item{}, err
	}
	return f.item(), nil
}

func (g *google) Children(ctx context.Context, id string, fn func([]Item) error) error {
	quoted := strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(id)
	q := url.Values{"q": {"'" + quoted + "' in parents and trashed = false"}, "pageSize": {"1000"},
		"fields": {"nextPageToken,incompleteSearch,files(" + googleFields + ")"}}
	for {
		var page struct {
			NextPageToken    string
			IncompleteSearch bool
			Files            []googleFile
		}
		if err := g.json(ctx, g.base+"/files?"+q.Encode(), &page); err != nil {
			return err
		}
		if page.IncompleteSearch {
			return errors.New("cloud: Google returned an incomplete listing")
		}
		items := make([]Item, len(page.Files))
		for i := range page.Files {
			items[i] = page.Files[i].item()
			items[i].ParentID = id
		}
		if err := fn(items); err != nil {
			return err
		}
		if page.NextPageToken == "" {
			return nil
		}
		q.Set("pageToken", page.NextPageToken)
	}
}

func (g *google) Cursor(ctx context.Context) (string, error) {
	var out struct{ StartPageToken string }
	err := g.json(ctx, g.base+"/changes/startPageToken", &out)
	if err == nil && out.StartPageToken == "" {
		err = errors.New("cloud: no start page token")
	}
	return out.StartPageToken, err
}

func (g *google) Changes(ctx context.Context, cursor string) ([]Item, string, error) {
	var items []Item
	for {
		q := url.Values{"pageToken": {cursor}, "pageSize": {"1000"}, "includeRemoved": {"true"},
			"fields": {"nextPageToken,newStartPageToken,changes(changeType,fileId,removed,file(" + googleFields + "))"}}
		var page struct {
			NextPageToken, NewStartPageToken string
			Changes                          []struct {
				ChangeType, FileID string
				Removed            bool
				File               *googleFile
			}
		}
		if err := g.json(ctx, g.base+"/changes?"+q.Encode(), &page); err != nil {
			var api *apiError
			if errors.As(err, &api) && (api.status == http.StatusBadRequest || api.status == http.StatusNotFound || api.status == http.StatusGone) {
				err = ErrCursorInvalid
			}
			return nil, "", err
		}
		for _, c := range page.Changes {
			switch {
			case c.FileID == "":
			case c.Removed || c.File == nil:
				items = append(items, Item{ID: c.FileID, Removed: true})
			default:
				items = append(items, c.File.item())
			}
		}
		if page.NextPageToken == "" {
			if page.NewStartPageToken == "" {
				return nil, "", errors.New("cloud: change feed without cursor")
			}
			return items, page.NewStartPageToken, nil
		}
		cursor = page.NextPageToken
	}
}

func (g *google) Read(ctx context.Context, it Item, limit int64) ([]byte, error) {
	if e, ok := googleExports[it.MIME]; ok {
		if it.past != "" {
			return g.readPast(ctx, it, e[2])
		}
		return g.bytes(ctx, g.base+"/files/"+url.PathEscape(it.ID)+"/export?"+url.Values{"mimeType": {e[2]}}.Encode(), maxExport)
	}
	return g.bytes(ctx, g.media(it), limit)
}

func (g *google) Stream(ctx context.Context, it Item, offset int64) (io.ReadCloser, error) {
	return g.stream(ctx, g.media(it), offset)
}

func (g *google) Identity(ctx context.Context) (string, string, error) {
	var out struct{ User struct{ EmailAddress string } }
	err := g.json(ctx, g.base+"/about?fields=user(emailAddress)", &out)
	return out.User.EmailAddress, "", err
}

package cloud

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gvinsot/GitDrive/internal/manifest"
)

// GoogleExport serves the former versions of native documents. Variable only so
// that tests can replace it.
var GoogleExport = "https://docs.google.com"

// Version is a content that a file has, or had. A connector reads its item as
// that of the file.
type Version struct {
	Item
	Author string // Display name, empty if unknown.
}

// ReadVersion returns the content of a version. It returns ErrConflict if the
// current one was replaced meanwhile, as another content may have been read.
func ReadVersion(ctx context.Context, c Connector, v Version, limit int64) ([]byte, error) {
	data, err := c.Read(ctx, v.Item, limit)
	if err != nil || v.past != "" {
		return data, err
	}
	now, err := c.Get(ctx, v.ID)
	if err != nil {
		return nil, err
	}
	if now.Removed || now.Version != v.Version {
		return nil, ErrConflict
	}
	return data, nil
}

// File returns a file of a mounted folder. It returns ErrNotFound if it is not
// inside, or if allow refuses it.
func File(ctx context.Context, c Connector, m *manifest.Mount, id string, allow Allow) (Item, error) {
	_, below, err := Trail(ctx, c, m, id)
	if err != nil {
		return Item{}, err
	}
	if len(below) == 0 || below[len(below)-1].Folder || !allow(namesOf(below), false) {
		return Item{}, ErrNotFound
	}
	return below[len(below)-1], nil
}

type googleRevision struct {
	ID, Size          string
	ModifiedTime      time.Time
	LastModifyingUser struct{ DisplayName string }
	ExportLinks       map[string]string
}

// Versions lists what Google still holds: it erases most of the old versions of
// ordinary files, and may skip some of those of native documents.
func (g *google) Versions(ctx context.Context, it Item) ([]Version, error) {
	var list []googleRevision
	q := url.Values{"pageSize": {"1000"}, "fields": {"nextPageToken,revisions(id,modifiedTime,size,lastModifyingUser(displayName))"}}
	for {
		var page struct {
			NextPageToken string
			Revisions     []googleRevision
		}
		if err := g.json(ctx, g.base+"/files/"+url.PathEscape(it.ID)+"/revisions?"+q.Encode(), &page); err != nil {
			return nil, contentError(err)
		}
		list = append(list, page.Revisions...)
		if page.NextPageToken == "" {
			break
		}
		q.Set("pageToken", page.NextPageToken)
	}
	// Their order is not documented: the oldest come first in practice.
	slices.Reverse(list)
	slices.SortStableFunc(list, func(a, b googleRevision) int { return b.ModifiedTime.Compare(a.ModifiedTime) })

	out := []Version{{Item: it}}
	_, native := googleExports[it.MIME]
	head := slices.IndexFunc(list, func(r googleRevision) bool { return r.ID == it.Version })
	if head < 0 && len(list) > 0 && (native || strings.HasPrefix(it.Version, "md5-")) {
		head = 0 // Nothing names the current revision.
	}
	for i, r := range list {
		if i == head {
			out[0].Author = r.LastModifyingUser.DisplayName
			continue
		}
		v := Version{Item: it, Author: r.LastModifyingUser.DisplayName}
		v.past, v.Modified, v.Size, v.ETag = r.ID, r.ModifiedTime, -1, ""
		if n, err := strconv.ParseInt(r.Size, 10, 64); err == nil {
			v.Size = n
		}
		// The same as when it was the current one, so that citations stay valid.
		if v.Version = r.ID; native {
			v.Version = googleDate(r.ModifiedTime)
		}
		out = append(out, v)
	}
	return out, nil
}

// readPast exports a former version of a native document.
func (g *google) readPast(ctx context.Context, it Item, mime string) ([]byte, error) {
	var r googleRevision
	if err := g.json(ctx, g.base+"/files/"+url.PathEscape(it.ID)+"/revisions/"+url.PathEscape(it.past)+"?fields=exportLinks", &r); err != nil {
		return nil, contentError(err)
	}
	link := r.ExportLinks[mime]
	if link == "" {
		return nil, ErrForbidden
	}
	exporter := *g.client // Sends the token to this host only.
	exporter.base = GoogleExport
	return exporter.bytes(ctx, link, maxExport)
}

// Versions lists what OneDrive holds, newest first as Graph returns them. How
// many it keeps depends on the settings of the drive.
func (o *onedrive) Versions(ctx context.Context, it Item) ([]Version, error) {
	out := []Version{{Item: it}}
	first := true
	for next := o.path(it.ID) + "/versions"; next != ""; {
		var page struct {
			Value []struct {
				ID                   string
				Size                 *int64
				LastModifiedDateTime time.Time
				LastModifiedBy       struct{ User struct{ DisplayName string } }
			}
			NextLink string `json:"@odata.nextLink"`
		}
		if err := o.json(ctx, next, &page); err != nil {
			return nil, contentError(err)
		}
		for _, d := range page.Value {
			if first { // The current one, whose content is only given by the file.
				out[0].Author, first = d.LastModifiedBy.User.DisplayName, false
				continue
			}
			v := Version{Item: it, Author: d.LastModifiedBy.User.DisplayName}
			v.past, v.Version, v.Modified, v.Size, v.ETag = d.ID, "v-"+d.ID, d.LastModifiedDateTime, -1, ""
			if d.Size != nil {
				v.Size = *d.Size
			}
			out = append(out, v)
		}
		next = page.NextLink
	}
	return out, nil
}

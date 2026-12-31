package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/oauth2"

	"github.com/gvinsot/GitDrive/internal/extract"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// Errors of the changes, shown to the owner and to assistants.
var (
	ErrReadOnly = errors.New("ce compte n'est connecté qu'en lecture : le propriétaire doit le reconnecter en autorisant l'écriture")
	ErrExists   = errors.New("un élément porte déjà ce nom")
	ErrConflict = errors.New("cet élément a changé depuis sa lecture")
	ErrLocked   = errors.New("ce fichier est verrouillé, probablement ouvert dans une application")
	ErrName     = errors.New("ce nom n'est pas permis dans ce dossier")
	ErrNotText  = errors.New("seul un fichier texte peut être modifié")
	ErrDenied   = errors.New("le fournisseur refuse cette modification : droits insuffisants sur cet élément")
	ErrRejected = errors.New("le fournisseur refuse cette demande, probablement à cause du nom")
	ErrQuota    = errors.New("l'espace de stockage du drive est plein")
	ErrNotEmpty = errors.New("ce dossier n'est pas vide")
	ErrSameName = errors.New("cet élément porte déjà ce nom")
	ErrTooMany  = errors.New("ce dossier contient trop de sous-dossiers pour être vérifié : les supprimer d'abord, un par un")
	// ErrHolds means that a folder holds something that the caller cannot see.
	// Assistants are not told so; for the owner, it is a folder left out of the mount.
	ErrHolds = errors.New("ce dossier contient un dossier exclu de l'espace, qui serait supprimé avec lui : le supprimer depuis le drive, ou changer d'abord les dossiers exclus")
	// ErrUncertain means that the request was sent, but not its outcome received.
	ErrUncertain = errors.New("le fournisseur n'a pas confirmé la modification : vérifier le dossier avant de recommencer")
)

// writer changes one drive. It is only reachable through a Volume, which
// confines it to a mounted folder.
type writer interface {
	Connector
	create(ctx context.Context, parent, name string, content []byte) (Item, error)
	createFolder(ctx context.Context, parent, name string) (Item, error)
	uploadFile(ctx context.Context, parent, name, kind string, content []byte) (Item, error)
	// replace and trash apply to an item just returned by Get.
	replace(ctx context.Context, it Item, content []byte) (Item, error)
	trash(ctx context.Context, it Item) error
	move(ctx context.Context, it Item, parent string) (Item, error)
	rename(ctx context.Context, it Item, name string) (Item, error)
}

// copier is a writer whose provider copies a file at once, without sending its
// content back and forth. The copy keeps its name.
type copier interface {
	copyFile(ctx context.Context, it Item, parent string) (Item, error)
}

// Revision identifies a version of the content of a file. The format is part
// of it: it decides how bytes are read.
func (it Item) Revision() string { return shortHash(it.Version+"\x00"+it.Format, 24) }

const maxDepth = 200

// Trail returns the folder of a mount, and the items from it down to id, last.
// It returns ErrNotFound unless id is that folder or is inside, and not in a
// folder left out of the mount.
func Trail(ctx context.Context, c Connector, m *manifest.Mount, id string) (top Item, below []Item, err error) {
	if top, err = c.Get(ctx, m.FolderID); err != nil {
		return Item{}, nil, err
	}
	if top.Removed || !top.Folder {
		return Item{}, nil, ErrNotFound
	}
	for id != m.FolderID && id != top.ID {
		at, err := c.Get(ctx, id)
		if err != nil {
			return Item{}, nil, err
		}
		below = append(below, at)
		if at.ParentID == "" || at.Removed || m.Skips(at.ID) || len(below) > maxDepth {
			return Item{}, nil, ErrNotFound
		}
		id = at.ParentID
	}
	slices.Reverse(below)
	return top, below, nil
}

// Volume is a mounted folder that can be changed. Each change first checks
// with the provider that its target is inside the folder.
type Volume struct {
	w     writer
	mount *manifest.Mount
	lock  chan struct{} // Shared by the volumes of an account.
}

// Allow reports whether an item may be seen and changed. names leads to it
// from the mounted folder.
type Allow func(names []string, folder bool) bool

// Change is the outcome of a change: the item, the names that lead to it from
// the mounted folder, and the identifier of that folder.
type Change struct {
	Folder string
	Item   Item
	Names  []string // Not set by moves.
}

// begin serializes the changes of an account, as Google has no way to make a
// change conditional on the version of the file.
func (v *Volume) begin(ctx context.Context) (end func(), err error) {
	select {
	case v.lock <- struct{}{}:
		return func() { <-v.lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func namesOf(items []Item) []string {
	names := make([]string, len(items))
	for i, it := range items {
		names[i] = it.Name
	}
	return names
}

// CreateFile creates a text file in a folder.
func (v *Volume) CreateFile(ctx context.Context, parent, name string, content []byte, allow Allow) (Change, error) {
	return v.create(ctx, parent, name, false, allow, func(id string) (Item, error) { return v.w.create(ctx, id, name, content) })
}

// CreateFolder creates an empty folder in another one.
func (v *Volume) CreateFolder(ctx context.Context, parent, name string, allow Allow) (Change, error) {
	return v.create(ctx, parent, name, true, allow, func(id string) (Item, error) { return v.w.createFolder(ctx, id, name) })
}

func (v *Volume) create(ctx context.Context, parent, name string, folder bool, allow Allow, do func(parent string) (Item, error)) (Change, error) {
	end, err := v.begin(ctx)
	if err != nil {
		return Change{}, err
	}
	defer end()
	top, below, err := Trail(ctx, v.w, v.mount, parent)
	if err != nil {
		return Change{}, err
	}
	in, names := top.ID, namesOf(below)
	if len(below) > 0 {
		last := below[len(below)-1]
		if !last.Folder || !allow(names, true) {
			return Change{}, ErrNotFound
		}
		in = last.ID
	}
	if !ValidName(name) || !allow(append(slices.Clone(names), name), folder) {
		return Change{}, ErrName
	}
	if err := v.vacant(ctx, in, names, name, "", allow); err != nil {
		return Change{}, err
	}
	it, err := do(in)
	if err != nil {
		return Change{}, err
	}
	it.ParentID = in
	return Change{top.ID, it, append(names, it.Name)}, nil
}

// vacant checks that no other item of a folder than except has a name. names
// leads to the folder. Google accepts homonyms, OneDrive ignores case.
func (v *Volume) vacant(ctx context.Context, folder string, names []string, name, except string, allow Allow) error {
	return v.w.Children(ctx, folder, func(items []Item) error {
		for _, it := range items {
			if it.Removed || it.ID == except || !strings.EqualFold(it.Name, name) {
				continue
			}
			if v.mount.Skips(it.ID) || !allow(append(slices.Clone(names), it.Name), it.Folder) {
				return ErrName // Without revealing that it exists.
			}
			return ErrExists
		}
		return nil
	})
}

// find returns a file or a folder inside of the mounted folder, and the names
// that lead to it.
func (v *Volume) find(ctx context.Context, id string, folder bool, allow Allow) (Change, []string, error) {
	top, below, err := Trail(ctx, v.w, v.mount, id)
	if err != nil {
		return Change{}, nil, err
	}
	if len(below) == 0 {
		return Change{}, nil, ErrNotFound
	}
	it, names := below[len(below)-1], namesOf(below)
	if it.Folder != folder || !allow(names, folder) {
		return Change{}, nil, ErrNotFound
	}
	return Change{top.ID, it, names}, names, nil
}

// file finds a file in its expected version.
func (v *Volume) file(ctx context.Context, id, revision string, allow Allow) (Change, error) {
	c, _, err := v.find(ctx, id, false, allow)
	if err != nil {
		return Change{}, err
	}
	if c.Item.Revision() != revision {
		return Change{}, ErrConflict
	}
	return c, nil
}

// Replace gives a text file the content that edit returns for the current one.
func (v *Volume) Replace(ctx context.Context, id, revision string, edit func(old []byte) []byte, allow Allow) (Change, error) {
	end, err := v.begin(ctx)
	if err != nil {
		return Change{}, err
	}
	defer end()
	c, err := v.file(ctx, id, revision, allow)
	if err != nil {
		return Change{}, err
	}
	if !Editable(c.Item) {
		return Change{}, ErrNotText
	}
	// The extension proves nothing: a binary file must not be lost.
	old, err := v.w.Read(ctx, c.Item, extract.MaxFileSize)
	if errors.Is(err, ErrTooLarge) || err == nil && !extract.IsText(old) {
		return Change{}, ErrNotText
	}
	if errors.Is(err, ErrForbidden) {
		return Change{}, ErrDenied
	}
	if err != nil {
		return Change{}, err
	}
	content := edit(old)
	if bytes.Equal(old, content) {
		return c, nil
	}
	parent := c.Item.ParentID
	// Reading took time: check the version again, just before the change.
	if c, err = v.file(ctx, id, revision, allow); err != nil {
		return Change{}, err
	}
	if c.Item, err = v.w.replace(ctx, c.Item, content); err != nil {
		return Change{}, err
	}
	c.Item.ParentID = parent
	return c, nil
}

// Rename gives another name to an item, that stays in its folder with all it
// holds. check accepts what is about to be renamed: the file itself, or the files
// found in the folder. As exclusions apply to paths, a new name must not reveal
// what a folder holds, nor hide it: it returns ErrHolds if something in it is
// refused by allow already, and ErrName if something would be.
func (v *Volume) Rename(ctx context.Context, id string, folder bool, name string, allow Allow, check func(files []Item) error) (Change, error) {
	end, err := v.begin(ctx)
	if err != nil {
		return Change{}, err
	}
	defer end()
	c, names, err := v.find(ctx, id, folder, allow)
	if err != nil {
		return Change{}, err
	}
	if c.Item.Name == name {
		return Change{}, ErrSameName
	}
	last := len(names) - 1
	renamed := func(names []string) []string {
		names = slices.Clone(names)
		names[last] = name
		return names
	}
	if !ValidName(name) || !allow(renamed(names), folder) {
		return Change{}, ErrName
	}
	files := []Item{c.Item}
	if folder {
		hides := false
		files, err = v.inspect(ctx, id, names, true, func(names []string, folder bool) bool {
			seen := allow(names, folder)
			hides = seen && !allow(renamed(names), folder)
			return seen && !hides
		})
		if hides {
			return Change{}, ErrName
		}
		if err != nil {
			return Change{}, err
		}
	}
	if err := check(files); err != nil {
		return Change{}, err
	}
	if err := v.vacant(ctx, c.Item.ParentID, names[:last], name, c.Item.ID, allow); err != nil {
		return Change{}, err
	}
	// Reading took time: check again where and what it is, just before the change.
	now, trail, err := v.find(ctx, id, folder, allow)
	if err != nil {
		return Change{}, err
	}
	if !slices.Equal(trail, names) || now.Item.ParentID != c.Item.ParentID || now.Item.Revision() != c.Item.Revision() {
		return Change{}, ErrConflict
	}
	it, err := v.w.rename(ctx, now.Item, name)
	if err != nil {
		return Change{}, err
	}
	if it.ID != now.Item.ID || it.Removed || it.Name != name || it.Folder != folder || it.ParentID != now.Item.ParentID {
		return Change{}, ErrUncertain
	}
	return Change{now.Folder, it, renamed(names)}, nil
}

// Trash moves a file to the trash of the drive.
func (v *Volume) Trash(ctx context.Context, id, revision string, allow Allow) (Change, error) {
	end, err := v.begin(ctx)
	if err != nil {
		return Change{}, err
	}
	defer end()
	c, err := v.file(ctx, id, revision, allow)
	if err != nil {
		return Change{}, err
	}
	if err := v.w.trash(ctx, c.Item); err != nil {
		return Change{}, err
	}
	c.Item.Removed = true
	return c, nil
}

// TrashTree moves a folder to the trash of the drive, with all it holds, for the
// owner. Its content is not read, but it returns ErrHolds if a folder left out
// of the mount, which the owner does not see here either, is inside.
func (v *Volume) TrashTree(ctx context.Context, id string) (Change, error) {
	return v.trashFolder(ctx, id, func([]string, bool) bool { return true }, func(it Item, _ []string) error {
		for _, f := range v.mount.ExcludeFolders {
			// From the folder up: there are few of them, not always inside.
			at := f.ID
			for depth := 0; at != "" && depth < maxDepth; depth++ {
				up, err := v.w.Get(ctx, at)
				if errors.Is(err, ErrNotFound) || err == nil && up.Removed {
					break
				}
				if err != nil {
					return err
				}
				if at = up.ParentID; strings.EqualFold(at, it.ID) {
					return ErrHolds
				}
			}
		}
		return nil
	})
}

// TrashFolder moves a folder to the trash of the drive. It returns ErrHolds if
// something in it is left out of the mount or refused by allow and, unless
// recursive is true, ErrNotEmpty if it holds anything.
func (v *Volume) TrashFolder(ctx context.Context, id string, recursive bool, allow Allow) (Change, error) {
	return v.trashSeen(ctx, id, recursive, allow, func([]Item) error { return nil })
}

// TrashExact is TrashFolder for a folder deleted with all it holds, if check
// accepts the files found in it.
func (v *Volume) TrashExact(ctx context.Context, id string, allow Allow, check func(files []Item) error) (Change, error) {
	return v.trashSeen(ctx, id, true, allow, check)
}

func (v *Volume) trashSeen(ctx context.Context, id string, recursive bool, allow Allow, accept func(files []Item) error) (Change, error) {
	return v.trashFolder(ctx, id, allow, func(_ Item, names []string) error {
		files, err := v.inspect(ctx, id, names, recursive, allow)
		if err == nil {
			err = accept(files)
		}
		if err != nil {
			return err
		}
		// Reading took time: the folder may have been moved meanwhile.
		_, _, err = v.find(ctx, id, true, allow)
		return err
	})
}

func (v *Volume) trashFolder(ctx context.Context, id string, allow Allow, check func(it Item, names []string) error) (Change, error) {
	end, err := v.begin(ctx)
	if err != nil {
		return Change{}, err
	}
	defer end()
	c, names, err := v.find(ctx, id, true, allow)
	if err != nil {
		return Change{}, err
	}
	if err := check(c.Item, names); err != nil {
		return Change{}, err
	}
	if err := v.w.trash(ctx, c.Item); err != nil {
		return Change{}, err
	}
	c.Item.Removed = true
	return c, nil
}

// maxInspected bounds the folders read before one is deleted, to answer in time.
const maxInspected = 100

// inspect checks all that a folder holds, and returns its files. Shortcuts are
// not followed.
func (v *Volume) inspect(ctx context.Context, id string, names []string, recursive bool, allow Allow) (files []Item, err error) {
	type dir struct {
		id    string
		names []string
	}
	empty, queue := true, []dir{{id, names}}
	for read := 0; len(queue) > 0; read++ {
		if read == maxInspected {
			return nil, ErrTooMany
		}
		d := queue[0]
		queue = queue[1:]
		err := v.w.Children(ctx, d.id, func(items []Item) error {
			for _, it := range items {
				empty = false
				below := append(slices.Clone(d.names), it.Name)
				if v.mount.Skips(it.ID) || !allow(below, it.Folder) {
					return ErrHolds
				}
				switch {
				case it.Removed:
				case it.Folder:
					queue = append(queue, dir{it.ID, below})
				default:
					files = append(files, it)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if !empty && !recursive {
			return nil, ErrNotEmpty
		}
	}
	return files, nil
}

// Editable reports whether a file may be a text. Google documents are not:
// replacing them with their extracted text would lose their formatting.
func Editable(it Item) bool {
	return !it.Folder && it.Format != "" && googleExports[it.MIME][0] == "" && extract.Textual(it.Format)
}

// ValidName reports whether a new item may have this name in every storage.
// The strictest one, OneDrive, sets the rule.
func ValidName(name string) bool {
	return name != "" && len(name) <= 200 && utf8.ValidString(name) && strings.TrimSpace(name) == name &&
		!strings.HasSuffix(name, ".") && !strings.HasPrefix(name, "~$") && !strings.ContainsAny(name, `"*:<>?/\|`) &&
		manifest.ValidatePath("/"+name) == nil
}

// send issues a request that changes the drive. Unlike a read, it is only
// repeated when the provider said that it did nothing.
func (c *client) send(ctx context.Context, method, target string, header http.Header, body []byte, out any) error {
	if !strings.HasPrefix(target, c.base+"/") && (c.upload == "" || !strings.HasPrefix(target, c.upload+"/")) {
		return errors.New("cloud: refusing to send a token to another host")
	}
	for attempt := 1; ; attempt++ {
		res, err := c.once(ctx, method, target, header, body)
		if err == nil {
			defer res.Body.Close()
			if out != nil && json.NewDecoder(io.LimitReader(res.Body, maxJSON)).Decode(out) != nil {
				return ErrUncertain
			}
			return nil
		}
		var api *apiError
		if !errors.As(err, &api) {
			if errors.Is(err, ErrRevoked) || errors.Is(err, ErrToken) {
				return err // Nothing was sent.
			}
			return ErrUncertain
		}
		if !api.limited() {
			return api.refusal()
		}
		wait := max(RetryUnit<<attempt, api.after)
		if attempt == 3 || wait > 10*time.Second {
			return &RateLimitError{After: max(wait, 30*RetryUnit)}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// refusal explains why a change was refused.
func (e *apiError) refusal() error {
	switch {
	case e.status == http.StatusInsufficientStorage || e.reason == "storageQuotaExceeded" || e.reason == "quotaLimitReached":
		return ErrQuota
	case e.reason == "nameAlreadyExists":
		return ErrExists
	case e.status == http.StatusNotFound:
		return ErrNotFound
	case e.status == http.StatusConflict || e.status == http.StatusPreconditionFailed:
		return ErrConflict
	case e.status == http.StatusLocked:
		return ErrLocked
	case e.status == http.StatusUnauthorized || e.status == http.StatusForbidden:
		return ErrDenied
	case e.status >= 400 && e.status < 500 && e.status != http.StatusRequestTimeout:
		return ErrRejected
	}
	return ErrUncertain
}

const jsonType = "application/json; charset=UTF-8"

// textType gives the media type of a new text file.
func textType(name string) string {
	switch extract.Ext(name) {
	case "md", "markdown":
		return "text/markdown"
	case "csv":
		return "text/csv"
	case "json":
		return "application/json"
	}
	return "text/plain"
}

func (g *google) create(ctx context.Context, parent, name string, content []byte) (Item, error) {
	return g.uploadFile(ctx, parent, name, textType(name), content)
}

func (g *google) uploadFile(ctx context.Context, parent, name, kind string, content []byte) (Item, error) {
	meta, _ := json.Marshal(map[string]any{"name": name, "parents": []string{parent}, "mimeType": kind})
	var body bytes.Buffer
	parts := multipart.NewWriter(&body)
	for _, p := range []struct {
		kind string
		data []byte
	}{{jsonType, meta}, {kind, content}} {
		w, err := parts.CreatePart(textproto.MIMEHeader{"Content-Type": {p.kind}})
		if err != nil {
			return Item{}, err
		}
		_, _ = w.Write(p.data) // A buffer never fails.
	}
	_ = parts.Close()
	var f googleFile
	q := url.Values{"uploadType": {"multipart"}, "fields": {googleFields}, "supportsAllDrives": {"true"}}
	err := g.send(ctx, http.MethodPost, g.upload+"/files?"+q.Encode(),
		http.Header{"Content-Type": {"multipart/related; boundary=" + parts.Boundary()}}, body.Bytes(), &f)
	return f.item(), err
}

func (g *google) createFolder(ctx context.Context, parent, name string) (Item, error) {
	body, _ := json.Marshal(map[string]any{"name": name, "parents": []string{parent}, "mimeType": googleFolder})
	var f googleFile
	q := url.Values{"fields": {googleFields}, "supportsAllDrives": {"true"}}
	err := g.send(ctx, http.MethodPost, g.base+"/files?"+q.Encode(), http.Header{"Content-Type": {jsonType}}, body, &f)
	return f.item(), err
}

func (g *google) replace(ctx context.Context, it Item, content []byte) (Item, error) {
	kind := it.MIME
	if kind == "" {
		kind = textType(it.Name)
	}
	var f googleFile
	q := url.Values{"uploadType": {"media"}, "fields": {googleFields}, "supportsAllDrives": {"true"}}
	err := g.send(ctx, http.MethodPatch, g.upload+"/files/"+url.PathEscape(it.ID)+"?"+q.Encode(),
		http.Header{"Content-Type": {kind}}, content, &f)
	return f.item(), err
}

func (g *google) rename(ctx context.Context, it Item, name string) (Item, error) {
	body, _ := json.Marshal(map[string]string{"name": name})
	var f googleFile
	q := url.Values{"fields": {googleFields}, "supportsAllDrives": {"true"}}
	err := g.send(ctx, http.MethodPatch, g.base+"/files/"+url.PathEscape(it.ID)+"?"+q.Encode(), http.Header{"Content-Type": {jsonType}}, body, &f)
	return f.item(), err
}

func (g *google) copyFile(ctx context.Context, it Item, parent string) (Item, error) {
	body, _ := json.Marshal(map[string]any{"name": it.Name, "parents": []string{parent}})
	var f googleFile
	q := url.Values{"fields": {googleFields}, "supportsAllDrives": {"true"}}
	err := g.send(ctx, http.MethodPost, g.base+"/files/"+url.PathEscape(it.ID)+"/copy?"+q.Encode(), http.Header{"Content-Type": {jsonType}}, body, &f)
	return f.item(), err
}

func (g *google) trash(ctx context.Context, it Item) error {
	return g.send(ctx, http.MethodPatch, g.base+"/files/"+url.PathEscape(it.ID)+"?supportsAllDrives=true",
		http.Header{"Content-Type": {jsonType}}, []byte(`{"trashed":true}`), nil)
}

func (o *onedrive) create(ctx context.Context, parent, name string, content []byte) (Item, error) {
	return o.uploadFile(ctx, parent, name, textType(name), content)
}

func (o *onedrive) uploadFile(ctx context.Context, parent, name, kind string, content []byte) (Item, error) {
	var d driveItem
	err := o.send(ctx, http.MethodPut, o.path(parent)+":/"+url.PathEscape(name)+":/content?@microsoft.graph.conflictBehavior=fail",
		http.Header{"Content-Type": {kind}}, content, &d)
	return d.item(), err
}

func (o *onedrive) createFolder(ctx context.Context, parent, name string) (Item, error) {
	body, _ := json.Marshal(map[string]any{"name": name, "folder": struct{}{}, "@microsoft.graph.conflictBehavior": "fail"})
	var d driveItem
	err := o.send(ctx, http.MethodPost, o.path(parent)+"/children", http.Header{"Content-Type": {jsonType}}, body, &d)
	return d.item(), err
}

// ifMatch protects from a change made since the item was read.
func ifMatch(it Item, header http.Header) http.Header {
	if it.ETag != "" {
		header.Set("If-Match", it.ETag)
	}
	return header
}

func (o *onedrive) replace(ctx context.Context, it Item, content []byte) (Item, error) {
	var d driveItem
	err := o.send(ctx, http.MethodPut, o.path(it.ID)+"/content",
		ifMatch(it, http.Header{"Content-Type": {textType(it.Name)}}), content, &d)
	return d.item(), err
}

func (o *onedrive) rename(ctx context.Context, it Item, name string) (Item, error) {
	body, _ := json.Marshal(map[string]string{"name": name})
	var d driveItem
	err := o.send(ctx, http.MethodPatch, o.path(it.ID), ifMatch(it, http.Header{"Content-Type": {jsonType}}), body, &d)
	return d.item(), err
}

// trash uses a request that moves to the recycle bin, despite its name.
func (o *onedrive) trash(ctx context.Context, it Item) error {
	return o.send(ctx, http.MethodDelete, o.path(it.ID), ifMatch(it, http.Header{}), nil, nil)
}

// openWriter is Open for changes.
func openWriter(provider string, tokens oauth2.TokenSource, driveID string) (writer, error) {
	c, err := Open(provider, tokens, driveID)
	if err != nil {
		return nil, err
	}
	return c.(writer), nil
}

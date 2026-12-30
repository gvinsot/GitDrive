package console

import (
	"cmp"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/extract"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

// media is a format that browsers show by themselves.
type media struct {
	Kind string // image, audio, video, pdf or page: how a preview shows it.
	Type string
	Text bool // It has a readable source, which may be edited.
	Rare bool // Only some browsers show it.
}

// browserFormats gives the media of an extension. Any other content is only
// sent as a download.
var browserFormats = map[string]media{
	"png":  {Kind: "image", Type: "image/png"},
	"apng": {Kind: "image", Type: "image/apng"},
	"jpg":  {Kind: "image", Type: "image/jpeg"},
	"jpeg": {Kind: "image", Type: "image/jpeg"},
	"jfif": {Kind: "image", Type: "image/jpeg"},
	"gif":  {Kind: "image", Type: "image/gif"},
	"webp": {Kind: "image", Type: "image/webp"},
	"avif": {Kind: "image", Type: "image/avif"},
	"bmp":  {Kind: "image", Type: "image/bmp"},
	"ico":  {Kind: "image", Type: "image/x-icon"},
	"svg":  {Kind: "image", Type: "image/svg+xml", Text: true},
	"heic": {Kind: "image", Type: "image/heic", Rare: true},
	"heif": {Kind: "image", Type: "image/heif", Rare: true},
	"jxl":  {Kind: "image", Type: "image/jxl", Rare: true},
	"tif":  {Kind: "image", Type: "image/tiff", Rare: true},
	"tiff": {Kind: "image", Type: "image/tiff", Rare: true},

	"mp3":  {Kind: "audio", Type: "audio/mpeg"},
	"wav":  {Kind: "audio", Type: "audio/wav"},
	"ogg":  {Kind: "audio", Type: "audio/ogg"},
	"oga":  {Kind: "audio", Type: "audio/ogg"},
	"opus": {Kind: "audio", Type: "audio/ogg"},
	"m4a":  {Kind: "audio", Type: "audio/mp4"},
	"aac":  {Kind: "audio", Type: "audio/aac"},
	"flac": {Kind: "audio", Type: "audio/flac"},
	"weba": {Kind: "audio", Type: "audio/webm"},

	"mp4":  {Kind: "video", Type: "video/mp4"},
	"m4v":  {Kind: "video", Type: "video/mp4"},
	"webm": {Kind: "video", Type: "video/webm"},
	"ogv":  {Kind: "video", Type: "video/ogg"},
	"mov":  {Kind: "video", Type: "video/quicktime"},
	"mkv":  {Kind: "video", Type: "video/x-matroska"},

	"pdf":   {Kind: "pdf", Type: "application/pdf"},
	"html":  {Kind: "page", Type: "text/html; charset=utf-8", Text: true},
	"htm":   {Kind: "page", Type: "text/html; charset=utf-8", Text: true},
	"xhtml": {Kind: "page", Type: "application/xhtml+xml", Text: true},
}

// mediaOf returns the media of an item of a drive, whose name may have no
// extension. Native documents have none: they are read through an export.
func mediaOf(it cloud.Item) media {
	if it.Folder || it.Format == "" || it.Size < 0 {
		return media{}
	}
	m := browserFormats[it.Format]
	if m.Kind == "" && it.Extension == "" {
		for _, other := range browserFormats {
			if other.Type == it.MIME { // Media of a same type are the same.
				return other
			}
		}
	}
	return m
}

// native reports whether the browser reads the file itself, so that the page
// does not need its content.
func (m media) native(source bool) bool {
	return m.Kind != "" && !m.Text && (m.Kind != "pdf" || !source)
}

const (
	// pagePolicy lets the pages of the console show the files it sends.
	pagePolicy = "default-src 'none'; style-src 'self'; img-src 'self'; media-src 'self'; object-src 'self'; frame-src 'self'; " +
		"form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
	// filePolicy keeps a file, which is untrusted, from running scripts, from
	// disclosing its reading to another host, and from acting as the console.
	filePolicy = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; media-src data:; " +
		"form-action 'none'; frame-ancestors 'self'; base-uri 'none'; sandbox"
	// pdfPolicy is lighter: the viewers of browsers refuse to run in a sandbox.
	// Their documents have no access to the console.
	pdfPolicy = "frame-ancestors 'self'"

	// stallTime ends a transfer that makes no progress. A player that was only
	// paused asks for the rest.
	stallTime = time.Minute
)

// content is a file to send as it is stored.
type content struct {
	name, version string
	media         media
	size          int64
	modified      time.Time
	open          func(ctx context.Context, offset int64) (io.ReadCloser, error)
}

// raw sends a file: to its preview, by parts if a player asks for them, or as
// a download.
func (c *console) raw(w http.ResponseWriter, r *request) error {
	f, err := c.content(r)
	if err != nil {
		return err
	}
	h, disposition, policy := w.Header(), "inline", filePolicy
	switch f.media.Kind {
	case "":
		disposition, f.media.Type = "attachment", "application/octet-stream"
	case "pdf":
		policy = pdfPolicy
	}
	h.Set("Content-Security-Policy", policy)
	h.Set("Content-Type", f.media.Type)
	h.Set("Content-Disposition", cmp.Or(mime.FormatMediaType(disposition, map[string]string{"filename": f.name}), disposition))
	h.Set("ETag", `"`+f.version+`"`) // The parts of a file must be those of one version.

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	control := http.NewResponseController(w)
	// The read timeout of the server would also end the request.
	_ = control.SetReadDeadline(time.Time{})
	s := &stream{ctx: ctx, file: f, idle: time.AfterFunc(stallTime, cancel), control: control}
	defer s.Close()
	http.ServeContent(w, r.Request, "", f.modified, s)
	if s.err != nil && ctx.Err() == nil {
		c.Logger.Warn("console file interrupted", "error", s.err)
	}
	return nil
}

// content finds the file of a request, in the repositories or in a drive.
func (c *console) content(r *request) (*content, error) {
	ctx, cancel := context.WithTimeout(r.Context(), actionTime)
	defer cancel()
	ws, p := r.PathValue("ws"), "/"+r.PathValue("path")
	if key := r.FormValue("version"); key != "" {
		return c.formerContent(ctx, ws, p, r.FormValue("item"), key)
	}
	if _, err := c.Store.Policy(ctx, ws); err != nil {
		return nil, err
	}
	sp, err := c.Spaces.Open(ctx, ws)
	if err != nil {
		return nil, err
	}
	if root, ok := sp.Root(p); ok && root.Remote() {
		if root.Path != p {
			return nil, workspace.ErrNotFound
		}
		return c.driveContent(ctx, root, r.FormValue("item"))
	}
	e, err := sp.File(ctx, p)
	if err != nil {
		return nil, err
	}
	return &content{name: e.Name, version: e.Blob, media: browserFormats[extract.Ext(e.Name)], size: e.Size, modified: e.Modified,
		open: func(ctx context.Context, offset int64) (io.ReadCloser, error) { return sp.Stream(ctx, e, offset) }}, nil
}

// formerContent finds a version of a file, as history lists them.
func (c *console) formerContent(ctx context.Context, ws, p, item, key string) (*content, error) {
	h, err := c.history(ctx, ws, p, item)
	if err != nil {
		return nil, err
	}
	at, err := h.find(key)
	if err != nil {
		return nil, err
	}
	f := &h.versions[at].content
	if h.item != "" && f.media.Kind == "" {
		return nil, workspace.ErrNotFound
	}
	return f, nil
}

// driveContent finds a media in a mounted drive. Other files are downloaded
// from the drive itself.
func (c *console) driveContent(ctx context.Context, root manifest.Root, id string) (*content, error) {
	m := root.Mount()
	_, conn, err := c.connector(ctx, m.Account, m.DriveID)
	if err != nil {
		return nil, err
	}
	_, trail, err := cloud.Trail(ctx, conn, m, cmp.Or(id, m.FolderID))
	if err != nil {
		return nil, err
	}
	if len(trail) == 0 {
		return nil, workspace.ErrNotFound
	}
	it := trail[len(trail)-1]
	shown := mediaOf(it)
	if shown.Kind == "" {
		return nil, workspace.ErrNotFound
	}
	return &content{name: it.Name, version: it.Revision(), media: shown, size: it.Size, modified: it.Modified,
		open: func(ctx context.Context, offset int64) (io.ReadCloser, error) { return conn.Stream(ctx, it, offset) }}, nil
}

// stream reads a content where http.ServeContent asks to. It is only opened by
// the first read, and never held in memory.
type stream struct {
	ctx     context.Context
	file    *content
	at      int64
	body    io.ReadCloser
	err     error // Failure of the storage, if any.
	idle    *time.Timer
	control *http.ResponseController
}

func (s *stream) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += s.at
	case io.SeekEnd:
		offset += s.file.size
	}
	if offset < 0 {
		return 0, errors.New("negative position")
	}
	if offset != s.at && s.body != nil {
		s.body.Close()
		s.body = nil
	}
	s.at = offset
	return offset, nil
}

func (s *stream) Read(p []byte) (int, error) {
	s.idle.Reset(stallTime)
	if s.body == nil {
		if s.body, s.err = s.file.open(s.ctx, s.at); s.err != nil {
			s.body = nil
			return 0, s.err
		}
	}
	n, err := s.body.Read(p)
	s.at += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err
	}
	// The write timeout of the server would cut the long files.
	_ = s.control.SetWriteDeadline(time.Now().Add(stallTime))
	return n, err
}

func (s *stream) Close() {
	s.idle.Stop()
	if s.body != nil {
		s.body.Close()
	}
}

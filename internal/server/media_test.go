package server

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gvinsot/GitDrive/internal/manifest"
)

// raw asks for a file as the browser does for a preview, or for a part of it.
func (b *browser) raw(path, part string, want int) (*http.Response, string) {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, b.url+path, nil)
	if part != "" {
		req.Header.Set("Range", part)
	}
	res, err := b.http.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want {
		b.t.Fatalf("%s %q: %s, %v", path, part, res.Status, err)
	}
	if res.Header.Get("X-Content-Type-Options") != "nosniff" || want < 400 && res.Header.Get("Cache-Control") != "no-store" {
		b.t.Errorf("%s: %v", path, res.Header)
	}
	return res, string(body)
}

// isolated checks that a file sent to the browser cannot act as the console.
func isolated(t *testing.T, res *http.Response, kind string) {
	t.Helper()
	h := res.Header
	if h.Get("Content-Type") != kind || !strings.HasPrefix(h.Get("Content-Disposition"), "inline") {
		t.Errorf("%s: %v", kind, h)
	}
	policy := "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; media-src data:; form-action 'none'; frame-ancestors 'self'; base-uri 'none'; sandbox"
	if kind == "application/pdf" {
		policy = "frame-ancestors 'self'"
	}
	if got := h.Get("Content-Security-Policy"); got != policy {
		t.Errorf("%s: %s", kind, got)
	}
}

func TestMediaPreview(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	for name, want := range map[string]struct{ kind, tag string }{
		"a.png":   {"image/png", `<img src="%s"`},
		"a.JPG":   {"image/jpeg", `<img src="%s"`},
		"a.avif":  {"image/avif", `<img src="%s"`},
		"a.bmp":   {"image/bmp", `<img src="%s"`},
		"a.ico":   {"image/x-icon", `<img src="%s"`},
		"a.heic":  {"image/heic", `<img src="%s" alt="a.heic (si l'image`},
		"a.svg":   {"image/svg+xml", `<img src="%s"`},
		"a.mp3":   {"audio/mpeg", `<audio controls preload="metadata" src="%s"`},
		"a.flac":  {"audio/flac", `<audio controls preload="metadata" src="%s"`},
		"a.mp4":   {"video/mp4", `<video controls playsinline preload="metadata" src="%s"`},
		"a.webm":  {"video/webm", `<video controls playsinline preload="metadata" src="%s"`},
		"a.pdf":   {"application/pdf", `type="application/pdf" data="%s"`},
		"é b.htm": {"text/html; charset=utf-8", `sandbox src="%s"`},
	} {
		content := "contenu de " + name
		e.commitIn("/Médias/"+name, content)
		at := "/M%C3%A9dias/" + strings.NewReplacer("é", "%C3%A9", " ", "%20").Replace(name)
		page := b.get("/spaces/atlas/files"+at, 200)
		contains(t, page, fmt.Sprintf(want.tag, "/spaces/atlas/raw"+at), `aria-label="Télécharger"`)
		lacks(t, page, "<script", "pas d'aperçu")
		res, body := b.raw("/spaces/atlas/raw"+at, "", 200)
		if body != content {
			t.Errorf("%s: %q", name, body)
		}
		isolated(t, res, want.kind)
	}
	// What is also a text keeps its source, and can still be edited.
	for _, name := range []string{"a.svg", "%C3%A9%20b.htm"} {
		at := "/spaces/atlas/files/M%C3%A9dias/" + name
		contains(t, b.get(at, 200), "Mis en forme", "Modifier")
		contains(t, b.get(at+"?view=source", 200), `<pre class="code">`, "contenu de")
		contains(t, b.get(at+"?edit=1", 200), "Enregistrer")
	}
	contains(t, b.get("/spaces/atlas/files/M%C3%A9dias/%C3%A9%20b.htm", 200), "contenus externes de cette page ne sont pas chargés")
	// The text of a PDF that cannot be read does not lock the owner out of it.
	contains(t, b.get("/spaces/atlas/files/M%C3%A9dias/a.pdf", 200), `aria-current="true">Document</a>`)
	contains(t, b.get("/spaces/atlas/files/M%C3%A9dias/a.pdf?view=source", 200), `aria-current="true">Texte</a>`, `class="problem"`, ">Document</a>")
	// Images of a Markdown file, whatever their format.
	e.commitIn("/Médias/lire.md", "![Plan](a.svg) ![Photo](a.avif) ![Film](a.mp4)")
	contains(t, b.get("/spaces/atlas/files/M%C3%A9dias/lire.md", 200), `raw/M%C3%A9dias/a.svg"`, `raw/M%C3%A9dias/a.avif"`, "Image : Film")

	// Anything else is only downloaded, whatever it holds.
	for _, name := range []string{"a.md", "a.js", "a.zip", "a.mht", "sans extension"} {
		e.commitIn("/Médias/"+name, "<script>alert(1)</script>")
		res, _ := b.raw("/spaces/atlas/raw/M%C3%A9dias/"+strings.ReplaceAll(name, " ", "%20"), "", 200)
		if h := res.Header; h.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") ||
			!strings.HasSuffix(h.Get("Content-Security-Policy"), "; sandbox") {
			t.Errorf("%s: %v", name, h)
		}
	}
	// The pages themselves still cannot be framed, nor run scripts.
	res, _ := b.raw("/spaces/atlas", "", 200)
	if p := res.Header.Get("Content-Security-Policy"); !strings.Contains(p, "frame-ancestors 'none'") || strings.Contains(p, "script-src") || strings.Contains(p, "unsafe") {
		t.Error(p)
	}
}

// Players only ask for the parts they need, of files that memory cannot hold.
func TestMediaParts(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	var long strings.Builder
	for i := range 60 << 20 / 16 { // More than any document that is read as a whole.
		fmt.Fprintf(&long, "%015d\n", i)
	}
	content := long.String()
	e.commitIn("/film.mp4", content)
	const at = "/spaces/atlas/raw/film.mp4"
	res, body := b.raw(at, "", 200)
	if body != content || res.Header.Get("Accept-Ranges") != "bytes" {
		t.Errorf("%d bytes, %v", len(body), res.Header)
	}
	version := res.Header.Get("ETag")
	for part, want := range map[string]string{
		"bytes=0-":        content,
		"bytes=5-20":      content[5:21],
		"bytes=50000000-": content[50000000:],
		"bytes=-16":       content[len(content)-16:],
		"bytes=0-0":       "0",
	} {
		if res, body = b.raw(at, part, 206); body != want {
			t.Errorf("%s: %d bytes, %v", part, len(body), res.Header)
		}
	}
	if _, body = b.raw(at, "bytes=3-4,7-8", 206); !strings.Contains(body, "Content-Range: bytes 7-8/62914560") {
		t.Errorf("%.200s", body)
	}
	b.raw(at, "bytes=62914560-", 416)
	// The parts of another version are not mixed with those already received.
	e.commitIn("/film.mp4", "nouveau film")
	req, _ := http.NewRequest(http.MethodGet, b.url+at, nil)
	req.Header.Set("Range", "bytes=8-")
	req.Header.Set("If-Range", version)
	res, err := b.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if whole, _ := io.ReadAll(res.Body); res.StatusCode != 200 || string(whole) != "nouveau film" {
		t.Errorf("%s %q", res.Status, whole)
	}
	// Without a session, nothing is said about the file.
	other := openConsole(e)
	for _, p := range []string{at, "/spaces/atlas/raw/absent.mp4"} {
		if res, _ := other.raw(p, "bytes=0-1", 200); res.Request.URL.Path != "/login" {
			t.Errorf("%s: %s", p, res.Request.URL)
		}
	}
	b.raw("/spaces/atlas/raw/absent.mp4", "", 404)
	b.raw("/spaces/atlas/raw/Contrats", "", 404)
}

func TestMediaOfDrives(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		f.do(func() {
			for _, n := range []node{
				{id: "film", parent: "sub", name: "Visite.mp4", content: "0123456789"},
				{id: "pdf", parent: "f", name: "Bail.pdf", content: "%PDF-1.4"},
				{id: "plan", parent: "f", name: "Plan.svg", content: "<svg/>"},
				{id: "kept", parent: "f", name: "Exclu", folder: true},
				{id: "secret", parent: "kept", name: "secret.png", content: "secret"},
				{id: "intime", parent: "out", name: "intime.png", content: "intime"},
				{id: "old", parent: "f", name: "ancien.png", content: "ancien", removed: true},
			} {
				f.nodes[n.id] = &n
			}
		})
		text := strings.Replace(writableManifest(provider), "write: true", "write: true, exclude_folders: [{id: kept, path: /Exclu}]", 1)
		e.commit(manifest.FileName, text)
		e.approve(text)
		b := openConsole(e)
		b.login(e)
		const page, raw = "/spaces/atlas/files/Cloud?item=", "/spaces/atlas/raw/Cloud?item="
		contains(t, b.get(page+"img", 200), `<img src="/spaces/atlas/raw/Cloud?item=img" alt="scan.png"`)
		contains(t, b.get(page+"film", 200), `<video controls playsinline preload="metadata" src="/spaces/atlas/raw/Cloud?item=film"`)
		contains(t, b.get(page+"pdf", 200), `data="/spaces/atlas/raw/Cloud?item=pdf"`, ">Texte</a>")
		contains(t, b.get(page+"pdf&view=source", 200), `aria-current="true">Texte</a>`, `class="problem"`)
		contains(t, b.get(page+"plan", 200), `<img src="/spaces/atlas/raw/Cloud?item=plan"`, "Modifier")
		contains(t, b.get(page+"plan&view=source", 200), "<svg/>")

		for id, want := range map[string][2]string{"img": {"image/png", "PNG"}, "film": {"video/mp4", "0123456789"},
			"pdf": {"application/pdf", "%PDF-1.4"}, "plan": {"image/svg+xml", "<svg/>"}} {
			res, body := b.raw(raw+id, "", 200)
			if body != want[1] {
				t.Errorf("%s: %q", id, body)
			}
			isolated(t, res, want[0])
		}
		// The drive only sends the part asked for, if it can.
		for _, whole := range []bool{false, true} {
			f.do(func() { f.whole, f.ranges = whole, nil })
			res, body := b.raw(raw+"film", "bytes=4-6", 206)
			if body != "456" || res.Header.Get("Content-Range") != "bytes 4-6/10" {
				t.Errorf("%q %v", body, res.Header)
			}
			f.do(func() {
				if !slices.Equal(f.ranges, []string{"bytes=4-"}) {
					t.Errorf("%q", f.ranges)
				}
			})
		}

		// Only the media inside of the mounted folder.
		f.takeReads()
		for _, id := range []string{"secret", "intime", "old", "absent", "bail", "sub", "f", "top", ""} {
			b.raw(raw+id, "", 404)
		}
		b.raw("/spaces/atlas/raw/Cloud/2025?item=film", "", 404)
		if r := f.takeReads(); len(r) > 0 {
			t.Errorf("read %q", r)
		}

		f.do(func() { f.locked = "film" })
		contains(t, b.get(page+"film", 200), "en interdit le téléchargement")
		lacks(t, b.get(page+"film", 200), "<video")
		if provider == manifest.ProviderGoogleDrive { // Names often lose their extension there.
			f.do(func() {
				f.nodes["nu"] = &node{id: "nu", parent: "f", name: "Photo de vacances", mime: "image/webp", content: "webp"}
				f.nodes["natif"] = &node{id: "natif", parent: "f", name: "Note.png", mime: "application/vnd.google-apps.document"}
			})
			contains(t, b.get(page+"nu", 200), `<img src="/spaces/atlas/raw/Cloud?item=nu"`)
			b.raw(raw+"natif", "", 404)
		}
	})
}

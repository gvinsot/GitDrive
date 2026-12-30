package manifest

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

func parse(t *testing.T, body string) (*Manifest, error) {
	t.Helper()
	return Parse([]byte("version: 1\nworkspace: atlas\n" + body))
}

func TestSpecificationExampleIsValid(t *testing.T) {
	spec, err := os.ReadFile("../../docs/SPECIFICATIONS.md")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile("(?s)```yaml\n(.*?)```").FindSubmatch(spec)
	if block == nil {
		t.Fatal("no YAML example in the specification")
	}
	m, err := Parse(block[1])
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Roots()) != 5 {
		t.Fatalf("got %d roots", len(m.Roots()))
	}
}

func TestDefaultsExposeNothing(t *testing.T) {
	m, err := parse(t, "mounts:\n  - {path: /A, provider: git}\noutputs:\n  - {path: /B, formats: [md]}\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range m.Roots() {
		if r.MCP != MCPOff || r.NamesVisible() || r.TextVisible() {
			t.Errorf("%s is exposed by default", r.Path)
		}
	}
}

func TestInvalidManifests(t *testing.T) {
	const drive = "mounts:\n  - {path: /A, provider: google_drive, account: a, folder_id: f, exclude_folders: "
	for name, body := range map[string]string{
		"unknown key":        "mounts:\n  - {path: /A, provider: git, exlude: [x]}\n",
		"overlap":            "mounts:\n  - {path: /A, provider: git}\n  - {path: /A/B, provider: git}\n",
		"case collision":     "mounts:\n  - {path: /A, provider: git}\n  - {path: /a, provider: git}\n",
		"output collision":   "mounts:\n  - {path: /A, provider: git}\noutputs:\n  - {path: /A, formats: [md]}\n",
		"root":               "mounts:\n  - {path: /, provider: git}\n",
		"traversal":          "mounts:\n  - {path: /A/../B, provider: git}\n",
		"reserved":           "mounts:\n  - {path: /.git, provider: git}\n",
		"excerpts metadata":  "mounts:\n  - {path: /A, provider: git, mcp: excerpts}\n",
		"provider":           "mounts:\n  - {path: /A, provider: ftp}\n",
		"missing drive":      "mounts:\n  - {path: /A, provider: onedrive, account: a, folder_id: b}\n",
		"automatic approval": "outputs:\n  - {path: /A, formats: [md], approval: none}\n",
		"bad glob":           "mounts:\n  - {path: /A, provider: git, exclude: ['[a']}\n",
		"two documents":      "---\nversion: 1\n",
		"folder of git":      "mounts:\n  - {path: /A, provider: git, exclude_folders: [{id: x}]}\n",
		"folder without id":  drive + "[{path: /RH}]}\n",
		"folder twice":       drive + "[{id: x}, {id: X}]}\n",
		"mounted folder":     drive + "[{id: f}]}\n",
		"folder path":        drive + "[{id: x, path: \"/a\\nb\"}]}\n",
	} {
		if _, err := parse(t, body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestExclusions(t *testing.T) {
	m, err := parse(t, "mounts:\n  - {path: /A, provider: git, exclude: ['/RH/**', '**/*.zip', Tmp, 'x*/y']}\n")
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{
		"/A/RH/a.md": true, "/A/RH/b/c.md": true, "/A/B/RH/a.md": false, "/A/RHX/a.md": false,
		"/A/a.zip": true, "/A/b/c.zip": true, "/A/a.zipx": false, "/A/Tmp/a": true, "/A/Tmpx": false,
		"/A/x1/y": true, "/A/x1/z/y": false,
	} {
		if got := m.Mounts[0].Excluded(p); got != want {
			t.Errorf("Excluded(%s) = %v", p, got)
		}
	}
	if Within("/A", "/AB") || !Within("/A", "/A/B") || strings.Contains(m.Hash(), " ") {
		t.Error("Within")
	}
}

// The same accents may be written as one character or as two.
func TestExclusionsIgnoreTheFormOfAccents(t *testing.T) {
	const composed, decomposed = "Salari\u00e9s", "Salarie\u0301s"
	for _, pattern := range []string{composed, decomposed} {
		m, err := parse(t, "mounts:\n  - {path: /\u00c9t\u00e9, provider: git, exclude: ['/"+pattern+"/**']}\n")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{composed, decomposed} {
			if !m.Mounts[0].Excluded("/\u00c9t\u00e9/" + name + "/a.md") {
				t.Errorf("%+q does not exclude %+q", pattern, name)
			}
		}
		if m.Mounts[0].Excluded("/\u00c9t\u00e9/Salaries/a.md") {
			t.Error("accents matter")
		}
	}
}

func TestExcludedFolders(t *testing.T) {
	m, err := parse(t, "mounts:\n  - {path: /A, provider: onedrive, account: a, drive_id: d, folder_id: f, exclude_folders: [{id: D!1, path: '/2024 [x]'}, {id: y}]}\n")
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"D!1": true, "d!1": true, "y": true, "f": false, "": false, "D!11": false, "/2024 [x]": false} {
		if got := m.Mounts[0].Skips(id); got != want {
			t.Errorf("Skips(%s) = %v", id, got)
		}
	}
	if m.Mounts[0].Excluded("/A/2024 [x]/a.md") {
		t.Error("the path of an excluded folder is not a rule")
	}
}

func TestWriteIsExplicitAndCoherent(t *testing.T) {
	const head = "version: 1\nworkspace: a\nmounts:\n  - {path: /A, "
	for mount, ok := range map[string]bool{
		"provider: git, index: fulltext, mcp: excerpts, write: true}":                                       true,
		"provider: git, mcp: metadata, write: true}":                                                        true,
		"provider: git, mcp: metadata}":                                                                     true,
		"provider: git, mcp: aggregates, write: true}":                                                      false,
		"provider: git, mcp: \"off\", write: true}":                                                         false,
		"provider: git, mcp: metadata, write: peut-etre}":                                                   false,
		"provider: git_repository, repository: abcdefgh, mcp: metadata, write: true}":                       true,
		"provider: git_repository, repository: abcdefgh, url: \"https://h/p\", mcp: metadata, write: true}": false,
	} {
		m, err := Parse([]byte(head + mount))
		if (err == nil) != ok {
			t.Errorf("%s: %v", mount, err)
		}
		if err == nil && m.Roots()[0].Writable() != strings.Contains(mount, "write") {
			t.Errorf("%s: writable %v", mount, m.Roots()[0].Writable())
		}
	}
	m, err := Parse([]byte("version: 1\nworkspace: a\noutputs:\n  - {path: /R, formats: [md], mcp: metadata}"))
	if err != nil || m.Roots()[0].Writable() {
		t.Errorf("an output is writable without approval: %v", err)
	}
}

func TestShareCoversTheWholeSpace(t *testing.T) {
	m, err := Parse([]byte(`version: 1
workspace: a
share: {mcp: excerpts, write: true}
mounts:
  - {path: /Drive, provider: google_drive, account: a, folder_id: f}
  - {path: /Lu, provider: git, write: false}
  - {path: /Copie, provider: git_repository, repository: abcdefgh, url: "https://h/p"}
  - {path: /Prive, provider: git, mcp: "off"}
outputs:
  - {path: /Rapports, formats: [md]}
`))
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		"/Drive/a": "/Drive excerpts true", "/Lu/a": "/Lu excerpts false", "/Copie": "/Copie excerpts false", "/Prive/a": "/Prive off false",
		"/Rapports/a.md": "/Rapports excerpts false", "/a": "/ excerpts true", "/Drives/a": "/ excerpts true", "": "/ excerpts true",
	} {
		r, ok := Find(m.Roots(), p)
		if got := fmt.Sprint(r.Path, " ", r.MCP, " ", r.Writable()); !ok || got != want || r.Index != IndexFulltext && r.MCP != MCPOff {
			t.Errorf("%q: %s, want %s", p, got, want)
		}
	}
	for _, share := range []string{"{mcp: aggregates}", "{mcp: \"off\"}", "{write: true}", "{mcp: excerpts, index: metadata}", "{mcp: excerpts, writ: true}"} {
		if _, err := Parse([]byte("version: 1\nworkspace: a\nshare: " + share)); err == nil {
			t.Errorf("%s accepted", share)
		}
	}
}

package manifest

import (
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

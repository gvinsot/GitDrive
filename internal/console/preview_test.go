package console

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func show(t *testing.T, format, content string) (preview, string) {
	t.Helper()
	v, err := render(t.Context(), format, []byte(content), false, imageAddress("atlas", "/Notes/a.md"))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := pages.ExecuteTemplate(&b, "preview", &fileData{Name: "x." + format, Preview: v}); err != nil {
		t.Fatal(err)
	}
	return v, b.String()
}

func TestMarkdownIsSafe(t *testing.T) {
	_, page := show(t, "md", "# Titre\n<script>alert(1)</script>\n\n[a](javascript:alert(1)) <b onclick=x>b</b>\n\n"+
		"![dehors](https://espion.example/p.png) ![\"><script>](img/s%20h.png) ![x](/../../../logout)\n\n|a|b|\n|-|:-:|\n|1|2|\n")
	for _, bad := range []string{"<script", "javascript:", "onclick", "espion.example", "logout", "style="} {
		if strings.Contains(page, bad) {
			t.Errorf("%q in %s", bad, page)
		}
	}
	for _, want := range []string{"<h1>Titre</h1>", `src="/spaces/atlas/raw/Notes/img/s%20h.png"`, "Image : dehors", "<table>"} {
		if !strings.Contains(page, want) {
			t.Errorf("%q not in %s", want, page)
		}
	}
}

// goldmark takes minutes to read some texts of a mebibyte.
func TestMarkdownIsBounded(t *testing.T) {
	block := func(mark string) string { return strings.Repeat(mark, (maxBlock-8)/len(mark)) + "\n\n" }
	for name, content := range map[string]string{
		"links":    strings.Repeat(block("[a]("), 15),
		"emphasis": strings.Repeat("*a_ ", maxShown/4),
		"labels":   strings.Repeat("[a]: b\n", maxShown/7),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			v, page := show(t, "md", content)
			if v.Kind != "text" || !strings.Contains(page, tooComplex) {
				t.Errorf("%s: shown as %s", name, v.Kind)
			}
			if d := time.Since(start); d > 10*maxFormatting {
				t.Errorf("%s: %s", name, d)
			}
		})
	}
	long := strings.Repeat(block("mot *gras* [lien](a.md) "), 15)
	if v, _ := show(t, "md", long); v.Kind != "markdown" {
		t.Errorf("a long document is shown as %s", v.Kind)
	}
}

func TestDataPreview(t *testing.T) {
	for format, content := range map[string]string{
		"json": `{"z": {"vide": ""}, "a": [1.50, true, null, "<i>"]}`,
		"yml":  "z: {vide: ''}\na: [1.50, true, null, '<i>']\n",
	} {
		v, page := show(t, format, content)
		if v.Kind != "data" || len(v.Data) != 1 || v.Data[0].Children[0].Key != "z" || v.Data[0].Children[1].Children[0].Value != "1.50" {
			t.Errorf("%s: %+v", format, v)
		}
		if !strings.Contains(page, "&lt;i&gt;") || !strings.Contains(page, `class="v-null">null`) || !strings.Contains(page, "4 valeurs") {
			t.Error(page)
		}
	}
	// Anything that cannot be formatted falls back to its source.
	bomb := "a: &a [x, x]\nb: &b [*a, *a]\nc: [*b, *b]\n"
	if v, page := show(t, "yaml", bomb); v.Kind != "data" || !strings.Contains(page, "*b") {
		t.Errorf("%+v", v)
	}
	for format, content := range map[string]string{
		"json": strings.Repeat("[", 5000), "yaml": "a: [", "md": "\xff", "bin": "a\x00", "csv": "", "yml": "# seul\n",
	} {
		if v, _ := show(t, format, content); v.Kind != "text" && v.Kind != "none" {
			t.Errorf("%s: %+v", format, v)
		}
	}
	if v, _ := show(t, "json", `{} {}`); v.Problem == "" {
		t.Error("trailing value accepted")
	}
	if v, _ := show(t, "csv", "nom;prix\nstylo;\"1,50\"\n"); v.Kind != "table" || len(v.Rows) != 2 || v.Rows[1][1] != "1,50" {
		t.Errorf("%+v", v)
	}
	if v, _ := show(t, "csv", strings.Repeat("a,b\n", 3000)); len(v.Rows) != maxRows+1 || v.Notice == "" {
		t.Errorf("%d rows, %q", len(v.Rows), v.Notice)
	}
}

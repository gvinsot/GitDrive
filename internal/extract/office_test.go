package extract

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

// TestMain lets the test binary read documents for itself, see TestIsolation.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "extract" {
		if err := Serve(context.Background(), os.Args[2], os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func zipped(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for n, c := range files {
		f, err := w.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(c))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestDocx(t *testing.T) {
	data := zipped(t, map[string]string{
		"word/styles.xml": `<w:styles xmlns:w="w"><w:style w:styleId="Titre1"><w:name w:val="heading 1"/></w:style></w:styles>`,
		"word/document.xml": `<w:document xmlns:w="w"><w:body>
<w:p><w:r><w:t>Préambule</w:t></w:r></w:p>
<w:p><w:pPr><w:pStyle w:val="Titre1"/></w:pPr><w:r><w:t>Durée</w:t></w:r></w:p>
<w:p><w:r><w:t xml:space="preserve">Douze </w:t></w:r><w:del><w:r><w:t>vingt</w:t></w:r></w:del><w:r><w:t>mois</w:t><w:tab/><w:t>fermes</w:t></w:r></w:p>
</w:body></w:document>`,
	})
	frags, reason, err := Document(t.Context(), "docx", data)
	if err != nil || reason != "" || len(frags) != 2 {
		t.Fatalf("%v %s %+v", err, reason, frags)
	}
	if f := frags[1]; f.Section != "Durée" || f.LineStart != 2 || f.LineEnd != 3 || f.Text != "Durée\nDouze mois fermes\n" {
		t.Errorf("%+v", f)
	}
}

func TestXlsx(t *testing.T) {
	wb := excelize.NewFile()
	_, _ = wb.NewSheet("Ventes")
	_ = wb.SetCellValue("Ventes", "B3", "Dupont")
	_ = wb.SetCellValue("Ventes", "D3", 12.5)
	var b bytes.Buffer
	if err := wb.Write(&b); err != nil {
		t.Fatal(err)
	}
	frags, reason, err := Document(t.Context(), "xlsx", b.Bytes())
	if err != nil || reason != "" || len(frags) != 1 {
		t.Fatalf("%v %s %+v", err, reason, frags)
	}
	if f := frags[0]; f.Section != "Ventes" || f.Text != "[B3] Dupont\t[D3] 12.5\n" {
		t.Errorf("%+v", f)
	}
}

func TestPages(t *testing.T) {
	frags, reason := pages("un\ndeux\n\ftrois\f\f")
	if reason != "" || len(frags) != 2 || frags[1].Page != 2 || frags[1].LineStart != 3 || frags[1].Text != "trois\n" {
		t.Errorf("%s %+v", reason, frags)
	}
	if _, reason := pages("\f \f"); reason != ReasonNoTextLayer {
		t.Error(reason)
	}
}

// minimalPDF builds a valid one-page document.
func minimalPDF(text string) []byte {
	var b strings.Builder
	var offs []int
	stream := "BT /F1 12 Tf 72 700 Td (" + text + ") Tj ET"
	b.WriteString("%PDF-1.4\n")
	for i, o := range []string{"<</Type/Catalog/Pages 2 0 R>>", "<</Type/Pages/Kids[3 0 R]/Count 1>>",
		"<</Type/Page/Parent 2 0 R/MediaBox[0 0 612 792]/Contents 4 0 R/Resources<</Font<</F1 5 0 R>>>>>>",
		fmt.Sprintf("<</Length %d>>stream\n%s\nendstream", len(stream), stream),
		"<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>"} {
		offs = append(offs, b.Len())
		fmt.Fprintf(&b, "%d 0 obj%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	b.WriteString("xref\n0 6\n0000000000 65535 f \n")
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer<</Size 6/Root 1 0 R>>\nstartxref\n%d\n%%%%EOF", x)
	return []byte(b.String())
}

func TestPDF(t *testing.T) {
	if !HasPDF() {
		t.Skip("pdftotext is not installed")
	}
	frags, reason, err := Document(t.Context(), "pdf", minimalPDF("Tacite reconduction"))
	if err != nil || reason != "" || len(frags) != 1 || frags[0].Page != 1 || !strings.Contains(frags[0].Text, "Tacite reconduction") {
		t.Errorf("%v %s %+v", err, reason, frags)
	}
}

func TestDamagedFiles(t *testing.T) {
	for _, format := range []string{"docx", "xlsx"} {
		for _, data := range [][]byte{nil, []byte("PK"), zipped(t, map[string]string{"x": "y"}),
			zipped(t, map[string]string{"word/document.xml": "<w:p></w:p></w:p>"})} {
			if frags, reason, err := Document(t.Context(), format, data); err != nil || reason == "" || frags != nil {
				t.Errorf("%s: %v %q %v", format, err, reason, frags)
			}
		}
	}
}

// workbook returns an XLSX with one cell and the given styles.
func workbook(t *testing.T, styles string) []byte {
	t.Helper()
	const (
		main = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"`
		rels = `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="r1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/`
	)
	return zipped(t, map[string]string{
		"[Content_Types].xml": `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`,
		"_rels/.rels":         rels + `officeDocument" Target="xl/workbook.xml"/></Relationships>`,
		"xl/workbook.xml": `<workbook ` + main + ` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
			`<sheets><sheet name="S" sheetId="1" r:id="r1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": rels + `worksheet" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   `<worksheet ` + main + `><sheetData><row r="1"><c r="A1" s="1"><v>42</v></c></row></sheetData></worksheet>`,
		"xl/styles.xml":              `<styleSheet ` + main + `><cellXfs>` + styles + `</cellXfs></styleSheet>`,
	})
}

func TestIsolation(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", t.TempDir())
	t.Cleanup(func() { program = nil })
	Isolate(self, "extract")

	// The same result as in this process, and the same refusals.
	small := workbook(t, "<xf/><xf/>")
	frags, reason, err := Document(t.Context(), "xlsx", small)
	if err != nil || reason != "" || len(frags) != 1 || frags[0].Section != "S" || frags[0].Text != "[A1] 42\n" {
		t.Fatalf("%v %q %+v", err, reason, frags)
	}
	if _, reason, err := Document(t.Context(), "docx", []byte("PK")); err != nil || reason != ReasonInvalid {
		t.Errorf("%v %q", err, reason)
	}
	// A few kilobytes that need more than a gibibyte only end the other process.
	bomb := workbook(t, strings.Repeat("<xf/>", 8<<20))
	if frags, reason, err := Document(t.Context(), "xlsx", bomb); err != nil || reason != ReasonInvalid || frags != nil {
		t.Errorf("%v %q %d fragments from %d bytes", err, reason, len(frags), len(bomb))
	}
	if left, err := os.ReadDir(os.Getenv("TMPDIR")); err != nil || len(left) != 0 {
		t.Errorf("%v %v", left, err)
	}
	// A server that cannot start it must try again, not condemn the document.
	t.Setenv("TMPDIR", "/nonexistent")
	if _, reason, err := Document(t.Context(), "xlsx", small); err == nil || reason != "" {
		t.Errorf("%v %q", err, reason)
	}
	// Those who wait for their turn can give up.
	for range parsers {
		parsing <- struct{}{}
		defer func() { <-parsing }()
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := Document(ctx, "docx", nil); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

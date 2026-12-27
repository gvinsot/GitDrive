package extract

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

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

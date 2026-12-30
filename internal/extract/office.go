package extract

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
)

const maxUnzipped = 200 << 20

var errTooBig = errors.New("decompressed size limit exceeded")

// HasPDF reports whether the PDF extractor is installed.
func HasPDF() bool {
	_, err := exec.LookPath("pdftotext")
	return err == nil
}

// capped keeps the first bytes written to it, then fails.
type capped struct {
	bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	if c.Len()+len(p) > c.max {
		return 0, errTooBig
	}
	return c.Buffer.Write(p)
}

// pdf runs Poppler in a separate process with memory and CPU limits.
func pdf(ctx context.Context, data []byte) ([]Fragment, string, error) {
	tool, err := exec.LookPath("pdftotext")
	if err != nil {
		return nil, ReasonNoParser, nil
	}
	out, reason, err := bounded(ctx, data, 4*maxChars, "ulimit -v 1048576", nil, tool, "-q", "-enc", "UTF-8", "-", "-")
	if err != nil || reason != "" {
		return nil, reason, err
	}
	frags, reason := pages(strings.ToValidUTF8(string(out), "\uFFFD"))
	return frags, reason, nil
}

// pages splits the output of pdftotext, which ends each page with a form feed.
func pages(text string) ([]Fragment, string) {
	if !strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsSpace(r) }) {
		return nil, ReasonNoTextLayer
	}
	s := newSplitter()
	for i, p := range strings.Split(strings.ReplaceAll(text, "\x00", ""), "\f") {
		s.page(i + 1)
		for line := range strings.SplitAfterSeq(p, "\n") {
			if line != "" && !strings.HasSuffix(line, "\n") {
				line += "\n"
			}
			s.add(line)
		}
		if s.full() {
			return nil, ReasonTooLarge
		}
	}
	return s.done(), ""
}

// openPart opens a file of an Office archive, bounding what it may inflate to.
func openPart(zr *zip.Reader, name string) (io.ReadCloser, error) {
	f, err := zr.Open(name)
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(f, maxUnzipped), f}, nil
}

// office reads a DOCX or an XLSX. Their libraries bound neither the memory nor
// the time that a crafted file takes, see Isolate.
func office(ctx context.Context, format string, data []byte) (frags []Fragment, reason string) {
	defer func() {
		// A crash condemns one document only.
		if recover() != nil {
			frags, reason = nil, ReasonInvalid
		}
	}()
	if format == "docx" {
		return docx(data)
	}
	return xlsx(ctx, data)
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// headingStyles maps the style identifiers of a DOCX to their outline level.
// Identifiers are localized ("Titre1"), the built-in names are not.
func headingStyles(zr *zip.Reader) map[string]int {
	out := map[string]int{}
	f, err := openPart(zr, "word/styles.xml")
	if err != nil {
		return out
	}
	defer f.Close()
	dec := xml.NewDecoder(f)
	id := ""
	for {
		tok, err := dec.Token()
		if err != nil {
			return out
		}
		e, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch e.Name.Local {
		case "style":
			id = attr(e, "styleId")
		case "name":
			n, ok := strings.CutPrefix(strings.ToLower(attr(e, "val")), "heading ")
			if l, err := strconv.Atoi(n); ok && err == nil && l >= 1 && l <= 9 {
				out[id] = l
			}
		case "outlineLvl":
			if l, err := strconv.Atoi(attr(e, "val")); err == nil && l >= 0 && l < 9 {
				out[id] = l + 1
			}
		}
	}
}

// docx emits one line per paragraph, so line numbers are paragraph numbers.
// Deleted revisions are skipped, as are headers, footers and notes.
func docx(data []byte) ([]Fragment, string) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, ReasonInvalid
	}
	styles := headingStyles(zr)
	f, err := openPart(zr, "word/document.xml")
	if err != nil {
		return nil, ReasonInvalid
	}
	defer f.Close()
	type paragraph struct {
		text  strings.Builder
		level int
	}
	var (
		s     = newSplitter()
		dec   = xml.NewDecoder(f)
		stack []*paragraph // Text boxes nest paragraphs in paragraphs.
		inRun bool
	)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, ReasonInvalid // Truncated by the limit, or malformed.
		}
		var p *paragraph
		if len(stack) > 0 {
			p = stack[len(stack)-1]
		}
		switch e := tok.(type) {
		case xml.StartElement:
			switch e.Name.Local {
			case "p":
				stack = append(stack, &paragraph{})
				continue
			case "Fallback", "del", "moveFrom":
				// Duplicate of a drawing, or text removed by a revision.
				if err := dec.Skip(); err != nil {
					return nil, ReasonInvalid
				}
				continue
			}
			if p == nil {
				continue
			}
			switch e.Name.Local {
			case "pStyle":
				p.level = styles[attr(e, "val")]
			case "t":
				inRun = true
			case "tab", "br", "cr":
				p.text.WriteByte(' ')
			}
		case xml.CharData:
			if inRun && p != nil {
				p.text.Write(e)
			}
		case xml.EndElement:
			switch e.Name.Local {
			case "t":
				inRun = false
			case "p":
				if p == nil {
					return nil, ReasonInvalid
				}
				stack = stack[:len(stack)-1]
				text := strings.Join(strings.Fields(p.text.String()), " ")
				if p.level > 0 && text != "" {
					s.heading(p.level, text)
				}
				s.add(text + "\n")
				if s.full() {
					return nil, ReasonTooLarge
				}
			}
		}
	}
	frags := s.done()
	if blank(frags) {
		return nil, ReasonNoTextLayer
	}
	return frags, ""
}

func blank(frags []Fragment) bool {
	for _, f := range frags {
		if strings.TrimSpace(f.Text) != "" {
			return false
		}
	}
	return true
}

// xlsx emits one line per non-empty row. Every value is preceded by its cell
// reference, and the sheet name is the section. Formulas are not recomputed:
// the last saved value is used.
func xlsx(ctx context.Context, data []byte) ([]Fragment, string) {
	wb, err := excelize.OpenReader(bytes.NewReader(data), excelize.Options{
		UnzipSizeLimit: maxUnzipped, UnzipXMLSizeLimit: 16 << 20})
	if err != nil {
		return nil, ReasonInvalid
	}
	defer wb.Close()
	s := newSplitter()
	for _, sheet := range wb.GetSheetList() {
		rows, err := wb.Rows(sheet)
		if err != nil {
			continue // A chart sheet has no rows.
		}
		s.heading(1, sheet)
		for n := 1; rows.Next(); n++ {
			cols, err := rows.Columns()
			if err != nil {
				_ = rows.Close()
				return nil, ReasonInvalid
			}
			var b strings.Builder
			for i, v := range cols {
				if v = strings.Join(strings.Fields(v), " "); v == "" {
					continue
				}
				ref, err := excelize.CoordinatesToCellName(i+1, n)
				if err != nil {
					continue
				}
				if b.Len() > 0 {
					b.WriteByte('\t')
				}
				b.WriteString("[" + ref + "] " + v)
			}
			if b.Len() > 0 {
				b.WriteByte('\n')
				s.add(strings.ToValidUTF8(b.String(), string(utf8.RuneError)))
			}
			if s.full() || ctx.Err() != nil {
				_ = rows.Close()
				return nil, ReasonTooLarge
			}
		}
		if err := errors.Join(rows.Error(), rows.Close()); err != nil {
			return nil, ReasonInvalid
		}
	}
	frags := s.done()
	if blank(frags) {
		return nil, ReasonNoTextLayer
	}
	return frags, ""
}

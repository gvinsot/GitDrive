// Package extract turns file contents into fragments that keep their
// position in the document, so that every excerpt can be cited.
package extract

import (
	"bytes"
	"context"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ParserVersion must change whenever the fragments produced for the same
// bytes change. It is part of the index cache key.
const ParserVersion = "text-2"

// MaxFileSize bounds the size of text files, MaxOfficeSize that of PDF, DOCX
// and XLSX files, most of whose bytes are usually images.
const (
	MaxFileSize   = 10 << 20
	MaxOfficeSize = 50 << 20
)

// maxChars bounds the text kept for one document.
const maxChars = 10_000_000

const maxFragmentRunes = 1500

// maxFragments bounds the fragments of one document. The longest text needs
// about ten thousand of them, whereas a crafted one could have a heading on
// every line, each repeating the titles of its parents.
const maxFragments = 50_000

// Reasons why a document has no text.
const (
	ReasonUnsupported = "UNSUPPORTED_FORMAT"
	ReasonTooLarge    = "TOO_LARGE"
	ReasonNotText     = "NOT_UTF8_TEXT"
	ReasonNoTextLayer = "NO_TEXT_LAYER"
	ReasonInvalid     = "UNREADABLE_FILE"
	ReasonNoParser    = "PARSER_NOT_INSTALLED"
)

// Fragment is a contiguous part of a document. Concatenating the fragments of
// a document gives back its exact text. Pos and Len count Unicode characters.
// Page is set for PDF only. A line is a paragraph in a DOCX, a row in an XLSX.
type Fragment struct {
	Pos, Len           int
	LineStart, LineEnd int
	Page               int
	Section            string
	Text               string
}

var unsupported = map[string]bool{
	"doc": true, "xls": true, "ppt": true, "pptx": true,
	"odt": true, "ods": true, "odp": true, "epub": true, "rtf": true,
	"zip": true, "gz": true, "7z": true, "tar": true, "rar": true,
	"png": true, "jpg": true, "jpeg": true, "gif": true, "webp": true, "heic": true, "tiff": true,
	"mp3": true, "mp4": true, "mov": true, "wav": true,
}

// Ext returns the lower-case extension of a file name, without its dot.
func Ext(name string) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
}

// MaxSize returns the size limit of a format, given as an extension.
func MaxSize(format string) int64 {
	switch format {
	case "pdf", "docx", "xlsx":
		return MaxOfficeSize
	}
	return MaxFileSize
}

// Precheck returns the reason to skip a document without reading it, or "".
func Precheck(format string, size int64) string {
	switch {
	case unsupported[format]:
		return ReasonUnsupported
	case size > MaxSize(format):
		return ReasonTooLarge
	}
	return ""
}

// Textual reports whether the files of a format are texts, as far as their
// extension tells.
func Textual(format string) bool {
	return !unsupported[format] && format != "pdf" && format != "docx" && format != "xlsx"
}

// IsText reports whether data is a text that VDrive can read.
func IsText(data []byte) bool { return utf8.Valid(data) && bytes.IndexByte(data, 0) < 0 }

// Document extracts a document of the given format, an extension without dot.
// A non-empty reason means that no text is available. An error is only
// returned when the context ends, or when the parser cannot be started.
func Document(ctx context.Context, format string, data []byte) (frags []Fragment, reason string, err error) {
	defer func() {
		// Parsers face untrusted files: a crash condemns one document only.
		if recover() != nil {
			frags, reason, err = nil, ReasonInvalid, nil
		}
	}()
	switch format {
	case "pdf", "docx", "xlsx":
		select {
		case parsing <- struct{}{}:
			defer func() { <-parsing }()
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	switch {
	case format == "pdf":
		frags, reason, err = pdf(ctx, data)
	case format != "docx" && format != "xlsx":
		frags, reason = Text(format, data)
	case len(program) > 0:
		frags, reason, err = isolated(ctx, format, data)
	default:
		frags, reason = office(ctx, format, data)
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, "", err
	}
	return frags, reason, nil
}

var headingRE = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.+?)[ \t]*#*[ \t]*$`)

// Text splits a text document. A non-empty reason means it is not readable.
func Text(format string, data []byte) (frags []Fragment, reason string) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !IsText(data) {
		return nil, ReasonNotText
	}
	markdown := format == "md" || format == "markdown"
	s := newSplitter()
	fence := ""
	for raw := range strings.SplitAfterSeq(string(data), "\n") {
		if markdown {
			trimmed := strings.TrimSpace(raw)
			switch {
			case fence != "":
				if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
					fence = ""
				}
			case strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~"):
				fence = trimmed[:len(trimmed)-len(strings.TrimLeft(trimmed, trimmed[:1]))]
			default:
				if m := headingRE.FindStringSubmatch(strings.TrimRight(raw, "\r\n")); m != nil {
					s.heading(len(m[1]), m[2])
				}
			}
		}
		s.add(raw)
		if len(s.frags) > maxFragments {
			return nil, ReasonTooLarge
		}
	}
	return s.done(), ""
}

// splitter cuts lines into fragments while tracking their position.
type splitter struct {
	frags    []Fragment
	buf      strings.Builder
	cur      Fragment
	headings [9]string
	line     int // Lines added so far.
}

func newSplitter() *splitter { return &splitter{cur: Fragment{LineStart: 1}} }

func (s *splitter) flush(nextLine int) {
	if s.cur.Len > 0 {
		s.cur.Text = s.buf.String()
		s.frags = append(s.frags, s.cur)
	}
	s.buf.Reset()
	s.cur = Fragment{Pos: s.cur.Pos + s.cur.Len, LineStart: nextLine, Section: s.cur.Section, Page: s.cur.Page}
}

// heading makes the next line the title of a section of level 1 to 9.
func (s *splitter) heading(level int, title string) {
	s.flush(s.line + 1)
	s.headings[level-1] = truncate(title, 200)
	clear(s.headings[level:])
	s.cur.Section = joinNonEmpty(s.headings[:level])
}

func (s *splitter) page(n int) {
	s.flush(s.line + 1)
	s.cur.Page = n
}

// add appends one line, including its line break.
func (s *splitter) add(raw string) {
	if raw == "" {
		return
	}
	s.line++
	n := utf8.RuneCountInString(raw)
	if s.cur.Len > 0 && s.cur.Len+n > maxFragmentRunes {
		s.flush(s.line)
	}
	// A single line may exceed the fragment size.
	for n > maxFragmentRunes {
		cut := byteOffset(raw, maxFragmentRunes)
		s.buf.WriteString(raw[:cut])
		s.cur.Len, s.cur.LineEnd = maxFragmentRunes, s.line
		s.flush(s.line)
		raw, n = raw[cut:], n-maxFragmentRunes
	}
	s.buf.WriteString(raw)
	s.cur.Len += n
	s.cur.LineEnd = s.line
}

// full reports whether the document exceeds what is kept for one file.
func (s *splitter) full() bool {
	return s.cur.Pos+s.cur.Len > maxChars || len(s.frags) > maxFragments
}

func (s *splitter) done() []Fragment {
	s.flush(s.line)
	return s.frags
}

func byteOffset(s string, runes int) int {
	for i := range s {
		if runes == 0 {
			return i
		}
		runes--
	}
	return len(s)
}

func truncate(s string, runes int) string { return s[:byteOffset(s, runes)] }

func joinNonEmpty(parts []string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " > ")
}

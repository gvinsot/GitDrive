// Package extract turns file contents into fragments that keep their
// position in the document, so that every excerpt can be cited.
package extract

import (
	"bytes"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ParserVersion must change whenever the fragments produced for the same
// bytes change. It is part of the index cache key.
const ParserVersion = "text-1"

// MaxFileSize bounds the size of extracted documents.
const MaxFileSize = 10 << 20

const maxFragmentRunes = 1500

// Reasons why a document has no text.
const (
	ReasonUnsupported = "UNSUPPORTED_FORMAT"
	ReasonTooLarge    = "TOO_LARGE"
	ReasonNotText     = "NOT_UTF8_TEXT"
)

// Fragment is a contiguous part of a document. Concatenating the fragments of
// a document gives back its exact text. Pos and Len count Unicode characters.
type Fragment struct {
	Pos, Len           int
	LineStart, LineEnd int
	Section            string
	Text               string
}

var unsupported = map[string]bool{
	"pdf": true, "doc": true, "docx": true, "xls": true, "xlsx": true, "ppt": true, "pptx": true,
	"odt": true, "ods": true, "odp": true, "epub": true, "rtf": true,
	"zip": true, "gz": true, "7z": true, "tar": true, "rar": true,
	"png": true, "jpg": true, "jpeg": true, "gif": true, "webp": true, "heic": true, "tiff": true,
	"mp3": true, "mp4": true, "mov": true, "wav": true,
}

// Ext returns the lower-case extension of a file name, without its dot.
func Ext(name string) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
}

// Precheck returns the reason to skip a document without reading it, or "".
func Precheck(name string, size int64) string {
	switch {
	case unsupported[Ext(name)]:
		return ReasonUnsupported
	case size > MaxFileSize:
		return ReasonTooLarge
	}
	return ""
}

var headingRE = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.+?)[ \t]*#*[ \t]*$`)

// Text splits a text document. A non-empty reason means it is not readable.
func Text(name string, data []byte) (frags []Fragment, reason string) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, ReasonNotText
	}
	ext := Ext(name)
	markdown := ext == "md" || ext == "markdown"

	var (
		buf      strings.Builder
		cur      = Fragment{LineStart: 1}
		headings [6]string
		fence    string
	)
	flush := func(nextLine int) {
		if cur.Len > 0 {
			cur.Text = buf.String()
			frags = append(frags, cur)
		}
		buf.Reset()
		cur = Fragment{Pos: cur.Pos + cur.Len, LineStart: nextLine, Section: cur.Section}
	}
	line := 0
	for raw := range strings.SplitAfterSeq(string(data), "\n") {
		if raw == "" {
			continue
		}
		line++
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
					flush(line)
					level := len(m[1])
					headings[level-1] = truncate(m[2], 200)
					clear(headings[level:])
					cur.Section = joinNonEmpty(headings[:level])
				}
			}
		}
		n := utf8.RuneCountInString(raw)
		if cur.Len > 0 && cur.Len+n > maxFragmentRunes {
			flush(line)
		}
		// A single line may exceed the fragment size.
		for n > maxFragmentRunes {
			cut := byteOffset(raw, maxFragmentRunes)
			buf.WriteString(raw[:cut])
			cur.Len, cur.LineEnd = maxFragmentRunes, line
			flush(line)
			raw, n = raw[cut:], n-maxFragmentRunes
		}
		buf.WriteString(raw)
		cur.Len += n
		cur.LineEnd = line
	}
	flush(line)
	return frags, ""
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

package console

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"go.yaml.in/yaml/v4"

	"github.com/gvinsot/GitDrive/internal/extract"
)

// Limits of what is shown on a page. What exceeds them is announced.
const (
	maxShown = 1 << 20 // Bytes of a text.
	maxNodes = 5000    // Values of a JSON or YAML document.
	maxDepth = 60
	maxRows  = 1000
)

// preview is a file made readable. Documents are untrusted: everything is
// escaped by the templates, except HTML, which goldmark builds without raw
// markup nor dangerous links.
type preview struct {
	Kind    string // markdown, data, table, text, pages, none, or that of a media
	HTML    template.HTML
	Data    []*dataNode
	Rows    [][]string
	Lines   []string
	Pages   []extract.Fragment
	Problem string
	Notice  string
	Pretty  bool // The format has a formatted view, besides its source.
}

var pretty = map[string]bool{"md": true, "markdown": true, "json": true, "yml": true, "yaml": true, "csv": true}

var reasons = map[string]string{
	extract.ReasonUnsupported: "Ce format n'a pas d'aperçu.",
	extract.ReasonTooLarge:    "Ce fichier est trop volumineux pour être affiché.",
	extract.ReasonNotText:     "Ce fichier n'est pas un texte UTF-8.",
	extract.ReasonNoTextLayer: "Ce document ne contient pas de texte, seulement des images.",
	extract.ReasonInvalid:     "Ce fichier est illisible ou endommagé.",
	extract.ReasonNoParser:    "La lecture de ce format n'est pas installée sur le serveur.",
}

func noPreview(reason string) preview { return preview{Kind: "none", Problem: reasons[reason]} }

// render makes a file readable. image gives the address of an image from its
// path in a Markdown document, or "" to only show its description.
func render(ctx context.Context, format string, data []byte, source bool, image func(string) string) (preview, error) {
	switch format {
	case "pdf", "docx", "xlsx":
		frags, reason, err := extract.Document(ctx, format, data)
		if err != nil {
			return preview{}, err
		}
		if reason != "" {
			return noPreview(reason), nil
		}
		v := preview{Kind: "pages"}
		size := 0
		for _, f := range frags {
			if size += len(f.Text); size > maxShown {
				v.Notice = "Document long : seul le début est affiché."
				break
			}
			// Fragments split long paragraphs: join those of a same place.
			if n := len(v.Pages); n > 0 && v.Pages[n-1].Page == f.Page && v.Pages[n-1].Section == f.Section {
				v.Pages[n-1].Text += f.Text
				continue
			}
			v.Pages = append(v.Pages, f)
		}
		return v, nil
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return noPreview(extract.ReasonNotText), nil
	}
	var v preview
	if m := browserFormats[format]; m.Text {
		v.Pretty = true
		if !source {
			if v.Kind = m.Kind; m.Kind == "page" {
				v.Notice = "Les scripts et les contenus externes de cette page ne sont pas chargés."
			}
			return v, nil
		}
	}
	if pretty[format] && !source {
		switch {
		case len(data) > maxShown:
			v.Notice = "Fichier trop volumineux pour la mise en forme."
		case format == "md" || format == "markdown":
			html, err := markdown(data, image)
			if !errors.Is(err, errTooComplex) {
				return preview{Kind: "markdown", HTML: html, Pretty: true}, err
			}
			v.Notice = tooComplex
		case format == "csv":
			rows, more, err := table(data)
			if err == nil && len(rows) > 0 {
				v = preview{Kind: "table", Rows: rows, Pretty: true}
				if more {
					v.Notice = fmt.Sprintf("Seules les %d premières lignes sont affichées.", maxRows)
				}
				return v, nil
			}
			if err != nil {
				v.Problem = "CSV invalide : " + err.Error()
			}
		default:
			parse := parseYAML
			if format == "json" {
				parse = parseJSON
			}
			nodes, err := parse(data)
			switch {
			case errors.Is(err, errTooComplex):
				v.Notice = tooComplex
			case err != nil:
				v.Problem = strings.ToUpper(strings.Replace(format, "yml", "yaml", 1)) + " invalide : " + err.Error()
			case len(nodes) > 0:
				return preview{Kind: "data", Data: nodes, Pretty: true}, nil
			}
		}
	}
	v.Kind, v.Pretty = "text", v.Pretty || pretty[format]
	text := string(data)
	if len(text) > maxShown {
		text = strings.ToValidUTF8(text[:maxShown], "")
		v.Notice = "Fichier long : seul le premier mébioctet est affiché."
	}
	v.Lines = strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	return v, nil
}

// Some texts, such as "[a](" repeated, take goldmark a time that grows with the
// square of their longest block: minutes for a mebibyte. Common documents take
// a few milliseconds.
const (
	maxFormatting = 2 * time.Second
	maxBlock      = 64 << 10 // Bytes of consecutive lines without a blank one.
)

// tooDense reports whether a Markdown document has a block over maxBlock.
func tooDense(data []byte) bool {
	size := 0
	for line := range bytes.Lines(data) {
		if size += len(line); len(bytes.Trim(line, " \t\r\n")) == 0 {
			size = 0
		} else if size > maxBlock {
			return true
		}
	}
	return false
}

// deadline is an inline parser that recognizes nothing, but ends the
// conversion, which has no other way to be interrupted, between two marks.
type deadline struct{ at time.Time }

func (deadline) Trigger() []byte { return []byte("[]()!<>*_~`&:") }

func (d deadline) Parse(ast.Node, text.Reader, parser.Context) ast.Node {
	if time.Now().After(d.at) {
		panic(errTooComplex)
	}
	return nil
}

// markdown returns errTooComplex for a document that takes too long to format.
func markdown(data []byte, image func(string) string) (html template.HTML, err error) {
	if tooDense(data) {
		return "", errTooComplex
	}
	defer func() {
		if e := recover(); e == errTooComplex {
			html, err = "", errTooComplex
		} else if e != nil {
			panic(e)
		}
	}()
	md := goldmark.New(
		goldmark.WithParserOptions(parser.WithInlineParsers(util.Prioritized(deadline{time.Now().Add(maxFormatting)}, 0))),
		goldmark.WithExtensions(extension.Linkify, extension.Strikethrough, extension.TaskList,
			// Inline styles are refused by the content security policy.
			extension.NewTable(extension.WithTableCellAlignMethod(extension.TableCellAlignAttribute))),
		goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(images{image}, 100))))
	var b bytes.Buffer
	err = md.Convert(data, &b)
	return template.HTML(b.String()), err
}

// images shows the images of the workspace. Others would disclose the reading
// to their host: only their description is shown.
type images struct{ address func(string) string }

func (m images) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindImage, func(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		var alt strings.Builder
		_ = ast.Walk(n, func(c ast.Node, in bool) (ast.WalkStatus, error) {
			if t, ok := c.(*ast.Text); ok && in {
				alt.Write(t.Segment.Value(source))
			}
			return ast.WalkContinue, nil
		})
		text := template.HTMLEscapeString(alt.String())
		address := ""
		if u, err := url.Parse(string(n.(*ast.Image).Destination)); err == nil && !u.IsAbs() && u.Host == "" && u.Path != "" && m.address != nil {
			address = m.address(u.Path)
		}
		if address == "" {
			_, _ = w.WriteString(`<span class="no-image">Image : ` + text + `</span>`)
		} else {
			_, _ = w.WriteString(`<img src="` + template.HTMLEscapeString(address) + `" alt="` + text + `">`)
		}
		return ast.WalkSkipChildren, nil
	})
}

func table(data []byte) (rows [][]string, more bool, err error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord, r.LazyQuotes = -1, true
	first, _, _ := strings.Cut(string(data), "\n")
	for _, sep := range []rune{';', '\t'} {
		if strings.Count(first, string(sep)) > strings.Count(first, string(r.Comma)) {
			r.Comma = sep
		}
	}
	for {
		row, err := r.Read()
		if errors.Is(err, io.EOF) {
			return rows, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if len(rows) > maxRows { // The first row is the header.
			return rows, true, nil
		}
		rows = append(rows, row)
	}
}

// dataNode is a value of a JSON or YAML document.
type dataNode struct {
	Key      string
	Named    bool // Key is meaningful, even if empty.
	Kind     string
	Value    string
	Children []*dataNode
	Open     bool
}

const tooComplex = "Document trop complexe pour la mise en forme."

var errTooComplex = errors.New("too complex to be formatted")

type dataParser struct{ count int }

func (p *dataParser) enter(depth int) error {
	if p.count++; p.count > maxNodes || depth > maxDepth {
		return errTooComplex
	}
	return nil
}

func parseJSON(data []byte) ([]*dataNode, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	n, err := new(dataParser).json(d, 0)
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = errors.New("fin de fichier inattendue")
		}
		return nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("contenu inattendu après la première valeur")
	}
	return []*dataNode{n}, nil
}

// json reads one value, keeping the order of the keys.
func (p *dataParser) json(d *json.Decoder, depth int) (*dataNode, error) {
	if err := p.enter(depth); err != nil {
		return nil, err
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch v := t.(type) {
	case json.Delim:
		n := &dataNode{Kind: "list", Open: depth < 3}
		if v == '{' {
			n.Kind = "map"
		}
		for d.More() {
			key := ""
			if v == '{' {
				k, err := d.Token()
				if err != nil {
					return nil, err
				}
				key, _ = k.(string)
			}
			c, err := p.json(d, depth+1)
			if err != nil {
				return nil, err
			}
			c.Key, c.Named = key, v == '{'
			n.Children = append(n.Children, c)
		}
		_, err := d.Token()
		return n, err
	case string:
		return &dataNode{Kind: "string", Value: v}, nil
	case nil:
		return &dataNode{Kind: "null", Value: "null"}, nil
	case bool:
		return &dataNode{Kind: "bool", Value: fmt.Sprint(v)}, nil
	}
	return &dataNode{Kind: "number", Value: fmt.Sprint(t)}, nil
}

func parseYAML(data []byte) ([]*dataNode, error) {
	d, p := yaml.NewDecoder(bytes.NewReader(data)), &dataParser{}
	var out []*dataNode
	for {
		var doc yaml.Node
		if err := d.Decode(&doc); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		for _, c := range doc.Content {
			n, err := p.yaml(c, 0)
			if err != nil {
				return nil, err
			}
			out = append(out, n)
		}
	}
}

// yaml converts a value. Aliases are shown, not followed: they could expand
// without limit.
func (p *dataParser) yaml(y *yaml.Node, depth int) (*dataNode, error) {
	if err := p.enter(depth); err != nil {
		return nil, err
	}
	n := &dataNode{Value: y.Value, Open: depth < 3}
	switch y.Kind {
	case yaml.MappingNode, yaml.SequenceNode:
		n.Kind = "list"
		step := 1
		if y.Kind == yaml.MappingNode {
			n.Kind, step = "map", 2
		}
		for i := 0; i+step-1 < len(y.Content); i += step {
			c, err := p.yaml(y.Content[i+step-1], depth+1)
			if err != nil {
				return nil, err
			}
			if step == 2 {
				c.Key, c.Named = y.Content[i].Value, true
			}
			n.Children = append(n.Children, c)
		}
	case yaml.AliasNode:
		n.Kind, n.Value = "alias", "*"+y.Value
	default:
		switch y.ShortTag() {
		case "!!int", "!!float":
			n.Kind = "number"
		case "!!bool":
			n.Kind = "bool"
		case "!!null":
			n.Kind, n.Value = "null", "null"
		default:
			n.Kind = "string"
		}
	}
	return n, nil
}

// imageAddress resolves the images of a Markdown file of a repository.
func imageAddress(ws, file string) func(string) string {
	return func(dest string) string {
		p := dest
		if !strings.HasPrefix(p, "/") {
			p = path.Join(path.Dir(file), dest)
		}
		p = path.Clean(p)
		if browserFormats[extract.Ext(p)].Kind != "image" {
			return ""
		}
		return spaceLink(ws, "raw", p)
	}
}

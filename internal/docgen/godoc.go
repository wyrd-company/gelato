package main

import (
	"fmt"
	"go/ast"
	"go/doc"
	"go/doc/comment"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// goPackage is the documentation of one package in this repository, read
// from its source.
type goPackage struct {
	dir string
	doc *doc.Package
}

// loadPackage parses the non-test Go files in dir, relative to root.
func loadPackage(root, dir string) (*goPackage, error) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return nil, err
	}
	var files []*ast.File
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(root, dir, name), nil, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	p, err := doc.NewFromFiles(fset, files, "github.com/wyrd-company/gelato/"+dir, doc.PreserveAST)
	if err != nil {
		return nil, err
	}
	return &goPackage{dir: dir, doc: p}, nil
}

// typ returns the documentation of the named type.
func (p *goPackage) typ(name string) (*doc.Type, error) {
	for _, t := range p.doc.Types {
		if t.Name == name {
			return t, nil
		}
	}
	return nil, fmt.Errorf("%s: no type %s", p.dir, name)
}

// structField is a field of a struct type, as written in the source.
type structField struct {
	name     string // Go name; the type name for an embedded field
	embedded bool
	expr     ast.Expr
	tag      string
	doc      string // the doc comment, or else the line comment
}

// fields returns the fields of the named struct type in source order.
func (p *goPackage) fields(name string) ([]structField, error) {
	t, err := p.typ(name)
	if err != nil {
		return nil, err
	}
	spec, ok := t.Decl.Specs[0].(*ast.TypeSpec)
	if !ok {
		return nil, fmt.Errorf("%s: %s is not a type", p.dir, name)
	}
	st, ok := spec.Type.(*ast.StructType)
	if !ok {
		return nil, fmt.Errorf("%s: %s is not a struct", p.dir, name)
	}
	var out []structField
	for _, f := range st.Fields.List {
		text := f.Doc.Text()
		if text == "" {
			text = f.Comment.Text()
		}
		var tag string
		if f.Tag != nil {
			tag, err = strconv.Unquote(f.Tag.Value)
			if err != nil {
				return nil, err
			}
		}
		if len(f.Names) == 0 {
			id, ok := f.Type.(*ast.Ident)
			if !ok {
				return nil, fmt.Errorf("%s: %s embeds an unsupported type", p.dir, name)
			}
			out = append(out, structField{name: id.Name, embedded: true, expr: f.Type, tag: tag, doc: text})
			continue
		}
		for _, n := range f.Names {
			out = append(out, structField{name: n.Name, expr: f.Type, tag: tag, doc: text})
		}
	}
	return out, nil
}

// constant is a documented string constant.
type constant struct {
	name  string
	value string
	doc   string
	pos   token.Pos
}

// constants returns the package-level string constants whose names start
// with prefix, in source order, including those grouped under a type.
func (p *goPackage) constants(prefix string) ([]constant, error) {
	groups := append([]*doc.Value{}, p.doc.Consts...)
	for _, t := range p.doc.Types {
		groups = append(groups, t.Consts...)
	}
	var out []constant
	for _, g := range groups {
		for _, spec := range g.Decl.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, prefix) || !n.IsExported() {
					continue
				}
				if i >= len(vs.Values) {
					return nil, fmt.Errorf("%s: constant %s has no value of its own", p.dir, n.Name)
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return nil, fmt.Errorf("%s: constant %s is not a string literal", p.dir, n.Name)
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					return nil, err
				}
				text := vs.Doc.Text()
				if text == "" {
					text = vs.Comment.Text()
				}
				out = append(out, constant{name: n.Name, value: value, doc: text, pos: n.Pos()})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].pos < out[j].pos })
	return out, nil
}

// describe turns a Go doc comment about name into one line for a reader of
// the reference: it drops a leading "Name is", "Name are" or "Name", as Go
// comments start, and joins the lines.
func describe(name, text string) string {
	words := strings.Fields(text)
	if len(words) > 0 && words[0] == name {
		words = words[1:]
		if len(words) > 0 && (words[0] == "is" || words[0] == "are") {
			words = words[1:]
		}
	}
	return capitalize(strings.Join(words, " "))
}

// describeMarkdown renders a Go doc comment about name as Markdown, dropping
// a leading "Name is", "Name are" or "Name" as describe does.
func describeMarkdown(name, text string, level int) string {
	text = strings.TrimLeft(text, " \t\n")
	if rest, ok := strings.CutPrefix(text, name+" "); ok {
		for _, verb := range []string{"is ", "are "} {
			if r, ok := strings.CutPrefix(rest, verb); ok {
				rest = r
				break
			}
		}
		text = capitalize(rest)
	}
	return markdown(text, level)
}

// body returns a doc comment without its first paragraph, the synopsis
// that Go documentation writes for Go developers.
func body(text string) string {
	_, rest, _ := strings.Cut(strings.TrimSpace(text), "\n\n")
	return rest
}

// funcDoc returns the doc comment of the named function.
func (p *goPackage) funcDoc(name string) (string, error) {
	for _, f := range p.doc.Funcs {
		if f.Name == name {
			if strings.TrimSpace(f.Doc) == "" {
				return "", fmt.Errorf("%s: function %s has no doc comment", p.dir, name)
			}
			return f.Doc, nil
		}
	}
	return "", fmt.Errorf("%s: no function %s", p.dir, name)
}

func capitalize(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

// markdown renders a Go doc comment as Markdown, keeping its text as written
// so that a comment may use Markdown code spans. Its headings start at level.
func markdown(text string, level int) string {
	var p comment.Parser
	d := p.Parse(text)
	var b strings.Builder
	for i, block := range d.Content {
		if i > 0 {
			b.WriteString("\n")
		}
		writeBlock(&b, block, level, "")
	}
	return b.String()
}

func writeBlock(b *strings.Builder, block comment.Block, level int, indent string) {
	switch x := block.(type) {
	case *comment.Paragraph:
		writeLines(b, strings.Join(strings.Fields(plain(x.Text)), " "), indent)
	case *comment.Heading:
		fmt.Fprintf(b, "%s%s %s\n", indent, strings.Repeat("#", level), plain(x.Text))
	case *comment.Code:
		fmt.Fprintf(b, "%s```text\n", indent)
		writeLines(b, strings.TrimSuffix(x.Text, "\n"), indent)
		fmt.Fprintf(b, "%s```\n", indent)
	case *comment.List:
		for _, item := range x.Items {
			marker := "- "
			if item.Number != "" {
				marker = item.Number + ". "
			}
			for j, c := range item.Content {
				var inner strings.Builder
				writeBlock(&inner, c, level, "")
				text := strings.TrimSuffix(inner.String(), "\n")
				pad := strings.Repeat(" ", len(marker))
				lines := strings.Split(text, "\n")
				for k, line := range lines {
					switch {
					case j == 0 && k == 0:
						fmt.Fprintf(b, "%s%s%s\n", indent, marker, line)
					case line == "":
						b.WriteString("\n")
					default:
						fmt.Fprintf(b, "%s%s%s\n", indent, pad, line)
					}
				}
				if j < len(item.Content)-1 {
					b.WriteString("\n")
				}
			}
		}
	}
}

func writeLines(b *strings.Builder, text, indent string) {
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			b.WriteString("\n")
			continue
		}
		fmt.Fprintf(b, "%s%s\n", indent, line)
	}
}

// plain returns the text of a doc comment span as written.
func plain(text []comment.Text) string {
	var b strings.Builder
	for _, t := range text {
		switch x := t.(type) {
		case comment.Plain:
			b.WriteString(string(x))
		case comment.Italic:
			b.WriteString(string(x))
		case *comment.Link:
			fmt.Fprintf(&b, "[%s](%s)", plain(x.Text), x.URL)
		case *comment.DocLink:
			b.WriteString(plain(x.Text))
		}
	}
	return b.String()
}

// cell escapes text for a Markdown table cell.
func cell(text string) string {
	return strings.ReplaceAll(text, "|", `\|`)
}

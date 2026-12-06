// Command docscheck checks the user documentation in docs/user/ as wyrd.foo
// publishes it, so that a page that works in the repository cannot break once
// published.
//
// Run it from the repository root:
//
//	go run ./internal/docscheck
//
// It fails, listing every problem, when:
//
//   - a page links to a file or heading that does not exist, to a file
//     outside docs/user/, which is not published, or to a design document
//     under docs/ elsewhere, also through a GitHub URL;
//   - a page links to a file that docs.yml does not list in assets, which
//     wyrd.foo does not publish;
//   - a listed asset does not exist, or no page links to it and no product
//     field names it, so wyrd.foo does not publish it;
//   - a file in docs/user/ is neither a page, docs.yml, the changelog nor a
//     listed asset;
//   - a page names no product of docs.yml, or the product's nav does not list
//     each of its pages exactly once.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/extension"
	"github.com/yuin/goldmark/v2/parser"
	"github.com/yuin/goldmark/v2/util"
	"gopkg.in/yaml.v3"
)

// docsDir is the published documentation folder, relative to the repository
// root.
const docsDir = "docs/user"

// changelog is the docs unit changelog, which is data and not a page.
const changelog = "CHANGELOG.md"

func main() {
	root := flag.String("root", ".", "path of the repository root")
	flag.Parse()

	if err := run(*root, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "docscheck:", err)
		os.Exit(1)
	}
}

func run(root string, out io.Writer) error {
	problems, summary, err := check(filepath.Join(root, filepath.FromSlash(docsDir)))
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(out, p)
		}
		return fmt.Errorf("%s has %d problem(s)", docsDir, len(problems))
	}
	fmt.Fprintf(out, "%s: %s\n", docsDir, summary)
	return nil
}

// manifest is the part of docs.yml that the checks read.
type manifest struct {
	Assets   []string           `yaml:"assets"`
	Products map[string]product `yaml:"products"`
}

type product struct {
	Logo        string  `yaml:"logo"`
	LogoDark    string  `yaml:"logo-dark"`
	Favicon     string  `yaml:"favicon"`
	SocialImage string  `yaml:"social-image"`
	Media       []media `yaml:"media"`
	Nav         []struct {
		Section string `yaml:"section"`
		Groups  []struct {
			Group string   `yaml:"group"`
			Pages []string `yaml:"pages"`
		} `yaml:"groups"`
	} `yaml:"nav"`
}

type media struct {
	Src string `yaml:"src"`
}

// page is a Markdown page in docs/user/.
type page struct {
	rel     string // path relative to docs/user/, with slashes
	product string
	body    []byte // the Markdown after the front matter
	line    int    // the line of the body's first byte in the file
	anchors map[string]bool
}

// check runs every check on the docs folder at dir and returns the problems
// found, sorted, and a summary of what passed.
func check(dir string) ([]string, string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "docs.yml"))
	if err != nil {
		return nil, "", err
	}
	var m manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, "", fmt.Errorf("docs.yml: %w", err)
	}

	var problems []string
	report := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	pages := map[string]*page{}
	var others []string
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case rel == "docs.yml" || rel == changelog:
		case strings.HasSuffix(rel, ".md"):
			pg, err := readPage(p, rel)
			if err != nil {
				report("%s: %v", rel, err)
				return nil
			}
			pages[rel] = pg
		default:
			others = append(others, rel)
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}

	listed := map[string]bool{}
	for _, a := range m.Assets {
		if listed[a] {
			report("docs.yml: asset %s is listed twice", a)
		}
		listed[a] = true
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(a))); err != nil {
			report("docs.yml: asset %s does not exist in %s", a, docsDir)
		}
	}
	for _, rel := range others {
		if !listed[rel] {
			report("%s: not listed in docs.yml assets, so wyrd.foo does not publish it", rel)
		}
	}

	// used records the listed assets that a product field names or a page
	// links to: wyrd.foo publishes only those.
	used := map[string]bool{}
	for key, p := range m.Products {
		fields := map[string]string{"logo": p.Logo, "logo-dark": p.LogoDark, "favicon": p.Favicon, "social-image": p.SocialImage}
		for i, item := range p.Media {
			fields[fmt.Sprintf("media[%d].src", i)] = item.Src
		}
		for field, value := range fields {
			if value == "" {
				continue
			}
			if !listed[value] {
				report("docs.yml: products.%s.%s names %s, which assets does not list", key, field, value)
			}
			used[value] = true
		}
	}

	links := 0
	for _, rel := range sortedKeys(pages) {
		pg := pages[rel]
		if _, ok := m.Products[pg.product]; !ok {
			report("%s: front matter names product %q, which docs.yml does not have", rel, pg.product)
		}
		for _, l := range pg.links() {
			links++
			if msg := resolve(pg, l.dest, pages, listed, used); msg != "" {
				report("%s:%d: link %s %s", rel, pg.line+l.line, l.dest, msg)
			}
		}
	}

	for _, a := range m.Assets {
		if !used[a] {
			report("docs.yml: asset %s is listed, but no page links to it and no product field names it, so wyrd.foo does not publish it", a)
		}
	}

	navProblems := checkNav(m, pages)
	problems = append(problems, navProblems...)

	sort.Strings(problems)
	summary := fmt.Sprintf("%d pages, %d links and %d assets check out", len(pages), links, len(m.Assets))
	return problems, summary, nil
}

// checkNav checks that each product's nav lists each of its pages exactly
// once, and nothing else.
func checkNav(m manifest, pages map[string]*page) []string {
	var problems []string
	for _, key := range sortedKeys(m.Products) {
		slugs := map[string]string{} // slug to page path
		for rel, pg := range pages {
			if pg.product == key {
				slugs[strings.TrimSuffix(path.Base(rel), ".md")] = rel
			}
		}
		seen := map[string]int{}
		for _, s := range m.Products[key].Nav {
			for _, g := range s.Groups {
				for _, slug := range g.Pages {
					seen[slug]++
					if _, ok := slugs[slug]; !ok {
						problems = append(problems, fmt.Sprintf("docs.yml: products.%s.nav lists %s in %s / %s, which is not a page of the product", key, slug, s.Section, g.Group))
					}
				}
			}
		}
		for _, slug := range sortedKeys(slugs) {
			switch n := seen[slug]; {
			case n == 0:
				problems = append(problems, fmt.Sprintf("%s: products.%s.nav does not list the page %s", slugs[slug], key, slug))
			case n > 1:
				problems = append(problems, fmt.Sprintf("%s: products.%s.nav lists the page %s %d times", slugs[slug], key, slug, n))
			}
		}
	}
	return problems
}

// designDocs matches a URL of a file in the repository's docs/ folder outside
// docs/user/: the design documents, which are not published.
var designDocs = regexp.MustCompile(`^https?://(?:github\.com/wyrd-company/gelato/(?:blob|tree|raw)/[^/]+|raw\.githubusercontent\.com/wyrd-company/gelato/[^/]+)/docs/`)

// resolve checks one link of pg and records the asset it uses. It returns
// what is wrong with the link, or "" when it resolves as published.
func resolve(pg *page, dest string, pages map[string]*page, listed, used map[string]bool) string {
	u, err := url.Parse(dest)
	if err != nil {
		return "cannot be parsed: " + err.Error()
	}
	if u.Scheme != "" || u.Host != "" {
		if designDocs.MatchString(dest) && !strings.Contains(dest, "/docs/user/") {
			return "points into the design documents, which are not published"
		}
		return ""
	}
	if u.Path == "" {
		if u.Fragment != "" && !pg.anchors[u.Fragment] {
			return "names a heading this page does not have"
		}
		return ""
	}
	if strings.HasPrefix(u.Path, "/") {
		return "is absolute; link to pages and assets by a path relative to the page"
	}
	target := path.Join(path.Dir(pg.rel), u.Path)
	if target == ".." || strings.HasPrefix(target, "../") {
		if strings.HasPrefix(target, "../") && !strings.HasPrefix(target, "../../") {
			return "points into docs/, outside " + docsDir + ": design documents are not published"
		}
		return "points outside " + docsDir + ", which wyrd.foo does not publish"
	}
	if target == changelog {
		return ""
	}
	if strings.HasSuffix(target, ".md") {
		to, ok := pages[target]
		if !ok {
			return "names a page that does not exist"
		}
		if u.Fragment != "" && !to.anchors[u.Fragment] {
			return "names a heading " + target + " does not have"
		}
		return ""
	}
	if !listed[target] {
		return "names " + target + ", which docs.yml assets does not list, so wyrd.foo does not publish it"
	}
	used[target] = true
	return ""
}

// link is a link or image destination in a page body.
type link struct {
	dest string
	line int // zero-based line in the body
}

// htmlURL matches the URL attributes of raw HTML in a page.
var htmlURL = regexp.MustCompile(`(?i)\b(?:href|src)\s*=\s*["']([^"']+)["']`)

// Goldmark v2 includes a separate HTML block closing line in the segments.
// Skip those lines to preserve the existing link checks.
var htmlBlockEnd = map[ast.HTMLBlockKind]*regexp.Regexp{
	ast.HTMLBlockKind1: regexp.MustCompile(`(?i)</(?:script|pre|style|textarea)>`),
	ast.HTMLBlockKind2: regexp.MustCompile(`-->`),
	ast.HTMLBlockKind3: regexp.MustCompile(`\?>`),
	ast.HTMLBlockKind4: regexp.MustCompile(`>`),
	ast.HTMLBlockKind5: regexp.MustCompile(`\]\]>`),
}

var markdown = parser.New(parser.WithExtensions(extension.NewGFMParser()))

// links returns the destinations of the page's links and images, outside
// code.
func (pg *page) links() []link {
	var links []link
	lineOf := func(offset int) int { return bytes.Count(pg.body[:offset], []byte("\n")) }
	doc := markdown.Parse(pg.body)
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Link:
			links = append(links, link{n.Destination.Str(pg.body), lineOf(firstOffset(n, pg.body))})
		case *ast.Image:
			links = append(links, link{n.Destination.Str(pg.body), lineOf(firstOffset(n, pg.body))})
		case *ast.RawHTML:
			for _, s := range n.Value.Indices() {
				for _, m := range htmlURL.FindAllSubmatch(pg.body[s.Start:s.Stop], -1) {
					links = append(links, link{string(m[1]), lineOf(s.Start)})
				}
			}
		case *ast.HTMLBlock:
			segments := n.Value.Segments()
			if end := htmlBlockEnd[n.HTMLBlockKind]; end != nil && len(segments) > 1 && end.Match(segments[len(segments)-1].Bytes(pg.body)) {
				segments = segments[:len(segments)-1]
			}
			for _, s := range segments {
				for _, m := range htmlURL.FindAllSubmatch(s.Bytes(pg.body), -1) {
					links = append(links, link{string(m[1]), lineOf(s.Start)})
				}
			}
		}
		return ast.WalkContinue, nil
	})
	return links
}

// firstOffset returns the source offset of the first text or code inside n, or 0.
func firstOffset(n ast.Node, source []byte) int {
	offset := 0
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		pos := c.Pos()
		if pos < 0 {
			return ast.WalkContinue, nil
		}
		switch c := c.(type) {
		case *ast.Text:
			offset = pos
		case *ast.CodeSpan:
			offset = pos + codeSpanTrim(c.Value.Bytes(source))
		default:
			return ast.WalkContinue, nil
		}
		return ast.WalkStop, nil
	})
	return offset
}

// readPage reads a page and its front matter, and collects its heading
// anchors.
func readPage(file, rel string) (*page, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	front, body, ok := strings.Cut(strings.TrimPrefix(string(data), "---\n"), "\n---\n")
	if !strings.HasPrefix(string(data), "---\n") || !ok {
		return nil, errors.New("no front matter: start the page with --- and the title and product")
	}
	var meta struct {
		Title   string `yaml:"title"`
		Product string `yaml:"product"`
	}
	if err := yaml.Unmarshal([]byte(front), &meta); err != nil {
		return nil, fmt.Errorf("front matter: %w", err)
	}
	if meta.Title == "" {
		return nil, errors.New("front matter has no title")
	}
	pg := &page{
		rel:     rel,
		product: meta.Product,
		body:    []byte(body),
		line:    strings.Count(front, "\n") + 4,
		anchors: map[string]bool{},
	}
	doc := markdown.Parse(pg.body)
	counts := map[string]int{}
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if h, ok := n.(*ast.Heading); ok && entering {
			slug := slugify(plainText(h, pg.body))
			if n := counts[slug]; n > 0 {
				pg.anchors[fmt.Sprintf("%s-%d", slug, n)] = true
			} else {
				pg.anchors[slug] = true
			}
			counts[slug]++
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return pg, nil
}

// plainText returns the text of n and its descendants, code included.
func plainText(n ast.Node, source []byte) string {
	var b strings.Builder
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch c := c.(type) {
		case *ast.Text:
			b.Write(c.Value.Bytes(source))
		case *ast.CodeSpan:
			raw := c.Value.Bytes(source)
			trim := codeSpanTrim(raw)
			b.Write(raw[trim : len(raw)-trim])
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}

// codeSpanTrim returns the bytes to trim at each end of a code span. The
// source line endings are kept for existing heading anchors and diagnostics.
func codeSpanTrim(raw []byte) int {
	if len(raw) < 2 || util.IsBlank(raw) {
		return 0
	}
	first, last := raw[0], raw[len(raw)-1]
	if (first == ' ' || first == '\n') && (last == ' ' || last == '\n') {
		return 1
	}
	return 0
}

// slugify returns a heading's anchor as GitHub and wyrd.foo make it: lower
// case, spaces as hyphens, and only letters, digits, hyphens and underscores
// kept.
func slugify(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), unicode.IsMark(r), r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		}
	}
	return b.String()
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

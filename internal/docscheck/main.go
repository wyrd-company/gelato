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
//     each of its pages exactly once;
//   - a fenced code block's closing fence shares its line with other text,
//     as in "--flag X ```": the block does not close there, and runs on to
//     the end of the page or swallows the next block.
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

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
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
		for _, line := range pg.strayFences() {
			report("%s:%d: a code block's closing fence follows other text on the line, so the block does not close; put the fence on a line of its own", rel, pg.line+line)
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

var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM))

// links returns the destinations of the page's links and images, outside
// code.
func (pg *page) links() []link {
	var links []link
	lineOf := func(offset int) int { return bytes.Count(pg.body[:offset], []byte("\n")) }
	doc := markdown.Parser().Parse(text.NewReader(pg.body))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Link:
			links = append(links, link{string(n.Destination), lineOf(firstOffset(n))})
		case *ast.Image:
			links = append(links, link{string(n.Destination), lineOf(firstOffset(n))})
		case *ast.RawHTML:
			for i := 0; i < n.Segments.Len(); i++ {
				s := n.Segments.At(i)
				for _, m := range htmlURL.FindAllSubmatch(s.Value(pg.body), -1) {
					links = append(links, link{string(m[1]), lineOf(s.Start)})
				}
			}
		case *ast.HTMLBlock:
			for i := 0; i < n.Lines().Len(); i++ {
				s := n.Lines().At(i)
				for _, m := range htmlURL.FindAllSubmatch(s.Value(pg.body), -1) {
					links = append(links, link{string(m[1]), lineOf(s.Start)})
				}
			}
		}
		return ast.WalkContinue, nil
	})
	return links
}

// openingFence matches the line that opens a fenced code block, after any
// blockquote markers and list marker in front of it, and captures the fence.
var openingFence = regexp.MustCompile("^[ \\t>]*(?:(?:[-+*]|[0-9]{1,9}[.)])[ \\t]+)?(`{3,}|~{3,})")

// strayFences returns the zero-based lines of the body where a fenced code
// block was meant to close but did not: a line of the block that ends with
// a fence after other text, as in "--flag X ```", in a block that then runs
// on to the end of its container or takes in a later fence line. CommonMark
// closes a block only at a line holding nothing but the fence, so such a
// block swallows the rest of the page or the next block. Code spans, code
// that merely prints backticks, and blocks inside blockquotes and lists that
// close properly are not reported.
func (pg *page) strayFences() []int {
	var lines []int
	lineOf := func(offset int) int { return bytes.Count(pg.body[:offset], []byte("\n")) }
	doc := markdown.Parser().Parse(text.NewReader(pg.body))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		block, ok := n.(*ast.FencedCodeBlock)
		if !entering || !ok || block.Lines().Len() == 0 {
			return ast.WalkContinue, nil
		}
		first := block.Lines().At(0)
		fence := openingFenceOf(pg.body, first.Start)
		if fence == "" {
			return ast.WalkContinue, nil
		}
		stray := -1
		reopened := false
		for i := 0; i < block.Lines().Len(); i++ {
			seg := block.Lines().At(i)
			line := strings.TrimRight(string(seg.Value(pg.body)), " \t\r\n")
			trimmed := strings.TrimLeft(line, " \t")
			switch {
			case strings.HasPrefix(trimmed, fence):
				// A line that starts with the fence, such as the next
				// block's "```bash", inside this block.
				reopened = stray >= 0
			case stray < 0 && endsWithFence(line, fence):
				stray = lineOf(seg.Start)
			}
		}
		last := block.Lines().At(block.Lines().Len() - 1)
		if stray >= 0 && (reopened || !closedAfter(pg.body, last.Stop, fence)) {
			lines = append(lines, stray)
		}
		return ast.WalkContinue, nil
	})
	return lines
}

// openingFenceOf returns the fence on the line before offset, the line that
// opened the code block whose first line starts at offset, or "".
func openingFenceOf(body []byte, offset int) string {
	end := bytes.LastIndexByte(body[:offset], '\n')
	if end < 0 {
		return ""
	}
	start := bytes.LastIndexByte(body[:end], '\n') + 1
	m := openingFence.FindSubmatch(body[start:end])
	if m == nil {
		return ""
	}
	return string(m[1])
}

// endsWithFence reports whether line ends with a run of the fence's
// character at least as long as the fence, after other text.
func endsWithFence(line, fence string) bool {
	run := len(line) - len(strings.TrimRight(line, fence[:1]))
	return run >= len(fence) && strings.TrimSpace(line[:len(line)-run]) != ""
}

// closedAfter reports whether the line after offset, the end of a code
// block's last line, is a closing fence for fence.
func closedAfter(body []byte, offset int, fence string) bool {
	if offset > 0 && offset <= len(body) && body[offset-1] != '\n' {
		next := bytes.IndexByte(body[offset:], '\n')
		if next < 0 {
			return false
		}
		offset += next + 1
	}
	if offset >= len(body) {
		return false
	}
	line := body[offset:]
	if i := bytes.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	closing := strings.TrimRight(strings.TrimLeft(string(line), " \t>"), " \t\r")
	return strings.HasPrefix(closing, fence) && strings.Trim(closing, fence[:1]) == ""
}

// firstOffset returns the offset of the first text inside n, or 0.
func firstOffset(n ast.Node) int {
	offset := 0
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := c.(*ast.Text); ok && entering {
			offset = t.Segment.Start
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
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
	doc := markdown.Parser().Parse(text.NewReader(pg.body))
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
			b.Write(c.Segment.Value(source))
		case *ast.String:
			b.Write(c.Value)
		}
		return ast.WalkContinue, nil
	})
	return b.String()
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

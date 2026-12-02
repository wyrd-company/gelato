package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixture is a small docs folder that passes every check. Each test changes
// one file to break one rule.
var fixture = map[string]string{
	"docs.yml": `schemaVersion: 1
assets:
  - assets/logo.svg
  - assets/demo.gif
  - reference/definitions/messages.go
products:
  gelato:
    name: Gelato
    logo: assets/logo.svg
    media:
      - src: assets/demo.gif
        caption: A demo.
    nav:
      - section: Users
        groups:
          - group: Tutorials
            pages: [start]
      - section: References
        groups:
          - group: References
            pages: [messages]
`,
	"assets/logo.svg":                   "<svg/>",
	"assets/demo.gif":                   "GIF89a",
	"reference/definitions/messages.go": "package messages",
	"CHANGELOG.md":                      "# Changelog\n",
	"start.md": `---
title: Start
product: gelato
---

# Start here

![The demo](assets/demo.gif)

See [the messages](reference/messages.md#the-admin-envelope), [the steps](#start-here),
[the changelog](CHANGELOG.md) and [NATS](https://nats.io).

` + "```text\n[not a link](missing.md)\n```\n",
	"reference/messages.md": `---
# Generated.
title: Messages
product: gelato
---

## The ` + "`admin`" + ` envelope

Download [messages.go](definitions/messages.go). Back to [the start](../start.md).
`,
}

func writeFixture(t *testing.T, change map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{}
	for name, content := range fixture {
		files[name] = content
	}
	for name, content := range change {
		files[name] = content
	}
	for name, content := range files {
		if content == "" {
			continue // a removed file
		}
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestCheckPassesTheFixture(t *testing.T) {
	problems, summary, err := check(writeFixture(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Fatalf("problems in a valid folder:\n%s", strings.Join(problems, "\n"))
	}
	if summary != "2 pages, 7 links and 3 assets check out" {
		t.Errorf("summary = %q", summary)
	}
}

func TestCheckFindsEachProblem(t *testing.T) {
	start := fixture["start.md"]
	docs := fixture["docs.yml"]
	tests := []struct {
		name   string
		change map[string]string
		want   string
	}{
		{
			name:   "broken page link",
			change: map[string]string{"start.md": strings.Replace(start, "reference/messages.md#", "reference/message.md#", 1)},
			want:   "start.md:10: link reference/message.md#the-admin-envelope names a page that does not exist",
		},
		{
			name:   "missing heading in another page",
			change: map[string]string{"start.md": strings.Replace(start, "#the-admin-envelope", "#the-envelope", 1)},
			want:   "start.md:10: link reference/messages.md#the-envelope names a heading reference/messages.md does not have",
		},
		{
			name:   "missing heading in the page",
			change: map[string]string{"start.md": strings.Replace(start, "#start-here", "#begin", 1)},
			want:   "start.md:10: link #begin names a heading this page does not have",
		},
		{
			name:   "missing image",
			change: map[string]string{"start.md": strings.Replace(start, "assets/demo.gif", "assets/demo.png", 1)},
			want:   "start.md:8: link assets/demo.png names assets/demo.png, which docs.yml assets does not list",
		},
		{
			name: "listed asset no page uses",
			change: map[string]string{
				"docs.yml":          strings.Replace(docs, "  - assets/demo.gif\n", "  - assets/demo.gif\n  - assets/unused.png\n", 1),
				"assets/unused.png": "png",
			},
			want: "docs.yml: asset assets/unused.png is listed, but no page links to it and no product field names it",
		},
		{
			name:   "listed asset that does not exist",
			change: map[string]string{"reference/definitions/messages.go": ""},
			want:   "docs.yml: asset reference/definitions/messages.go does not exist in docs/user",
		},
		{
			name:   "file not listed",
			change: map[string]string{"assets/extra.png": "png"},
			want:   "assets/extra.png: not listed in docs.yml assets",
		},
		{
			name:   "product field not listed",
			change: map[string]string{"docs.yml": strings.Replace(docs, "logo: assets/logo.svg", "logo: assets/logo-dark.svg", 1)},
			want:   "docs.yml: products.gelato.logo names assets/logo-dark.svg, which assets does not list",
		},
		{
			name:   "link to a design document",
			change: map[string]string{"start.md": start + "\nSee [the term](../terms/mirror.yml).\n"},
			want:   "start.md:17: link ../terms/mirror.yml points into docs/, outside docs/user: design documents are not published",
		},
		{
			name:   "link outside the docs",
			change: map[string]string{"start.md": start + "\nSee [the code](../../pkg/messages/messages.go).\n"},
			want:   "link ../../pkg/messages/messages.go points outside docs/user",
		},
		{
			name:   "GitHub link to a design document",
			change: map[string]string{"start.md": start + "\nSee <a href=\"https://github.com/wyrd-company/gelato/blob/main/docs/terms/mirror.yml\">the term</a>.\n"},
			want:   "points into the design documents",
		},
		{
			name:   "page missing from nav",
			change: map[string]string{"docs.yml": strings.Replace(docs, "pages: [messages]", "pages: [start]", 1)},
			want:   "reference/messages.md: products.gelato.nav does not list the page messages",
		},
		{
			name:   "page twice in nav",
			change: map[string]string{"docs.yml": strings.Replace(docs, "pages: [messages]", "pages: [messages, start]", 1)},
			want:   "start.md: products.gelato.nav lists the page start 2 times",
		},
		{
			name:   "nav entry that is not a page",
			change: map[string]string{"docs.yml": strings.Replace(docs, "pages: [messages]", "pages: [messages, ghost]", 1)},
			want:   "docs.yml: products.gelato.nav lists ghost in References / References, which is not a page of the product",
		},
		{
			name:   "page of an unknown product",
			change: map[string]string{"start.md": strings.Replace(start, "product: gelato", "product: sorbet", 1)},
			want:   `start.md: front matter names product "sorbet", which docs.yml does not have`,
		},
		{
			name:   "closing fence after other text, block runs to the end",
			change: map[string]string{"start.md": start + fences(strayCloseAtEnd)},
			want:   "start.md:19: a code block's closing fence follows other text on the line, so the block does not close",
		},
		{
			name:   "closing fence after other text, block swallows the next",
			change: map[string]string{"start.md": start + fences(strayCloseBeforeBlock)},
			want:   "start.md:18: a code block's closing fence follows other text on the line, so the block does not close",
		},
		{
			name:   "page without front matter",
			change: map[string]string{"start.md": "# Start\n"},
			want:   "start.md: no front matter",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems, _, err := check(writeFixture(t, tt.change))
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range problems {
				if strings.Contains(p, tt.want) {
					return
				}
			}
			t.Errorf("no problem contains %q; got:\n%s", tt.want, strings.Join(problems, "\n"))
		})
	}
}

// fences turns BT3 into three backticks and BT4 into four, so that the
// fixtures can sit in raw strings.
func fences(s string) string {
	return strings.NewReplacer("BT4", "````", "BT3", "```").Replace(s)
}

// strayCloseAtEnd is the mirror guide's fault: the closing fence shares the
// command's line, so the block runs to the end of the page.
const strayCloseAtEnd = `
BT3bash
  --flag \
  --env X=1 BT3

## Later
`

// strayCloseBeforeBlock has the same fault before another block, whose
// closing fence then closes the first one.
const strayCloseBeforeBlock = `
BT3bash
  --env X=1 BT3

Then run:

BT3bash
echo next
BT3
`

// validBackticks holds uses of three backticks that render correctly: a
// code span, a shell block that prints backticks, and fenced blocks inside
// a blockquote and list items.
const validBackticks = `
Write BT4 BT3 BT4 to show a fence.

BT3bash
printf '%s\n' 'BT3'
echo BT3
BT3

> BT3bash
> echo quoted
> BT3

- An item:

  BT3bash
  echo listed
  BT3

- BT3text
  in the marker's line
  BT3
`

func TestCheckAcceptsValidBackticks(t *testing.T) {
	problems, _, err := check(writeFixture(t, map[string]string{"start.md": fixture["start.md"] + fences(validBackticks)}))
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Fatalf("problems in valid Markdown:\n%s", strings.Join(problems, "\n"))
	}
}

func TestSlugify(t *testing.T) {
	for heading, want := range map[string]string{
		"repo create":              "repo-create",
		"Admin envelope":           "admin-envelope",
		"repo.branch":              "repobranch",
		"How it works: the basics": "how-it-works-the-basics",
		"Café au lait":             "café-au-lait",
		"lfs.max_object_bytes":     "lfsmax_object_bytes",
	} {
		if got := slugify(heading); got != want {
			t.Errorf("slugify(%q) = %q, want %q", heading, got, want)
		}
	}
}

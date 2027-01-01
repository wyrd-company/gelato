package common

import (
	"runtime/debug"
	"strings"
	"testing"

	"github.com/alecthomas/chroma/v3/lexers"
	"github.com/charmbracelet/x/ansi"
)

func TestFileLanguagesResolveInGlamour(t *testing.T) {
	// Check the linked module paths before the name lookup. A major upgrade
	// can rewrite the test's imports while Glamour keeps using the old module.
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("test binary has no Go module build information")
	}
	const chromaModule = "github.com/alecthomas/chroma"
	var chromaPaths []string
	for _, dep := range info.Deps {
		if dep.Path == chromaModule || strings.HasPrefix(dep.Path, chromaModule+"/") {
			chromaPaths = append(chromaPaths, dep.Path)
		}
	}
	if len(chromaPaths) != 1 {
		t.Fatalf("file detection and Glamour must link one Chroma module path, found %v", chromaPaths)
	}

	for _, language := range fileLexers.Names(false) {
		if lexers.Get(language) == nil {
			t.Errorf("the shared Chroma registry cannot resolve detected language %q", language)
		}
	}
}

func TestFormatHighlightKeepsFileSyntaxColors(t *testing.T) {
	cases := []struct {
		filename string
		content  string
		language string
	}{
		{
			filename: ".gitconfig",
			content:  "[user]\n\tname = Example\n\temail = a@example.com\n[core]\n\tautocrlf = false\n",
			language: "Git Config",
		},
		{
			filename: "views/example.blade.php",
			content:  "<?php echo $x; ?>\n@if($user)\n  <p>{{ $user->name }}</p>\n@endif\n",
			language: "Blade",
		},
	}
	for _, tc := range cases {
		t.Run(tc.filename, func(t *testing.T) {
			if got := FileLanguage(tc.filename, tc.content); got != tc.language {
				t.Errorf("detected %q, want %q", got, tc.language)
			}
			highlighted, err := FormatHighlight(tc.filename, tc.content)
			if err != nil {
				t.Fatal(err)
			}
			fallback, err := FormatHighlight("file.gelato-unknown-extension", tc.content)
			if err != nil {
				t.Fatal(err)
			}
			if ansi.Strip(highlighted) != ansi.Strip(fallback) {
				t.Error("syntax highlighting changed the rendered file text")
			}
			if highlighted == fallback {
				t.Error("file rendered with fallback colors")
			}
		})
	}
}

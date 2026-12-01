package common

import (
	"testing"

	renderLexers "github.com/alecthomas/chroma/v2/lexers"
	"github.com/charmbracelet/x/ansi"
)

func TestFileLanguagesResolveInGlamour(t *testing.T) {
	// Use the renderer's registry even if file detection moves to a new major.
	for _, language := range fileLexers.Names(false) {
		if renderLexers.Get(language) == nil {
			t.Errorf("Glamour's Chroma v2 registry cannot resolve detected language %q", language)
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
			language: "INI",
		},
		{
			filename: "views/example.blade.php",
			content:  "<?php echo $x; ?>\n@if($user)\n  <p>{{ $user->name }}</p>\n@endif\n",
			language: "PHP",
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

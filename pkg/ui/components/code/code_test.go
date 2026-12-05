package code_test

import (
	"context"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/wyrd-company/gelato/pkg/ui/common"
	"github.com/wyrd-company/gelato/pkg/ui/components/code"
)

func TestMarkdownRelativeLinkPaths(t *testing.T) {
	markdown := "[Guide](docs/start.md) and [Parent](../README.md)"
	view := code.New(common.NewCommon(context.Background(), 90, 10), markdown, ".md")
	view.UseGlamour = true
	if cmd := view.Init(); cmd != nil {
		t.Fatalf("render Markdown: %v", cmd())
	}

	rendered := view.View()
	for _, path := range []string{"docs/start.md", "../README.md"} {
		if !strings.Contains(rendered, ";"+path+"\a") {
			t.Errorf("missing terminal hyperlink target %q in %q", path, rendered)
		}
	}
	if got, want := strings.TrimSpace(ansi.Strip(rendered)), "Guide docs/start.md and Parent ../README.md"; got != want {
		t.Errorf("rendered Markdown = %q, want %q", got, want)
	}
}

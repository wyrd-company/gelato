package ssh

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/ui/common"
	"github.com/wyrd-company/gelato/pkg/ui/components/tabs"
	"github.com/wyrd-company/gelato/pkg/ui/pages/repo"
	gossh "golang.org/x/crypto/ssh"
)

// The contents of the test repository, each shown by one tab: the README by
// the Readme tab, the file list by the Files tab, and the commit by the
// Commits tab.
const (
	readmeMarker = "readme-marker"
	filesMarker  = "files-marker.txt"
	commitMarker = "commit-marker"
)

// addContent commits a README and a second file to the bare repository at
// dir, on the branch its HEAD names, by writing the Git objects and the
// branch directly, so that no hook runs.
func addContent(t *testing.T, dir string) {
	t.Helper()
	write := func(typ string, content []byte) []byte {
		data := append([]byte(fmt.Sprintf("%s %d\x00", typ, len(content))), content...)
		sum := sha1.Sum(data) //nolint:gosec // Git object IDs are SHA-1.
		var buf bytes.Buffer
		zw := zlib.NewWriter(&buf)
		if _, err := zw.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		id := hex.EncodeToString(sum[:])
		p := filepath.Join(dir, "objects", id[:2], id[2:])
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, buf.Bytes(), 0o444); err != nil {
			t.Fatal(err)
		}
		return sum[:]
	}

	var tree []byte
	for _, f := range []struct{ name, content string }{
		{"README.md", "# " + readmeMarker + "\n"},
		{filesMarker, "files\n"},
	} {
		tree = append(tree, []byte("100644 "+f.name+"\x00")...)
		tree = append(tree, write("blob", []byte(f.content))...)
	}
	treeID := hex.EncodeToString(write("tree", tree))
	when := fmt.Sprintf("%d +0000", time.Now().Unix())
	commit := fmt.Sprintf("tree %s\nauthor test <test@example.com> %s\ncommitter test <test@example.com> %s\n\n%s\n",
		treeID, when, when, commitMarker)
	commitID := hex.EncodeToString(write("commit", []byte(commit)))

	head, err := os.ReadFile(filepath.Join(dir, "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	branch := strings.TrimSpace(strings.TrimPrefix(string(head), "ref:"))
	p := filepath.Join(dir, filepath.FromSlash(branch))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(commitID+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// render returns the text the UI shows, without styling.
func render(ui *UI) string {
	return ansi.Strip(ui.View().Content)
}

// pump delivers the messages cmd gives to ui, and those of the commands ui
// returns, until there are none. Spinner ticks are dropped.
func pump(ui *UI, cmd tea.Cmd) {
	for range 20 {
		var cmds []tea.Cmd
		for _, msg := range runCmd(cmd) {
			if _, tick := msg.(spinner.TickMsg); tick || msg == nil {
				continue
			}
			_, c := ui.Update(msg)
			cmds = append(cmds, c)
		}
		if len(cmds) == 0 {
			return
		}
		cmd = tea.Batch(cmds...)
	}
}

// clickTab returns a left click on the tab named name, as the UI last
// showed it.
func clickTab(t *testing.T, ui *UI, name string) tea.MouseClickMsg {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		ui.View()
		if z := ui.common.Zone.Get(name); !z.IsZero() {
			return tea.MouseClickMsg{X: z.StartX, Y: z.StartY, Button: tea.MouseLeft}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the tab %s is not shown", name)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A tab of an open repository is shown only once the check that the caller
// can still read the repository passes, however the tab is chosen: with the
// keyboard, with the mouse, or by the repository view itself. While the
// check runs, neither the new tab nor the old one is shown; when it fails,
// the new tab is never shown and the answer is the one for a repository that
// does not exist.
func TestUITabWaitsForTheReadCheck(t *testing.T) {
	for _, choose := range []struct {
		name string
		// tab chooses the tab with the index and name given, and returns
		// the command to run for the check.
		tab func(t *testing.T, ui *UI, index int, name string) tea.Cmd
	}{
		{"keyboard", func(_ *testing.T, ui *UI, _ int, _ string) tea.Cmd {
			_, cmd := ui.Update(tea.KeyPressMsg{Code: tea.KeyTab})
			return cmd
		}},
		{"mouse", func(t *testing.T, ui *UI, _ int, name string) tea.Cmd {
			_, cmd := ui.Update(clickTab(t, ui, name))
			return cmd
		}},
		{"repository view", func(_ *testing.T, ui *UI, index int, _ string) tea.Cmd {
			_, cmd := ui.Update(tabs.SelectTabMsg(index))
			return cmd
		}},
		{"switch to a tab by its name", func(_ *testing.T, ui *UI, _ int, name string) tea.Cmd {
			var pane common.TabComponent = repo.NewFiles(ui.common)
			if name == "Commits" {
				pane = repo.NewLog(ui.common)
			}
			_, cmd := ui.Update(repo.SwitchTabMsg(pane))
			// The repository view asks for the tab by its index.
			var next []tea.Cmd
			for _, msg := range runCmd(cmd) {
				if _, ok := msg.(tabs.SelectTabMsg); ok {
					_, c := ui.Update(msg)
					next = append(next, c)
				}
			}
			return tea.Batch(next...)
		}},
	} {
		t.Run(choose.name, func(t *testing.T) {
			u := newUITest(t)
			addContent(t, filepath.Join(u.cfg.DataPath, "repos", "secret.git"))
			ui := u.newUI(u.sessionCtx(t, func(pk gossh.PublicKey) proto.User {
				user, err := u.be.CreateUser(u.ctx, "reader", proto.UserOptions{PublicKeys: []gossh.PublicKey{pk}})
				if err != nil {
					t.Fatal(err)
				}
				if err := u.be.AddCollaborator(u.ownerCtx, "secret", "reader", access.ReadOnlyAccess); err != nil {
					t.Fatal(err)
				}
				return user
			}))

			msg := ui.setRepoCmd("secret")()
			if _, ok := msg.(repo.RepoMsg); !ok {
				t.Fatalf("open secret: got %T %v", msg, msg)
			}
			pump(ui, func() tea.Msg { return msg })
			if view := render(ui); !strings.Contains(view, readmeMarker) {
				t.Fatalf("the Readme tab is not shown:\n%s", view)
			}

			// With access, the Files tab is shown once its check passes.
			cmd := choose.tab(t, ui, 1, "Files")
			view := render(ui)
			if !strings.Contains(view, "loading") || strings.Contains(view, filesMarker) || strings.Contains(view, readmeMarker) {
				t.Errorf("while the check runs, the UI shows:\n%s\nwant it loading, with neither tab", view)
			}
			pump(ui, cmd)
			if view := render(ui); !strings.Contains(view, filesMarker) || strings.Contains(view, "loading") {
				t.Fatalf("after the check passed, the UI shows:\n%s\nwant the Files tab", view)
			}

			// Without access, the Commits tab is never shown.
			if err := u.be.RemoveCollaborator(u.ownerCtx, "secret", "reader"); err != nil {
				t.Fatal(err)
			}
			cmd = choose.tab(t, ui, 2, "Commits")
			view = render(ui)
			if !strings.Contains(view, "loading") || strings.Contains(view, commitMarker) || strings.Contains(view, filesMarker) {
				t.Errorf("while the check runs, the UI shows:\n%s\nwant it loading, with neither tab", view)
			}
			pump(ui, cmd)
			view = render(ui)
			if !strings.Contains(view, common.ErrMissingRepo.Error()) || strings.Contains(view, commitMarker) {
				t.Errorf("after the check failed, the UI shows:\n%s\nwant the missing repository answer", view)
			}
			if ui.activePage != selectionPage {
				t.Errorf("active page = %d, want the list", ui.activePage)
			}
		})
	}
}

// openForReader opens the UI of a session signed in as a read-only
// collaborator on secret, with content in secret and open, and opens secret.
func openForReader(t *testing.T) (*uiTest, *UI) {
	t.Helper()
	u := newUITest(t)
	for _, name := range []string{"secret", "open"} {
		addContent(t, filepath.Join(u.cfg.DataPath, "repos", name+".git"))
		if err := u.be.SetDescription(u.ownerCtx, name, "the "+name+" repository"); err != nil {
			t.Fatal(err)
		}
	}
	ui := u.newUI(u.sessionCtx(t, func(pk gossh.PublicKey) proto.User {
		user, err := u.be.CreateUser(u.ctx, "reader", proto.UserOptions{PublicKeys: []gossh.PublicKey{pk}})
		if err != nil {
			t.Fatal(err)
		}
		if err := u.be.AddCollaborator(u.ownerCtx, "secret", "reader", access.ReadOnlyAccess); err != nil {
			t.Fatal(err)
		}
		return user
	}))
	pump(ui, ui.setRepoCmd("secret"))
	if view := render(ui); !strings.Contains(view, readmeMarker) || !strings.Contains(view, "the secret repository") {
		t.Fatalf("secret is not shown:\n%s", view)
	}
	return u, ui
}

// Keyboard navigation moves from the tab waiting for its check: two Tab
// presses before either check finishes choose the tab after the next one,
// which is shown once its own check passes.
func TestUITabKeysMoveFromTheTabWaitingForItsCheck(t *testing.T) {
	_, ui := openForReader(t)

	_, first := ui.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	_, second := ui.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if view := render(ui); !strings.Contains(view, "loading") || strings.Contains(view, filesMarker) || strings.Contains(view, commitMarker) {
		t.Errorf("while the checks run, the UI shows:\n%s\nwant it loading, with no tab", view)
	}
	pump(ui, tea.Batch(first, second))
	if view := render(ui); !strings.Contains(view, commitMarker) || strings.Contains(view, "loading") {
		t.Errorf("after both checks, the UI shows:\n%s\nwant the Commits tab", view)
	}

	// Shift+Tab moves back from the tab waiting for its check in the same
	// way.
	_, first = ui.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	_, second = ui.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	pump(ui, tea.Batch(first, second))
	if view := render(ui); !strings.Contains(view, readmeMarker) {
		t.Errorf("after two Shift+Tab presses, the UI shows:\n%s\nwant the Readme tab", view)
	}
}

// A tab's check applies only to the repository view it was made for: when
// it finishes after another repository was opened, it neither interrupts
// that repository with its failure nor changes its tab. A check that
// finishes before is answered as it arrives: a failure is shown at once, and
// nothing the UI does after for that check interrupts a repository opened
// in the meantime.
func TestUITabCheckForAnEarlierRepositoryIsIgnored(t *testing.T) {
	for _, tt := range []struct {
		name string
		// revoke, when set, removes the caller's access to secret, so
		// that the earlier check fails.
		revoke bool
		// arrived, when set, delivers the check's result before open is
		// opened, and runs the commands the UI returns for it after.
		arrived bool
	}{
		{"failing check", true, false},
		{"passing check", false, false},
		{"failing check acted on after open is opened", true, true},
		{"passing check acted on after open is opened", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u, ui := openForReader(t)

			_, earlier := ui.Update(tabs.SelectTabMsg(2))
			if tt.revoke {
				if err := u.be.RemoveCollaborator(u.ownerCtx, "secret", "reader"); err != nil {
					t.Fatal(err)
				}
			}
			late := runCmd(earlier)
			var cmds []tea.Cmd
			deliver := func() {
				for _, msg := range late {
					_, cmd := ui.Update(msg)
					cmds = append(cmds, cmd)
				}
			}
			if tt.arrived {
				deliver()
				if view := render(ui); tt.revoke && !strings.Contains(view, common.ErrMissingRepo.Error()) {
					t.Errorf("after the check failed, the UI shows:\n%s\nwant the missing repository answer", view)
				}
			}

			// The caller goes back to the list and opens open.
			ui.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			pump(ui, ui.setRepoCmd("open"))
			if view := render(ui); ui.activePage != repoPage || !strings.Contains(view, "the open repository") || !strings.Contains(view, readmeMarker) {
				t.Fatalf("open is not shown:\n%s", view)
			}

			if !tt.arrived {
				deliver()
			}
			pump(ui, tea.Batch(cmds...))
			view := render(ui)
			if ui.error != nil || ui.activePage != repoPage {
				t.Errorf("the earlier check interrupted open: error %v, page %d", ui.error, ui.activePage)
			}
			if !strings.Contains(view, "the open repository") || !strings.Contains(view, readmeMarker) || strings.Contains(view, commitMarker) {
				t.Errorf("after the earlier check finished, the UI shows:\n%s\nwant open's Readme tab", view)
			}
		})
	}
}

// Choosing again the tab that waits for its check keeps it chosen: two clicks
// on a tab before its check finishes show that tab once the check passes,
// whichever check result arrives first.
func TestUITabChosenAgainStaysChosen(t *testing.T) {
	for _, order := range []string{"second result first", "first result first"} {
		t.Run(order, func(t *testing.T) {
			_, ui := openForReader(t)
			click := clickTab(t, ui, "Files")
			_, first := ui.Update(click)
			_, second := ui.Update(click)
			if view := render(ui); !strings.Contains(view, "loading") || strings.Contains(view, filesMarker) {
				t.Errorf("while the check runs, the UI shows:\n%s\nwant it loading", view)
			}
			if order == "second result first" {
				pump(ui, second)
				pump(ui, first)
			} else {
				pump(ui, first)
				pump(ui, second)
			}
			if view := render(ui); !strings.Contains(view, filesMarker) || strings.Contains(view, "loading") {
				t.Errorf("after the checks, the UI shows:\n%s\nwant the Files tab", view)
			}
		})
	}
}

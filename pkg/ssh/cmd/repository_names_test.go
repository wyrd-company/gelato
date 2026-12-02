package cmd

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/proto"
)

// nameCallers may create repositories: an account signed in with a plain
// key and a certificate identity with a global write grant.
func nameCallers() []struct {
	name  string
	setup func(*testing.T, *collabHarness) context.Context
} {
	return []struct {
		name  string
		setup func(*testing.T, *collabHarness) context.Context
	}{
		{"account", func(t *testing.T, h *collabHarness) context.Context { return h.userCtx(t, "caller", false) }},
		{"certificate", certificateCaller("access-level:read-write")},
	}
}

// treeOf returns the paths of everything inside dir, relative to it.
func treeOf(t *testing.T, dir string) string {
	t.Helper()
	var paths []string
	if err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		paths = append(paths, rel)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(paths, "\n")
}

// Over SSH, creating a repository, renaming one and pushing to a missing one
// refuse a name inside the directory of another repository, here the private
// repository "shared" the caller cannot read, and nothing is stored there.
func TestRepositoryCommandsRefuseNamesInsideAnotherRepository(t *testing.T) {
	for _, caller := range nameCallers() {
		t.Run(caller.name, func(t *testing.T) {
			h := newCollabHarness(t, true)
			ctx, _ := withKey(t, caller.setup(t, h))
			if _, err := runRepo(ctx, "create", "mine"); err != nil {
				t.Fatalf("create mine: %v", err)
			}
			dataPath := config.FromContext(h.ctx).DataPath
			sharedDir := filepath.Join(dataPath, "repos", "shared.git")
			before := treeOf(t, sharedDir)

			for _, name := range []string{"shared.git/refs/heads/x", "shared.git/hooks", "/shared.git/objects/info.git"} {
				for _, args := range [][]string{
					{"create", name},
					{"rename", "mine", name},
				} {
					if _, err := runRepo(ctx, args...); err == nil || err.Error() != "repo path segments before the last cannot end in .git" {
						t.Errorf("repo %s: %v, want the name refused", strings.Join(args, " "), err)
					}
				}
				if _, err := runGitCommand(ctx, GitReceivePackCommand(), name); err == nil {
					t.Errorf("receive-pack %s: succeeded, want the push refused", name)
				}
			}

			if after := treeOf(t, sharedDir); after != before {
				t.Errorf("shared's directory changed:\n%s\nwant:\n%s", after, before)
			}
			var names []string
			if err := db.FromContext(h.ctx).SelectContext(h.ctx, &names, "SELECT name FROM repos ORDER BY name;"); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(names, " "); got != "mine shared" {
				t.Errorf("stored repositories = %q, want %q", got, "mine shared")
			}
			if _, err := os.Stat(filepath.Join(dataPath, "repos", "mine.git", "HEAD")); err != nil {
				t.Errorf("mine after the refused renames: %v", err)
			}
		})
	}
}

// A request for a name that cleans up to another name, which a further
// cleanup would change again, never creates a repository: not under the
// name it cleans up to, nor under the one after.
func TestRepositoryCommandsRefuseNamesThatDoNotSettle(t *testing.T) {
	for _, caller := range nameCallers() {
		t.Run(caller.name, func(t *testing.T) {
			h := newCollabHarness(t, true)
			ctx, _ := withKey(t, caller.setup(t, h))
			if _, err := runRepo(ctx, "create", "mine"); err != nil {
				t.Fatalf("create mine: %v", err)
			}
			for _, name := range []string{"new.git.git", "new.git.git.git", "new/.git/.git"} {
				for _, args := range [][]string{
					{"create", name},
					{"rename", "mine", name},
				} {
					if _, err := runRepo(ctx, args...); err == nil {
						t.Errorf("repo %s: succeeded, want the name refused", strings.Join(args, " "))
					}
				}
				if _, err := runGitCommand(ctx, GitReceivePackCommand(), name); err == nil {
					t.Errorf("receive-pack %s: succeeded, want the push refused", name)
				}
			}
			for _, name := range []string{"new", "new.git"} {
				if _, err := h.be.Repository(h.ctx, name); !errors.Is(err, proto.ErrRepoNotFound) {
					t.Errorf("lookup %s: %v, want %v", name, err, proto.ErrRepoNotFound)
				}
			}
		})
	}
}

// A repository directory with no repository row, as a repository being
// imported has, or another repository's on a file system that ignores
// letter case, is not a missing repository: a push or a create for its name
// is refused, for accounts and certificate identities, and leaves it as it
// was.
func TestRepositoryCommandsLeaveATakenDirectory(t *testing.T) {
	for _, caller := range nameCallers() {
		t.Run(caller.name, func(t *testing.T) {
			h := newCollabHarness(t, true)
			ctx, _ := withKey(t, caller.setup(t, h))
			if _, err := runRepo(ctx, "create", "mine"); err != nil {
				t.Fatalf("create mine: %v", err)
			}
			taken := filepath.Join(config.FromContext(h.ctx).DataPath, "repos", "taken.git")
			if err := os.MkdirAll(taken, 0o755); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(taken, "being-cloned")
			if err := os.WriteFile(marker, []byte("kept"), 0o600); err != nil {
				t.Fatal(err)
			}

			if _, err := runGitCommand(ctx, GitReceivePackCommand(), "taken"); err == nil {
				t.Error("receive-pack taken: succeeded, want the push refused")
			}
			for _, args := range [][]string{{"create", "taken"}, {"rename", "mine", "taken"}} {
				if _, err := runRepo(ctx, args...); err == nil {
					t.Errorf("repo %s: succeeded, want it refused", strings.Join(args, " "))
				}
			}

			if got, err := os.ReadFile(marker); err != nil || string(got) != "kept" {
				t.Errorf("taken directory: %q, %v; want it untouched", got, err)
			}
			if _, err := os.Stat(filepath.Join(taken, "HEAD")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("taken directory was made a repository: %v", err)
			}
			if _, err := h.be.Repository(h.ctx, "taken"); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("lookup taken: %v, want %v", err, proto.ErrRepoNotFound)
			}
			if _, err := h.be.Repository(h.ctx, "mine"); err != nil {
				t.Errorf("mine after the refused rename: %v", err)
			}
		})
	}
}

// A push that creates a missing repository and then fails removes the
// repository it created, also when the failure is the session ending, and the
// name can be created again.
func TestFailedPushToCreateRemovesTheRepository(t *testing.T) {
	for _, caller := range nameCallers() {
		t.Run(caller.name, func(t *testing.T) {
			h := newCollabHarness(t, true)
			ctx, _ := withKey(t, caller.setup(t, h))

			// A push the client breaks off with a malformed request.
			command := GitReceivePackCommand()
			command.SilenceUsage, command.SilenceErrors = true, true
			command.SetIn(strings.NewReader("not a pkt-line request"))
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			command.SetArgs([]string{"broken"})
			if err := command.ExecuteContext(ctx); err == nil {
				t.Fatal("receive-pack with a malformed request succeeded")
			}

			// A push whose session ends while git waits for the client.
			sessionCtx, endSession := context.WithCancel(ctx)
			stdin, stdinWriter := io.Pipe()
			defer stdinWriter.Close() //nolint:errcheck
			command = GitReceivePackCommand()
			command.SilenceUsage, command.SilenceErrors = true, true
			command.SetIn(stdin)
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			command.SetArgs([]string{"ended"})
			done := make(chan error, 1)
			go func() { done <- command.ExecuteContext(sessionCtx) }()
			deadline := time.Now().Add(10 * time.Second)
			for {
				if _, err := h.be.Repository(h.ctx, "ended"); err == nil {
					break
				}
				if time.Now().After(deadline) {
					endSession()
					t.Fatal("the push did not create its repository")
				}
				time.Sleep(10 * time.Millisecond)
			}
			endSession()
			if err := <-done; err == nil {
				t.Fatal("receive-pack whose session ended succeeded")
			}

			dataPath := config.FromContext(h.ctx).DataPath
			for _, name := range []string{"broken", "ended"} {
				if _, err := h.be.Repository(h.ctx, name); !errors.Is(err, proto.ErrRepoNotFound) {
					t.Errorf("%s after the failed push: %v, want %v", name, err, proto.ErrRepoNotFound)
				}
				if _, err := os.Stat(filepath.Join(dataPath, "repos", name+".git")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s's directory after the failed push: %v, want none", name, err)
				}
				if _, err := runRepo(ctx, "create", name); err != nil {
					t.Errorf("create %s after the failed push = %v", name, err)
				}
			}
		})
	}
}

// receivePackStarted is a writer that is closed once receive-pack has
// written its first output, the ref advertisement.
type receivePackStarted struct {
	once sync.Once
	done chan struct{}
}

func (w *receivePackStarted) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.done) })
	return len(p), nil
}

// A push that creates its repository holds the name until it is done: a
// rename of the name waits for it, and when the push fails it removes only
// the repository it created, never one that has taken the name since.
func TestFailedPushToCreateRemovesOnlyItsOwnRepository(t *testing.T) {
	for _, caller := range nameCallers() {
		t.Run(caller.name, func(t *testing.T) {
			h := newCollabHarness(t, true)
			ctx, _ := withKey(t, caller.setup(t, h))
			session, endSession := context.WithCancel(ctx)
			defer endSession()
			stdin, stdinWriter := io.Pipe()
			defer stdinWriter.Close() //nolint:errcheck
			started := &receivePackStarted{done: make(chan struct{})}

			command := GitReceivePackCommand()
			command.SilenceUsage, command.SilenceErrors = true, true
			command.SetIn(stdin)
			command.SetOut(started)
			command.SetErr(io.Discard)
			command.SetArgs([]string{"pushed"})
			done := make(chan error, 1)
			go func() { done <- command.ExecuteContext(session) }()
			select {
			case <-started.done:
			case err := <-done:
				t.Fatalf("receive-pack ended before its ref advertisement: %v", err)
			case <-time.After(10 * time.Second):
				t.Fatal("receive-pack did not advertise its refs")
			}
			created, err := h.be.Repository(h.ctx, "pushed")
			if err != nil {
				t.Fatal(err)
			}

			// Meanwhile the name is renamed away and taken by another
			// repository, if anything lets that happen.
			type result struct {
				rename      error
				replacement proto.Repository
				create      error
			}
			replaced := make(chan result, 1)
			go func() {
				var res result
				res.rename = h.be.RenameRepository(h.ctx, "pushed", "moved")
				res.replacement, res.create = h.be.CreateRepository(h.ctx, "pushed", proto.UserFromContext(ctx), proto.RepositoryOptions{})
				replaced <- res
			}()
			var res result
			select {
			case res = <-replaced:
				t.Errorf("rename of the name while the push that created it runs = %v, want it to wait", res.rename)
			case <-time.After(500 * time.Millisecond):
			}

			endSession()
			if err := <-done; err == nil {
				t.Fatal("receive-pack whose session ended succeeded")
			}
			if res.replacement == nil && res.create == nil && res.rename == nil {
				res = <-replaced
			}

			if !errors.Is(res.rename, proto.ErrRepoNotFound) {
				t.Errorf("rename after the failed push = %v, want %v", res.rename, proto.ErrRepoNotFound)
			}
			if res.create != nil {
				t.Fatalf("create of the name after the failed push = %v", res.create)
			}
			got, err := h.be.Repository(h.ctx, "pushed")
			if err != nil || got.ID() != res.replacement.ID() || got.ID() == created.ID() {
				t.Errorf("pushed after the failed push = %v, %v; want the repository created after it (%d), not the push's (%d)", got, err, res.replacement.ID(), created.ID())
			}
			if _, err := h.be.Repository(h.ctx, "moved"); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("moved: %v, want %v", err, proto.ErrRepoNotFound)
			}
		})
	}
}

// A name with no repository whose path something occupies, as an
// unfinished create or import leaves it, can be deleted only by a server
// admin. Anyone else is refused as for a missing repository and the
// directory stays; a server admin's repo delete removes it and frees the
// name.
func TestOnlyAServerAdminDeletesANameWithNoRepository(t *testing.T) {
	callers := nameCallers()
	admins := []struct {
		name  string
		setup func(*testing.T, *collabHarness) context.Context
	}{
		{"server admin account", func(t *testing.T, h *collabHarness) context.Context { return h.userCtx(t, "root", true) }},
		{"server admin certificate", certificateCaller("role:admin")},
	}
	for _, admin := range admins {
		t.Run(admin.name, func(t *testing.T) {
			h := newCollabHarness(t, true)
			left := filepath.Join(config.FromContext(h.ctx).DataPath, "repos", "left.git")
			if err := os.MkdirAll(left, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(left, "photo.jpg"), []byte("photo"), 0o600); err != nil {
				t.Fatal(err)
			}

			for _, caller := range callers {
				ctx, _ := withKey(t, caller.setup(t, h))
				if _, err := runRepo(ctx, "delete", "left"); err == nil {
					t.Errorf("%s: repo delete left succeeded, want it refused", caller.name)
				}
				if _, err := os.Stat(filepath.Join(left, "photo.jpg")); err != nil {
					t.Fatalf("%s: the directory after a refused delete: %v", caller.name, err)
				}
			}

			ctx, _ := withKey(t, admin.setup(t, h))
			if _, err := runRepo(ctx, "delete", "left"); err != nil {
				t.Fatalf("repo delete left as a server admin = %v", err)
			}
			if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the directory after the delete: %v, want it gone", err)
			}
			if _, err := runRepo(ctx, "create", "left"); err != nil {
				t.Errorf("repo create left after the delete = %v", err)
			}
		})
	}
}

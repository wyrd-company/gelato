package backend

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/events"
	"github.com/wyrd-company/gelato/pkg/messages"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/test"
)

// TestImportHoldsItsNameUntilItEnds checks that while an import runs, from
// its clone to the end of its LFS fetch, the repository it creates cannot be
// deleted, renamed or replaced, and no other repository can take its name;
// and that when the import stops at the time limit, it removes only what it
// created and the name is free again. Database and certificate admins are
// checked.
func TestImportHoldsItsNameUntilItEnds(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	t.Setenv("GELATO_REMOTE_FETCH_TIMEOUT", "4s")
	be, cfg := newImportBackend(t)
	build, lfsRequests := stallLFS(t)
	withLFSClients(t, build)

	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), lfsPointerFiles(lfsObjects("held", 1)))
	healthy := test.ServeGitOverSSH(t, root, clientKey)
	stalled := test.ServeStallingGitOverSSH(t, clientKey)

	stages := []struct {
		name   string
		remote string
		opts   proto.RepositoryOptions
		// reached counts what the import has asked of the remote.
		reached func() int
	}{
		{"while cloning", "ssh://git@" + stalled.Addr + "/x.git", proto.RepositoryOptions{}, stalled.Connections},
		{"while fetching LFS objects", "ssh://git@" + healthy.Addr + "/source.git", proto.RepositoryOptions{LFSEndpoint: "https://1.1.1.1/source.git"}, lfsRequests},
	}

	for kind, user := range importers(t, be, true) {
		// Renaming sends a webhook event, which needs the server context and
		// names the user.
		ctx := proto.WithUserContext(be.ctx, user)
		for _, stage := range stages {
			t.Run(kind+" "+stage.name, func(t *testing.T) {
				slug := strings.NewReplacer(" ", "-").Replace(kind + "-" + stage.name)
				name := "held-" + slug
				other := "other-" + slug
				if _, err := be.CreateRepository(ctx, other, user, proto.RepositoryOptions{}); err != nil {
					t.Fatal(err)
				}
				otherHead := test.CommitToBareRepository(t, be.repoPath(other), "README.md", "# other\n")

				before := stage.reached()
				done := make(chan error, 1)
				go func() {
					_, err := be.ImportRepository(ctx, name, user, stage.remote, stage.opts)
					done <- err
				}()
				deadline := time.Now().Add(10 * time.Second)
				for stage.reached() == before {
					if time.Now().After(deadline) {
						t.Fatal("the import did not reach the remote, so the test proves nothing")
					}
					time.Sleep(10 * time.Millisecond)
				}

				// The name is reserved while the import clones, and
				// nobody, a server admin included, can read a repository
				// there yet; the clone is readable once it is recorded,
				// also while its LFS objects are fetched.
				if repo, _ := be.Readable(ctx, name, user); (repo != nil) != (stage.name == "while fetching LFS objects") {
					t.Errorf("Readable %s = %v", stage.name, repo)
				}

				if err := be.DeleteRepository(ctx, name); !errors.Is(err, proto.ErrRepoImporting) {
					t.Errorf("delete during the import: %v, want %v", err, proto.ErrRepoImporting)
				}
				if err := be.RenameRepository(ctx, name, name+"-renamed"); !errors.Is(err, proto.ErrRepoImporting) {
					t.Errorf("rename of the import during it: %v, want %v", err, proto.ErrRepoImporting)
				}
				if err := be.RenameRepository(ctx, other, name); !errors.Is(err, proto.ErrRepoImporting) {
					t.Errorf("rename onto the import's name during it: %v, want %v", err, proto.ErrRepoImporting)
				}
				if _, err := be.CreateRepository(ctx, name, user, proto.RepositoryOptions{}); !errors.Is(err, proto.ErrRepoExist) {
					t.Errorf("create of the import's name during it: %v, want %v", err, proto.ErrRepoExist)
				}
				if _, err := be.ImportRepository(ctx, name, user, stage.remote, stage.opts); !errors.Is(err, proto.ErrRepoExist) {
					t.Errorf("second import of the name during the first: %v, want %v", err, proto.ErrRepoExist)
				}

				select {
				case err := <-done:
					if !errors.Is(err, proto.ErrImportTimedOut) {
						t.Fatalf("import error = %v, want %v", err, proto.ErrImportTimedOut)
					}
				case <-time.After(30 * time.Second):
					t.Fatal("the import did not return within 30s")
				}

				if _, err := be.Repository(ctx, name); !errors.Is(err, proto.ErrRepoNotFound) {
					t.Errorf("repository after the stopped import: %v, want %v", err, proto.ErrRepoNotFound)
				}
				if _, err := os.Stat(be.repoPath(name)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("repository directory after the stopped import: %v, want it absent", err)
				}
				if got := strings.TrimSpace(test.RunGit(t, be.repoPath(other), "rev-parse", "refs/heads/main")); got != otherHead {
					t.Errorf("other repository's main = %q, want %s", got, otherHead)
				}

				// The name is free again.
				if _, err := be.CreateRepository(ctx, name, user, proto.RepositoryOptions{}); err != nil {
					t.Errorf("create after the import ended: %v", err)
				}
				if err := be.RenameRepository(ctx, name, name+"-renamed"); err != nil {
					t.Errorf("rename after the import ended: %v", err)
				}
			})
		}
	}
}

// TestImportRefusesNamesThatCleanToNothing checks that an import checks the
// name it will store, not a half-cleaned one: a name that cleaning reduces
// to nothing, such as ".git.git", is refused before anything is claimed or
// created, and so is a name that one cleanup does not settle, such as
// "twice.git.git", which would otherwise be a second name for "twice".
// Database and certificate admins are checked.
func TestImportRefusesNamesThatCleanToNothing(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	be, cfg := newImportBackend(t)
	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)
	remote := "ssh://git@" + srv.Addr + "/source.git"

	for kind, user := range importers(t, be, true) {
		t.Run(kind, func(t *testing.T) {
			ctx := proto.WithUserContext(be.ctx, user)
			for _, name := range []string{".git.git", ".git/.git", "/.git.git/"} {
				if repo, err := be.ImportRepository(ctx, name, user, remote, proto.RepositoryOptions{}); err == nil {
					t.Errorf("import as %q succeeded as %q, want it refused", name, repo.Name())
				}
			}
			repos, err := be.Repositories(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range repos {
				if r.Name() == "" {
					t.Errorf("a repository with an empty name was stored (ID %d)", r.ID())
				}
			}

			cleaned := "twice-" + strings.ReplaceAll(kind, " ", "-")
			if repo, err := be.ImportRepository(ctx, cleaned+".git.git", user, remote, proto.RepositoryOptions{}); err == nil {
				t.Errorf("import as %q succeeded as %q, want it refused", cleaned+".git.git", repo.Name())
			}
			for _, name := range []string{cleaned, cleaned + ".git"} {
				if _, err := be.Repository(ctx, name); !errors.Is(err, proto.ErrRepoNotFound) {
					t.Errorf("repository %q after the refused import: %v, want %v", name, err, proto.ErrRepoNotFound)
				}
			}
			for _, dir := range []string{cleaned + ".git", cleaned + ".git.git"} {
				if _, err := os.Stat(filepath.Join(cfg.DataPath, "repos", dir)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("directory %q after the refused import: %v, want none", dir, err)
				}
			}
		})
	}
	if entries, err := os.ReadDir(filepath.Join(cfg.DataPath, "repos")); err == nil {
		for _, e := range entries {
			if name := e.Name(); name == ".git" || name == ".git.git" || name == "" {
				t.Errorf("directory %q left in repos", name)
			}
		}
	}
}

// renameHolder publishes repository events, and holds a rename's event until
// resume is closed, so a rename is still running, holding its names, while a
// test acts.
type renameHolder struct {
	entered, resume chan struct{}
}

func (p *renameHolder) Close() error { return nil }

func (p *renameHolder) PublishRepositoryEvent(_ context.Context, event messages.RepositoryEvent) error {
	if event.Type == messages.EventRepositoryRenamed {
		close(p.entered)
		<-p.resume
	}
	return nil
}

// TestImportTimeLimitCoversWaitingForItsName checks that an import waiting
// for a rename of its name to finish stops at remote_fetch.timeout, with the
// timeout error, while the rename is still running; and leaves the rename's
// result alone. Database and certificate admins are checked.
func TestImportTimeLimitCoversWaitingForItsName(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	t.Setenv("GELATO_REMOTE_FETCH_TIMEOUT", "1s")
	be, cfg := newImportBackend(t)
	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)
	remote := "ssh://git@" + srv.Addr + "/source.git"

	for kind, user := range importers(t, be, true) {
		t.Run(kind, func(t *testing.T) {
			name := "waiting-" + strings.ReplaceAll(kind, " ", "-")
			if _, err := be.CreateRepository(proto.WithUserContext(be.ctx, user), name, user, proto.RepositoryOptions{}); err != nil {
				t.Fatal(err)
			}

			holder := &renameHolder{entered: make(chan struct{}), resume: make(chan struct{})}
			resumed := false
			resume := func() {
				if !resumed {
					resumed = true
					close(holder.resume)
				}
			}
			defer resume()
			renamed := make(chan error, 1)
			go func() {
				renamed <- be.RenameRepository(proto.WithUserContext(events.WithPublisher(be.ctx, holder), user), name, name+"-renamed")
			}()
			select {
			case <-holder.entered:
			case <-time.After(10 * time.Second):
				t.Fatal("the rename did not reach its event")
			}

			imported := make(chan error, 1)
			start := time.Now()
			go func() {
				_, err := be.ImportRepository(be.ctx, name, user, remote, proto.RepositoryOptions{})
				imported <- err
			}()
			select {
			case err := <-imported:
				if !errors.Is(err, proto.ErrImportTimedOut) {
					t.Errorf("import while the rename runs: %v, want %v", err, proto.ErrImportTimedOut)
				}
				if elapsed := time.Since(start); elapsed < time.Second {
					t.Errorf("import stopped after %s, before the 1s limit", elapsed)
				}
			case <-time.After(10 * time.Second):
				t.Error("the import waited past its 1s limit for the rename")
			}

			resume()
			if err := <-renamed; err != nil {
				t.Errorf("rename: %v", err)
			}
			if _, err := be.Repository(be.ctx, name+"-renamed"); err != nil {
				t.Errorf("renamed repository: %v", err)
			}
			if _, err := os.Stat(be.repoPath(name + "-renamed")); err != nil {
				t.Errorf("renamed repository's directory: %v", err)
			}
		})
	}
}

// TestImportRemovesWhatItCreatedWhenTheServerStops checks that an import
// interrupted by the server's context ending, as at shutdown, during its LFS
// fetch still removes the repository it created: a backend opened again on
// the same data finds neither its record nor its directory.
func TestImportRemovesWhatItCreatedWhenTheServerStops(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	be, cfg := newImportBackend(t)
	user := importers(t, be, true)["database user"]
	build, requests := stallLFS(t)
	withLFSClients(t, build)
	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), lfsPointerFiles(lfsObjects("shutdown", 1)))
	srv := test.ServeGitOverSSH(t, root, clientKey)

	liveCtx := be.ctx
	var cancel context.CancelFunc
	be.ctx, cancel = context.WithCancel(liveCtx)
	defer cancel()

	const name = "interrupted"
	done := make(chan error, 1)
	go func() {
		_, err := be.ImportRepository(context.Background(), name, user, "ssh://git@"+srv.Addr+"/source.git", proto.RepositoryOptions{LFSEndpoint: "https://1.1.1.1/source.git"})
		done <- err
	}()
	deadline := time.Now().Add(10 * time.Second)
	for requests() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the import did not reach the LFS server, so the test proves nothing")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("an import interrupted during its LFS fetch succeeded")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the import did not return within 30s of the server's context ending")
	}

	again := New(liveCtx, cfg, be.db, be.store)
	if _, err := again.Repository(liveCtx, name); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("repository after the interrupted import: %v, want %v", err, proto.ErrRepoNotFound)
	}
	if _, err := os.Stat(again.repoPath(name)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("repository directory after the interrupted import: %v, want it absent", err)
	}
	if entries, err := os.ReadDir(filepath.Join(cfg.DataPath, "lfs")); err == nil && len(entries) != 0 {
		t.Errorf("LFS storage after the interrupted import: %d entries, want none", len(entries))
	}
}

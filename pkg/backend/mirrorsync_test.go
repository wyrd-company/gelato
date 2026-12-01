package backend

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/hooks"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/test"
)

// TestRemotesToPrune checks which remotes a mirror sync fetches with
// --prune, from the repository's git configuration and refs: the
// repository's only remote when its refspec is exactly +refs/*:refs/*, and
// otherwise only a remote with tag pruning off whose fetch destinations all
// lie under refs/remotes/<name>/, where no other remote's destination, as
// git reads it, and no symbolic ref from outside can reach.
func TestRemotesToPrune(t *testing.T) {
	for _, tc := range []struct {
		name    string
		config  [][2]string
		symrefs [][2]string
		want    map[string]bool
	}{
		{"one mirror remote", [][2]string{
			{"remote.origin.fetch", "+refs/*:refs/*"},
		}, nil, map[string]bool{"origin": true}},
		{"one mirror remote with tag pruning", [][2]string{
			{"remote.origin.fetch", "+refs/*:refs/*"},
			{"remote.origin.pruneTags", "true"},
		}, nil, map[string]bool{"origin": true}},
		{"one mirror remote with another refspec", [][2]string{
			{"remote.origin.fetch", "+refs/*:refs/*"},
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
		}, nil, map[string]bool{"origin": false}},
		{"one remote with refs/*:refs/* not forced", [][2]string{
			{"remote.origin.fetch", "refs/*:refs/*"},
		}, nil, map[string]bool{"origin": false}},
		{"one tracking remote", [][2]string{
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
		}, nil, map[string]bool{"origin": true}},
		{"two tracking remotes", [][2]string{
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.backup.fetch", "+refs/heads/*:refs/remotes/backup/*"},
		}, nil, map[string]bool{"origin": true, "backup": true}},
		{"tracking remotes whose names start alike", [][2]string{
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.originx.fetch", "+refs/heads/*:refs/remotes/originx/*"},
		}, nil, map[string]bool{"origin": true, "originx": true}},
		{"mirror remote beside a tracking remote", [][2]string{
			{"remote.origin.fetch", "+refs/*:refs/*"},
			{"remote.backup.fetch", "+refs/heads/*:refs/remotes/backup/*"},
		}, nil, map[string]bool{"origin": false, "backup": false}},
		{"abbreviated destination into another remote's refs", [][2]string{
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.backup.fetch", "+refs/heads/extra:remotes/origin/extra"},
		}, nil, map[string]bool{"origin": false, "backup": false}},
		{"destination through a symbolic ref into another remote's refs", [][2]string{
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.backup.fetch", "+refs/heads/extra:refs/heads/alias"},
		}, [][2]string{{"refs/heads/alias", "refs/remotes/origin/extra"}}, map[string]bool{"origin": false, "backup": false}},
		{"symbolic ref inside the remote's own refs", [][2]string{
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.backup.fetch", "+refs/heads/*:refs/remotes/backup/*"},
		}, [][2]string{{"refs/remotes/origin/HEAD", "refs/remotes/origin/main"}}, map[string]bool{"origin": true, "backup": true}},
		{"tag pruning on the remote", [][2]string{
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.origin.pruneTags", "true"},
		}, nil, map[string]bool{"origin": false}},
		{"tag pruning from fetch.pruneTags", [][2]string{
			{"fetch.pruneTags", "true"},
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
		}, nil, map[string]bool{"origin": false}},
		{"remote setting over fetch.pruneTags", [][2]string{
			{"fetch.pruneTags", "true"},
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.origin.pruneTags", "false"},
		}, nil, map[string]bool{"origin": true}},
		{"no refspec", nil, nil, map[string]bool{"origin": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "repo.git")
			test.RunGit(t, filepath.Dir(repo), "init", "--bare", repo)
			for _, kv := range tc.config {
				test.RunGit(t, repo, "config", "--add", kv[0], kv[1])
			}
			for _, ref := range tc.symrefs {
				test.RunGit(t, repo, "symbolic-ref", ref[0], ref[1])
			}
			var names []string
			for name := range tc.want {
				names = append(names, name)
			}
			got, err := remotesToPrune(context.Background(), repo, names, names)
			if err != nil {
				t.Fatal(err)
			}
			for name, want := range tc.want {
				if got[name] != want {
					t.Errorf("prune %s = %t, want %t", name, got[name], want)
				}
			}
		})
	}
}

// TestRemotesToPruneWithSymlinkRefs checks symbolic refs in the older format,
// a symbolic link in the ref directory: one whose target starts with refs/
// and is a valid ref name is read as a symbolic ref to that ref, as git
// reads it, and keeps a remote whose refs it points into from being pruned;
// one pointing at anything else, a target under refs/ that is not a valid
// ref name included, cannot be read with certainty, so no remote is pruned.
func TestRemotesToPruneWithSymlinkRefs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links")
	}
	for _, tc := range []struct {
		name, link, target string
		want               bool
	}{
		{"link into the remote's refs", "refs/heads/alias", "refs/remotes/origin/main", false},
		{"link elsewhere", "refs/heads/alias", "refs/heads/main", true},
		{"link to something that is not a ref", "refs/heads/odd", "../../objects", false},
		{"link to refs/ alone", "refs/heads/odd", "refs/", false},
		{"link with an empty component", "refs/heads/odd", "refs//x", false},
		{"link with a trailing slash", "refs/heads/odd", "refs/heads/x/", false},
		{"link with ..", "refs/heads/odd", "refs/heads/../x", false},
		{"link with a component starting with a dot", "refs/heads/odd", "refs/heads/.x", false},
		{"link ending in .lock", "refs/heads/odd", "refs/heads/x.lock", false},
		{"link with @{", "refs/heads/odd", "refs/heads/x@{1}", false},
		{"link with a control character", "refs/heads/odd", "refs/heads/a\x01b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "repo.git")
			test.RunGit(t, filepath.Dir(repo), "init", "--bare", repo)
			test.RunGit(t, repo, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
			test.RunGit(t, repo, "config", "remote.backup.fetch", "+refs/heads/*:refs/remotes/backup/*")
			if err := os.Symlink(tc.target, filepath.Join(repo, filepath.FromSlash(tc.link))); err != nil {
				t.Fatal(err)
			}
			got, err := remotesToPrune(context.Background(), repo, []string{"origin", "backup"}, []string{"origin"})
			if err != nil {
				t.Fatalf("remotesToPrune() = %v, want no error", err)
			}
			if got["origin"] != tc.want {
				t.Errorf("prune origin = %t, want %t", got["origin"], tc.want)
			}
		})
	}
}

// TestValidRefName checks that the ref names a mirror sync accepts as the
// target of a symbolic link are the ones git accepts as full ref names.
func TestValidRefName(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	for name, want := range map[string]bool{
		"refs/heads/main":          true,
		"refs/remotes/origin/main": true,
		"refs/heads/a-b_c.d":       true,
		"refs/":                    false,
		"refs//x":                  false,
		"refs/heads/x/":            false,
		"refs/heads/../x":          false,
		"refs/heads/.x":            false,
		"refs/heads/x.lock":        false,
		"refs/heads/x@{1}":         false,
		"refs/heads/a\x01b":        false,
		"refs/heads/a b":           false,
		"refs/heads/a~b":           false,
		"refs/heads/a..b":          false,
		"refs/heads/x.":            false,
	} {
		if got := validRefName(context.Background(), name); got != want {
			t.Errorf("validRefName(%q) = %t, want %t", name, got, want)
		}
	}
}

// TestRemotesToPruneMirrorBesideARemoteLeftOut checks that a mirror remote
// is not pruned while the repository has another remote, even one left out
// of the sync, since that remote's refs are under refs/ too.
func TestRemotesToPruneMirrorBesideARemoteLeftOut(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo.git")
	test.RunGit(t, filepath.Dir(repo), "init", "--bare", repo)
	test.RunGit(t, repo, "config", "remote.origin.fetch", "+refs/*:refs/*")
	test.RunGit(t, repo, "config", "remote.backup.fetch", "+refs/heads/*:refs/remotes/backup/*")
	got, err := remotesToPrune(context.Background(), repo, []string{"backup", "origin"}, []string{"origin"})
	if err != nil {
		t.Fatal(err)
	}
	if got["origin"] {
		t.Error("prune origin = true, want false")
	}
}

// TestMirrorSyncRunsOneAtATime checks that syncs of one repository do not
// overlap, for a tracking remote and for a mirror remote with
// +refs/*:refs/*. While a sync's fetch is running, another sync of the
// repository returns ErrMirrorSyncRunning without running git, and a remote
// push of the repository waits until the sync has finished before it
// pushes. A sync started after the first has finished runs.
func TestMirrorSyncRunsOneAtATime(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the git stand-in is a shell script")
	}
	for _, mirror := range []bool{false, true} {
		name := "tracking remote"
		if mirror {
			name = "mirror remote"
		}
		t.Run(name, func(t *testing.T) { testMirrorSyncRunsOneAtATime(t, mirror) })
	}
}

func testMirrorSyncRunsOneAtATime(t *testing.T, mirror bool) {
	be, cfg := newImportBackend(t)
	admin := importers(t, be, true)["database user"]
	head := repositoryWithRemote(t, be, "serial", admin, "https://1.1.1.1/x.git")
	path := be.repoPath("serial")
	if mirror {
		test.RunGit(t, path, "config", "--replace-all", "remote.origin.fetch", "+refs/*:refs/*")
	}

	// A stand-in for git logs when fetch and push start and end; fetch
	// waits until the release file exists. Other commands run git.
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	logFile, release := filepath.Join(dir, "log"), filepath.Join(dir, "release")
	script := "#!/bin/sh\ncase \"$1\" in\n" +
		"fetch) echo 'fetch start' >> '" + logFile + "'; while [ ! -e '" + release + "' ]; do sleep 0.05; done; echo 'fetch end' >> '" + logFile + "'; exit 0 ;;\n" +
		"push) echo 'push start' >> '" + logFile + "'; exit 0 ;;\n" +
		"esac\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil { //nolint:gosec
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	logged := func() []string {
		content, _ := os.ReadFile(logFile)
		return strings.Fields(strings.ReplaceAll(string(content), " ", "_"))
	}

	ctx := context.Background()
	policy := ssrf.GitRemotePolicy{AllowAnySSHHost: true}
	run := func() error {
		s, err := PrepareMirrorSync(ctx, path, policy)
		if err != nil {
			return err
		}
		env, err := RemoteGitEnv(ctx, cfg, path, s.Remotes...)
		if err != nil {
			return err
		}
		return s.Run(ctx, env)
	}

	first := make(chan error, 1)
	go func() { first <- run() }()
	deadline := time.Now().Add(30 * time.Second)
	for len(logged()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the first sync's fetch did not start within 30s")
		}
		time.Sleep(20 * time.Millisecond)
	}

	if err := run(); !errors.Is(err, ErrMirrorSyncRunning) {
		t.Errorf("second sync during the first: %v, want %v", err, ErrMirrorSyncRunning)
	}

	pushed := make(chan error, 1)
	go func() {
		pushed <- be.PushUpdatedRef(ctx, "serial", hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: head})
	}()
	time.Sleep(300 * time.Millisecond)
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err != nil {
		t.Errorf("first sync: %v", err)
	}
	if err := <-pushed; err != nil {
		t.Errorf("remote push: %v", err)
	}
	if got, want := strings.Join(logged(), " "), "fetch_start fetch_end push_start"; got != want {
		t.Errorf("git ran %q, want %q: one fetch, and the push after it", got, want)
	}

	if err := run(); err != nil {
		t.Errorf("sync after the first finished: %v", err)
	}
	if got, want := strings.Join(logged(), " "), "fetch_start fetch_end push_start fetch_start fetch_end"; got != want {
		t.Errorf("git ran %q, want %q", got, want)
	}
}

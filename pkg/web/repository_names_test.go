package web

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matryer/is"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/proto"
)

// A push over HTTP to a missing name creates a repository only under a name
// that cannot place it inside another repository's directory: here the
// private repository "shared", which the signed-in account cannot read.
// Nothing is stored for the refused names.
func TestHTTPPushRefusesNamesInsideAnotherRepository(t *testing.T) {
	is := is.New(t)
	ctx, be, _ := newLFSTestContext(t)
	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	_, err = be.CreateRepository(ctx, "shared", owner, proto.RepositoryOptions{Private: true})
	is.NoErr(err)
	pusher, err := be.CreateUser(ctx, "pusher", proto.UserOptions{})
	is.NoErr(err)
	token, err := be.CreateAccessToken(ctx, pusher, "test", time.Now().Add(time.Hour))
	is.NoErr(err)
	f := &oracleFixture{ctx: ctx, be: be, router: lfsTestRouter(ctx)}

	sharedDir := filepath.Join(config.FromContext(ctx).DataPath, "repos", "shared.git")
	tree := func() string {
		var paths []string
		is.NoErr(filepath.WalkDir(sharedDir, func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(sharedDir, p)
			paths = append(paths, rel)
			return err
		}))
		return strings.Join(paths, "\n")
	}
	before := tree()

	for _, name := range []string{"shared.git/refs/heads/x", "shared.git/hooks"} {
		for _, q := range oracleRequests {
			if !q.creates() {
				continue
			}
			if a := f.do(t, q, name, "Token "+token); a.code == http.StatusOK {
				t.Errorf("%s %s: status %d, want the push refused", q.method, strings.Replace(q.path, "%s", name, 1), a.code)
			}
		}
	}

	if after := tree(); after != before {
		t.Errorf("shared's directory changed:\n%s\nwant:\n%s", after, before)
	}
	var names []string
	is.NoErr(db.FromContext(ctx).SelectContext(ctx, &names, "SELECT name FROM repos ORDER BY name;"))
	is.Equal(strings.Join(names, " "), "shared")

	// A name that nests in no repository is still created by a push.
	a := f.do(t, oracleRequestFor(t, http.MethodGet, "/%s.git/info/refs?service=git-receive-pack"), "team/new", "Token "+token)
	is.Equal(a.code, http.StatusOK)
	_, err = be.Repository(ctx, "team/new")
	is.NoErr(err)
}

// A push over HTTP to a name whose repository directory exists with no
// repository row is refused and leaves the directory as it was.
func TestHTTPPushLeavesATakenDirectory(t *testing.T) {
	is := is.New(t)
	ctx, be, _ := newLFSTestContext(t)
	pusher, err := be.CreateUser(ctx, "pusher", proto.UserOptions{})
	is.NoErr(err)
	token, err := be.CreateAccessToken(ctx, pusher, "test", time.Now().Add(time.Hour))
	is.NoErr(err)
	f := &oracleFixture{ctx: ctx, be: be, router: lfsTestRouter(ctx)}

	taken := filepath.Join(config.FromContext(ctx).DataPath, "repos", "taken.git")
	is.NoErr(os.MkdirAll(taken, 0o755))
	marker := filepath.Join(taken, "being-cloned")
	is.NoErr(os.WriteFile(marker, []byte("kept"), 0o600))

	for _, q := range oracleRequests {
		if !q.creates() {
			continue
		}
		if a := f.do(t, q, "taken", "Token "+token); a.code == http.StatusOK {
			t.Errorf("%s %s: status %d, want the push refused", q.method, strings.Replace(q.path, "%s", "taken", 1), a.code)
		}
	}

	got, err := os.ReadFile(marker)
	is.NoErr(err)
	is.Equal(string(got), "kept")
	_, err = os.Stat(filepath.Join(taken, "HEAD"))
	is.True(errors.Is(err, os.ErrNotExist))
	_, err = be.Repository(ctx, "taken")
	is.True(errors.Is(err, proto.ErrRepoNotFound))
}

// go-get cleans each name up once: the transport form of a repository's name
// finds it, and a name whose cleanup does not settle finds nothing, for the
// whole path and for a shorter one.
func TestGoGetCleansTheNameUpOnce(t *testing.T) {
	is := is.New(t)
	ctx, be, _ := newLFSTestContext(t)
	is.NoErr(be.SetAllowKeyless(ctx, true))
	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	_, err = be.CreateRepository(ctx, "notes", owner, proto.RepositoryOptions{})
	is.NoErr(err)
	f := &oracleFixture{ctx: ctx, be: be, router: lfsTestRouter(ctx)}

	for _, path := range []string{"/%s?go-get=1", "/%s/pkg?go-get=1"} {
		for _, name := range []string{"notes", "notes.git"} {
			a := f.do(t, oracleRequest{http.MethodGet, path, "", ""}, name, "")
			if a.code != http.StatusOK || !strings.Contains(a.body, "go-import") || !strings.Contains(a.body, "/notes git ") {
				t.Errorf("go-get %s: status %d, body %q; want the go-import of notes", fmt.Sprintf(path, name), a.code, a.body)
			}
		}
		// notes/.git/.git is a path inside notes, so go-get answers with
		// notes for it, as for any path below a repository.
		for _, name := range []string{"notes.git.git", "notes.git.git.git"} {
			a := f.do(t, oracleRequest{http.MethodGet, path, "", ""}, name, "")
			if a.code != http.StatusNotFound || strings.Contains(a.body, "go-import") {
				t.Errorf("go-get %s: status %d, body %q; want not found", fmt.Sprintf(path, name), a.code, a.body)
			}
		}
	}
}

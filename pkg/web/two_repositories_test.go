package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/matryer/is"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/test"
)

// HTTP serves the repository access was decided for. Beside a public
// repository "shared" there is a private repository stored as "shared.git".
// A name such as "shared.git.git" is cleaned up to "shared.git", whose Git
// directory is the private repository's, while a further cleanup reaches
// "shared". Callers who may read only "shared" get, for such a name, the
// answer for a repository that does not exist on every Git, LFS and go-get
// route, and nothing is served from the private repository or created.
func TestHTTPActsOnTheRepositoryDecidedFor(t *testing.T) {
	is := is.New(t)
	ctx, be, _ := newLFSTestContext(t)
	is.NoErr(be.SetAllowKeyless(ctx, true))
	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	_, err = be.CreateRepository(ctx, "shared", owner, proto.RepositoryOptions{})
	is.NoErr(err)
	_, err = be.CreateRepository(ctx, "second", owner, proto.RepositoryOptions{Private: true})
	is.NoErr(err)
	dataPath := config.FromContext(ctx).DataPath
	test.StoreRepositoryUnder(t, ctx, db.FromContext(ctx), dataPath, "second", "shared.git", "shared.git.git")

	// The private repository's Git directory holds every file a dumb HTTP
	// request below asks for, so that serving it would answer 200.
	secondDir := filepath.Join(dataPath, "repos", "shared.git.git")
	for _, file := range []string{
		"HEAD", "objects/info/packs", "objects/info/alternates", "objects/info/http-alternates",
		oracleLooseObject, oraclePack, oraclePackIndex,
	} {
		p := filepath.Join(secondDir, filepath.FromSlash(file))
		is.NoErr(os.MkdirAll(filepath.Dir(p), 0o755))
		is.NoErr(os.WriteFile(p, []byte("second repository\n"), 0o644))
	}

	reader, err := be.CreateUser(ctx, "reader", proto.UserOptions{})
	is.NoErr(err)
	is.NoErr(be.AddCollaborator(proto.WithUserContext(ctx, owner), "shared", "reader", access.ReadWriteAccess))
	token, err := be.CreateAccessToken(ctx, reader, "test", time.Now().Add(time.Hour))
	is.NoErr(err)
	f := &oracleFixture{ctx: ctx, be: be, router: lfsTestRouter(ctx)}

	// The requests name the repository exactly as given: "/NAME/info/refs"
	// rather than "/NAME.git/info/refs".
	var requests []oracleRequest
	for _, q := range oracleRequests {
		if strings.Contains(q.path, "go-get") || q.path == "/%s" {
			continue
		}
		q.path = strings.Replace(q.path, "/%s.git/", "/%s/", 1)
		requests = append(requests, q)
	}

	// They reach every route the router registers for Git and LFS.
	router := mux.NewRouter()
	GitController(ctx, router)
	reached := map[string]bool{}
	for _, q := range requests {
		var match mux.RouteMatch
		if router.Match(httptest.NewRequestWithContext(ctx, q.method, fmt.Sprintf(q.path, "shared.git.git"), nil), &match) && match.Route != nil {
			template, _ := match.Route.GetPathTemplate()
			reached[template] = true
		}
	}
	for _, route := range gitRoutes {
		// The text file route, registered before it, serves
		// objects/info/packs, so this route is never reached.
		if route.path == "/objects/info/packs" {
			continue
		}
		if template := "/{repo:.*}" + route.path; !reached[template] {
			t.Errorf("no request reaches the route %s", template)
		}
	}

	for _, caller := range []struct {
		name          string
		authorization string
		want          int
	}{
		{"anonymous", "", http.StatusUnauthorized},
		{"read-write collaborator on shared", "Token " + token, http.StatusNotFound},
	} {
		t.Run(caller.name, func(t *testing.T) {
			// shared is reached by its name and by names that clean up
			// to it.
			for _, name := range []string{"shared", "shared.git"} {
				a := f.do(t, requests[0], name, caller.authorization)
				if a.code != http.StatusOK {
					t.Errorf("fetch %s: status %d, want %d", name, a.code, http.StatusOK)
				}
			}

			for _, name := range []string{"shared.git.git", "shared.git.git.git"} {
				for _, q := range requests {
					a := f.do(t, q, name, caller.authorization)
					if a.code != caller.want {
						t.Errorf("%s %s: status %d, want %d", q.method, strings.Replace(q.path, "%s", name, 1), a.code, caller.want)
					}
				}

				// go-get names neither repository through this name.
				a := f.do(t, oracleRequest{http.MethodGet, "/%s/pkg?go-get=1", "", ""}, name, caller.authorization)
				if a.code != http.StatusNotFound || strings.Contains(a.body, "go-import") {
					t.Errorf("go-get %s/pkg: status %d, body %q; want not found", name, a.code, a.body)
				}
			}
		})
	}

	// Nothing was created, and the private repository is still private.
	var names []string
	is.NoErr(db.FromContext(ctx).SelectContext(ctx, &names, "SELECT name FROM repos ORDER BY name;"))
	is.Equal(strings.Join(names, " "), "shared shared.git")
	if !test.StoredRepository(t, ctx, db.FromContext(ctx), "shared.git").Private {
		t.Error("shared.git is no longer private")
	}
}

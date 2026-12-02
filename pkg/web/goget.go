package web

import (
	"net/http"
	"net/url"
	"path"
	"slices"
	"text/template"

	"charm.land/log/v2"
	"github.com/gorilla/mux"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/utils"
)

var goGetCounter = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "soft_serve",
	Subsystem: "http",
	Name:      "go_get_total",
	Help:      "The total number of go get requests",
}, []string{"repo"})

var repoIndexHTMLTpl = template.Must(template.New("index").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
    <meta http-equiv="Content-Type" content="text/html; charset=utf-8"/>
    <meta http-equiv="refresh" content="0; url=https://godoc.org/{{ .ImportRoot }}/{{.Repo}}">
    <meta name="go-import" content="{{ .ImportRoot }}/{{ .Repo }} git {{ .Config.HTTP.PublicURL }}/{{ .Repo }}.git">
</head>
<body>
Redirecting to docs at <a href="https://godoc.org/{{ .ImportRoot }}/{{ .Repo }}">godoc.org/{{ .ImportRoot }}/{{ .Repo }}</a>...
</body>
</html>
`))

// maxGoGetLookups is how many names a go-get request looks up, from the full
// path upwards, before it answers not found.
const maxGoGetLookups = 32

// GoGetHandler handles go get requests.
func GoGetHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := config.FromContext(ctx)
	be := backend.FromContext(ctx)
	logger := log.FromContext(ctx)
	repo := mux.Vars(r)["repo"]

	// Handle go get requests.
	//
	// Walk up the path to the closest repository the caller may read, and
	// return a 404 if there is none. A repository the caller may not read is
	// passed over as if it did not exist.
	//
	// https://golang.org/cmd/go/#hdr-Remote_import_paths
	// https://go.dev/ref/mod#vcs-branch
	if r.URL.Query().Get("go-get") == "1" {
		repo := repo
		importRoot, err := url.Parse(cfg.HTTP.PublicURL)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		// Find the repository, walking up the path a bounded number of
		// times: each step is a lookup. Only a name that exists is checked
		// for access, which looks it up again. A bearer token only
		// reaches the repositories it names.
		user := proto.UserFromContext(ctx)
		scope, scoped := tokenScope(ctx)
		var name string
		for lookups := 0; ; lookups++ {
			if lookups == maxGoGetLookups {
				renderNotFound(w, r)
				return
			}
			// Each name is cleaned up once. The whole path already was,
			// on the way in, so it must be in its final form; a shorter
			// path is cleaned up here. The answer names that name, so
			// access is decided for it.
			var ok bool
			if lookups == 0 {
				name, ok = repo, utils.SanitizeRepo(repo) == repo
			} else {
				name, ok = utils.ResolveRepo(repo)
			}
			if ok {
				if _, err := be.Repository(ctx, name); err == nil {
					if !scoped || slices.Contains(scope, name) {
						if readable, _ := be.Readable(ctx, name, user); readable != nil {
							break
						}
					}
				}
			}

			if repo == "" || repo == "." || repo == "/" {
				renderNotFound(w, r)
				return
			}

			repo = path.Dir(repo)
		}

		if err := repoIndexHTMLTpl.Execute(w, struct {
			Repo       string
			Config     *config.Config
			ImportRoot string
		}{
			Repo:       name,
			Config:     cfg,
			ImportRoot: importRoot.Host,
		}); err != nil {
			logger.Error("failed to render go get template", "err", err)
			renderInternalServerError(w, r)
			return
		}

		goGetCounter.WithLabelValues(repo).Inc()
		return
	}

	renderNotFound(w, r)
}

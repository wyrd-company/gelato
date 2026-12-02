package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/gorilla/mux"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	gitb "github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/git"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/utils"
)

// GitRoute is a route for git services.
type GitRoute struct {
	method  []string
	handler http.HandlerFunc
	path    string
}

var _ http.Handler = GitRoute{}

// ServeHTTP implements http.Handler. The method is checked before the
// caller is authorized, so a request with the wrong method neither tells
// anything about the repository nor creates it.
func (g GitRoute) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var hasMethod bool
	for _, m := range g.method {
		if m == r.Method {
			hasMethod = true
			break
		}
	}

	if !hasMethod {
		renderMethodNotAllowed(w, r)
		return
	}

	withAccess(g.handler)(w, r)
}

var (
	//nolint:revive
	gitHttpReceiveCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "http",
		Name:      "git_receive_pack_total",
		Help:      "The total number of git push requests",
	}, []string{"repo"})

	//nolint:revive
	gitHttpUploadCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "http",
		Name:      "git_upload_pack_total",
		Help:      "The total number of git fetch/pull requests",
	}, []string{"repo", "file"})
)

func withParams(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		repo := vars["repo"]

		// Construct "file" param from path
		vars["file"] = strings.TrimPrefix(r.URL.Path, "/"+repo+"/")

		// The RPC route names its service in the path. A service in the
		// query string counts only on the ref advertisement, info/refs.
		if vars["service"] == "" && vars["file"] == "info/refs" {
			vars["service"] = getServiceType(r).String()
		}

		// The directory served is set once access is decided (see
		// withAccess): it is the directory of the repository decided for.
		repo = utils.SanitizeRepo(repo)
		vars["repo"] = repo

		// Add repo suffix (.git)
		r.URL.Path = fmt.Sprintf("%s.git/%s", repo, vars["file"])
		r = mux.SetURLVars(r, vars)

		next.ServeHTTP(w, r)
	})
}

// GitController is a router for git services.
func GitController(_ context.Context, r *mux.Router) {
	basePrefix := "/{repo:.*}"
	for _, route := range gitRoutes {
		// NOTE: withParam must always be the outermost wrapper, otherwise the
		// request vars will not be set. The route checks the method, then
		// authorizes the caller (see GitRoute.ServeHTTP).
		r.Handle(basePrefix+route.path, withParams(route))
	}

	// Handle go-get. Its handler checks access to each repository it looks
	// at.
	r.Handle(basePrefix, withParams(withCaller(http.HandlerFunc(GoGetHandler)))).Methods(http.MethodGet)
}

var gitRoutes = []GitRoute{
	// Git services
	// These routes don't handle authentication/authorization.
	// This is handled through wrapping the handlers for each route.
	// See below (withAccess).
	{
		method:  []string{http.MethodPost},
		handler: serviceRpc,
		path:    "/{service:(?:git-upload-archive|git-upload-pack|git-receive-pack)$}",
	},
	{
		method:  []string{http.MethodGet},
		handler: getInfoRefs,
		path:    "/info/refs",
	},
	{
		method:  []string{http.MethodGet},
		handler: getTextFile,
		path:    "/{_:(?:HEAD|objects/info/alternates|objects/info/http-alternates|objects/info/[^/]*)$}",
	},
	{
		method:  []string{http.MethodGet},
		handler: getInfoPacks,
		path:    "/objects/info/packs",
	},
	{
		method:  []string{http.MethodGet},
		handler: getLooseObject,
		path:    "/objects/{_:[0-9a-f]{2}/[0-9a-f]{38}$}",
	},
	{
		method:  []string{http.MethodGet},
		handler: getPackFile,
		path:    "/objects/pack/{_:pack-[0-9a-f]{40}\\.pack$}",
	},
	{
		method:  []string{http.MethodGet},
		handler: getIdxFile,
		path:    "/objects/pack/{_:pack-[0-9a-f]{40}\\.idx$}",
	},
	// Git LFS
	{
		method:  []string{http.MethodPost},
		handler: serviceLfsBatch,
		path:    "/info/lfs/objects/batch",
	},
	{
		// Git LFS basic object handler
		method:  []string{http.MethodGet, http.MethodPut},
		handler: serviceLfsBasic,
		path:    "/info/lfs/objects/basic/{oid:[0-9a-f]{64}$}",
	},
	{
		method:  []string{http.MethodPost},
		handler: serviceLfsBasicVerify,
		path:    "/info/lfs/objects/basic/verify",
	},
	// Git LFS locks
	{
		method:  []string{http.MethodPost, http.MethodGet},
		handler: serviceLfsLocks,
		path:    "/info/lfs/locks",
	},
	{
		method:  []string{http.MethodPost},
		handler: serviceLfsLocksVerify,
		path:    "/info/lfs/locks/verify",
	},
	{
		method:  []string{http.MethodPost},
		handler: serviceLfsLocksDelete,
		path:    "/info/lfs/locks/{lock_id:[0-9]+}/unlock",
	},
}

func askCredentials(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("WWW-Authenticate", `Basic realm="Git" charset="UTF-8", Token, Bearer`)
	w.Header().Set("LFS-Authenticate", `Basic realm="Git LFS" charset="UTF-8", Token, Bearer`)
}

// identify stores the authenticated caller in the request context and
// returns the authentication error, if any.
func identify(r *http.Request) (*http.Request, error) {
	user, err := authenticate(r, mux.Vars(r)["repo"])
	return identified(r, user, err), err
}

// identified logs the outcome of authenticating the caller and stores the
// caller in the request context.
func identified(r *http.Request, user proto.User, err error) *http.Request {
	ctx := r.Context()
	logger := log.FromContext(ctx)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidToken):
		case errors.Is(err, proto.ErrUserNotFound):
		default:
			logger.Error("failed to authenticate", "err", err)
		}
	}

	if user != nil {
		logger.Debug("authenticated", "username", user.Username())
	}

	return r.WithContext(proto.WithUserContext(ctx, user))
}

// tokenScopeKey is the context key for the repositories the caller's bearer
// token may be used for, when withCaller authenticated it.
type tokenScopeKey struct{}

// tokenScope returns the repositories the caller's bearer token may be used
// for, and whether the caller used one.
func tokenScope(ctx context.Context) ([]string, bool) {
	scope, ok := ctx.Value(tokenScopeKey{}).([]string)
	return scope, ok
}

// badCredentials reports whether the caller sent credentials that failed.
func badCredentials(err error) bool {
	return errors.Is(err, ErrInvalidToken) || errors.Is(err, ErrInvalidPassword)
}

func authServiceError(err error) bool {
	return err != nil && !badCredentials(err) && !errors.Is(err, proto.ErrUserNotFound)
}

// requireCaller refuses an anonymous request when keyless access is off.
func requireCaller(w http.ResponseWriter, r *http.Request) bool {
	ctx := r.Context()
	if proto.UserFromContext(ctx) == nil && !backend.FromContext(ctx).AllowKeyless(ctx) {
		askCredentials(w, r)
		renderUnauthorized(w, r)
		return false
	}
	return true
}

// withCaller authenticates the caller without authorizing them for a
// repository. A handler behind it checks access to every repository it
// tells the caller about, and, when the caller used a bearer token, that the
// token names it (see tokenScope).
func withCaller(next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, audience, scoped, err := authenticateCaller(r)
		r = identified(r, user, err)
		if authServiceError(err) {
			renderInternalServerError(w, r)
			return
		}
		if scoped {
			r = r.WithContext(context.WithValue(r.Context(), tokenScopeKey{}, audience))
		}
		if !requireCaller(w, r) {
			return
		}

		if badCredentials(err) {
			renderForbidden(w, r)
			return
		}

		next.ServeHTTP(w, r)
	}
}

// verdict is what withAccess does with a Git or LFS request.
type verdict int

const (
	// serve passes the request to its handler.
	serve verdict = iota
	// createThenServe creates the missing repository, then serves.
	createThenServe
	// denyUnreadable answers a caller who may not read the repository (see
	// denyRead). Private, missing and unreadable repositories all get it.
	denyUnreadable
	// denyCredentials answers 403: the caller's credentials failed.
	denyCredentials
	// denyWrite answers a caller who may read the repository but not write
	// to it: 401 with a challenge when anonymous, 403 when signed in, and
	// the LFS "write access required" error on LFS routes.
	denyWrite
)

// lfsNeedsWrite reports whether an LFS request needs write access: a basic
// upload, and listing, creating, verifying or deleting locks.
// https://github.com/git-lfs/git-lfs/blob/main/docs/api/locking.md
func lfsNeedsWrite(file, method string) bool {
	switch {
	case strings.HasPrefix(file, "info/lfs/locks"):
		// Create lock, list locks, verify locks and delete lock.
		return strings.HasSuffix(file, "lfs/locks") ||
			strings.HasSuffix(file, "lfs/locks/verify") ||
			strings.HasSuffix(file, "/unlock") && method == http.MethodPost
	case strings.HasPrefix(file, "info/lfs/objects/basic"):
		return method == http.MethodPut
	}
	return false
}

// isPushEndpoint reports whether a push to file may create the repository:
// only the push's ref advertisement and the push itself may.
func isPushEndpoint(file string) bool {
	return file == "info/refs" || file == git.ReceivePackService.String()
}

// authorize decides what withAccess does with a request, without touching
// the response, so that the decisions can be tested as a table.
//
// readable is whether the repository exists and the caller may read it. A
// caller who cannot read a repository gets the same verdict whether it is
// private, missing or cannot be read, because readability is decided before
// anything else that depends on the repository. The one difference is
// inherent: a push to a missing name by a caller who may write creates it.
//
// "file" comes from the request path. The service comes from the path on
// the RPC route and from the query string only on info/refs (see
// withParams), and LFS routes are decided by their path alone, whatever
// service a request names.
func authorize(service git.Service, file, method string, readable bool, level access.AccessLevel, badCreds bool) verdict {
	if badCreds {
		return denyCredentials
	}

	switch {
	case strings.HasPrefix(file, "info/lfs"):
		switch {
		case !readable:
			return denyUnreadable
		case lfsNeedsWrite(file, method) && level < access.ReadWriteAccess:
			return denyWrite
		}
	case service == git.ReceivePackService:
		switch {
		case !readable && level >= access.ReadWriteAccess && isPushEndpoint(file):
			return createThenServe
		case !readable:
			return denyUnreadable
		case level < access.ReadWriteAccess:
			return denyWrite
		}
	default:
		if !readable {
			return denyUnreadable
		}
	}

	return serve
}

// denyRead answers a caller who may not read the repository: 401 with a
// challenge when anonymous, so that a client asks for credentials, and 404
// when signed in. LFS routes get the same statuses with an LFS error body.
func denyRead(w http.ResponseWriter, r *http.Request, lfsJSON bool) {
	anonymous := proto.UserFromContext(r.Context()) == nil
	switch {
	case anonymous && lfsJSON:
		askCredentials(w, r)
		renderJSON(w, http.StatusUnauthorized, lfs.ErrorResponse{
			Message: "credentials needed",
		})
	case anonymous:
		askCredentials(w, r)
		renderUnauthorized(w, r)
	case lfsJSON:
		renderJSON(w, http.StatusNotFound, lfs.ErrorResponse{
			Message: "repository not found",
		})
	default:
		renderNotFound(w, r)
	}
}

// withAccess authenticates the caller and authorizes them for the requested
// repository (see authorize).
func withAccess(next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, authErr := identify(r)
		file := mux.Vars(r)["file"]
		lfsJSON := strings.HasPrefix(file, "info/lfs")
		if authServiceError(authErr) {
			if lfsJSON {
				renderJSON(w, http.StatusInternalServerError, lfs.ErrorResponse{
					Message: "internal server error",
				})
			} else {
				renderInternalServerError(w, r)
			}
			return
		}
		if !requireCaller(w, r) {
			return
		}

		ctx := r.Context()
		cfg := config.FromContext(ctx)
		logger := log.FromContext(ctx)
		be := backend.FromContext(ctx)
		repoName := mux.Vars(r)["repo"]
		service := git.Service(mux.Vars(r)["service"])
		user := proto.UserFromContext(ctx)

		if lfsJSON && !cfg.LFS.Enabled {
			logger.Debug("LFS is not enabled, skipping")
			renderNotFound(w, r)
			return
		}

		// The repository is nil unless the caller may read it.
		repo, accessLevel := be.Readable(ctx, repoName, user)
		ctx = proto.WithRepositoryContext(ctx, repo)
		ctx = access.WithContext(ctx, accessLevel)
		r = r.WithContext(ctx)

		switch authorize(service, file, r.Method, repo != nil, accessLevel, badCredentials(authErr)) {
		case createThenServe:
			var err error
			repo, err = be.CreateRepository(ctx, repoName, user, proto.RepositoryOptions{})
			if errors.Is(err, proto.ErrUnauthorized) {
				// Anonymous users cannot create repositories.
				askCredentials(w, r)
				renderUnauthorized(w, r)
				return
			}
			if err != nil {
				logger.Error("failed to create repository", "repo", repoName, "err", err)
				renderInternalServerError(w, r)
				return
			}

			ctx = proto.WithRepositoryContext(ctx, repo)
			r = r.WithContext(ctx)
		case denyUnreadable:
			denyRead(w, r, lfsJSON)
			return
		case denyCredentials:
			if lfsJSON {
				renderJSON(w, http.StatusForbidden, lfs.ErrorResponse{
					Message: "bad credentials",
				})
			} else {
				renderForbidden(w, r)
			}
			return
		case denyWrite:
			switch {
			case lfsJSON:
				renderJSON(w, http.StatusForbidden, lfs.ErrorResponse{
					Message: "write access required",
				})
			case user == nil:
				askCredentials(w, r)
				renderUnauthorized(w, r)
			default:
				renderForbidden(w, r)
			}
			return
		}

		// Serve the repository access was decided for, or the one just
		// created, from its own directory, never from one built from the
		// request.
		if repo == nil {
			denyRead(w, r, lfsJSON)
			return
		}
		// A push, or an LFS request that writes, holds the repository's
		// name until it is done, so that the repository is not renamed or
		// deleted while the request writes to it (see
		// backend.HoldRepository).
		if file == git.ReceivePackService.String() && service == git.ReceivePackService ||
			lfsJSON && lfsNeedsWrite(file, r.Method) {
			release, err := be.HoldRepository(ctx, repo)
			if errors.Is(err, proto.ErrRepoNotFound) {
				denyRead(w, r, lfsJSON)
				return
			}
			if err != nil {
				logger.Error("failed to hold the repository for a write", "repo", repo.Name(), "err", err)
				renderInternalServerError(w, r)
				return
			}
			defer release()
		}

		vars := mux.Vars(r)
		vars["repo"] = repo.Name()
		vars["dir"] = be.RepositoryPath(repo)
		r = mux.SetURLVars(r, vars)

		next.ServeHTTP(w, r)
	}
}

//nolint:revive
func serviceRpc(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := config.FromContext(ctx)
	logger := log.FromContext(ctx)
	service, dir, repoName := git.Service(mux.Vars(r)["service"]), mux.Vars(r)["dir"], mux.Vars(r)["repo"]

	if !isSmart(r, service) {
		renderForbidden(w, r)
		return
	}

	if service == git.ReceivePackService {
		gitHttpReceiveCounter.WithLabelValues(repoName)
	}

	w.Header().Set("Content-Type", fmt.Sprintf("application/x-%s-result", service))
	w.Header().Set("Connection", "Keep-Alive")
	w.Header().Set("Transfer-Encoding", "chunked")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)

	version := r.Header.Get("Git-Protocol")

	var stdout bytes.Buffer
	cmd := git.ServiceCommand{
		Stdout: &stdout,
		Dir:    dir,
	}

	switch service {
	case git.UploadPackService, git.ReceivePackService:
		cmd.Args = append(cmd.Args, "--stateless-rpc")
	}

	user := proto.UserFromContext(ctx)
	cmd.Env = cfg.Environ()
	cmd.Env = append(cmd.Env, []string{
		"SOFT_SERVE_REPO_NAME=" + repoName,
		"SOFT_SERVE_REPO_PATH=" + dir,
		"SOFT_SERVE_LOG_PATH=" + filepath.Join(cfg.DataPath, "log", "hooks.log"),
	}...)
	if user != nil {
		cmd.Env = append(cmd.Env, []string{
			"SOFT_SERVE_USERNAME=" + user.Username(),
		}...)
	}
	if len(version) != 0 {
		cmd.Env = append(cmd.Env, []string{
			fmt.Sprintf("GIT_PROTOCOL=%s", version),
		}...)
	}

	var (
		err    error
		reader io.ReadCloser
	)

	// Handle gzip encoding
	reader = r.Body
	switch r.Header.Get("Content-Encoding") {
	case "gzip":
		reader, err = gzip.NewReader(reader)
		if err != nil {
			logger.Errorf("failed to create gzip reader: %v", err)
			renderInternalServerError(w, r)
			return
		}
		defer reader.Close() //nolint: errcheck
	}

	cmd.Stdin = reader
	cmd.Stdout = &flushResponseWriter{w}

	if err := service.Handler(ctx, cmd); err != nil {
		logger.Errorf("failed to handle service: %v", err)
		return
	}

	if service == git.ReceivePackService {
		if err := git.EnsureDefaultBranch(ctx, cmd.Dir); err != nil {
			logger.Errorf("failed to ensure default branch: %s", err)
		}
	}
}

// Handle buffered output
// Useful when using proxies
type flushResponseWriter struct {
	http.ResponseWriter
}

func (f *flushResponseWriter) ReadFrom(r io.Reader) (int64, error) {
	flusher := http.NewResponseController(f.ResponseWriter)

	var n int64
	p := make([]byte, 1024)
	for {
		nRead, err := r.Read(p)
		if err == io.EOF {
			break
		}
		nWrite, err := f.ResponseWriter.Write(p[:nRead])
		if err != nil {
			return n, err
		}
		if nRead != nWrite {
			return n, err
		}
		n += int64(nRead)
		// ResponseWriter must support http.Flusher to handle buffered output.
		if err := flusher.Flush(); err != nil {
			return n, fmt.Errorf("%w: error while flush", err)
		}
	}

	return n, nil
}

func getInfoRefs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := config.FromContext(ctx)
	dir, repoName, file := mux.Vars(r)["dir"], mux.Vars(r)["repo"], mux.Vars(r)["file"]
	service := git.Service(mux.Vars(r)["service"])
	protocol := r.Header.Get("Git-Protocol")

	gitHttpUploadCounter.WithLabelValues(repoName, file).Inc()

	if service != "" && (service == git.UploadPackService || service == git.ReceivePackService) {
		// Smart HTTP
		var refs bytes.Buffer
		cmd := git.ServiceCommand{
			Stdout: &refs,
			Dir:    dir,
			Args:   []string{"--stateless-rpc", "--advertise-refs"},
		}

		user := proto.UserFromContext(ctx)
		cmd.Env = cfg.Environ()
		cmd.Env = append(cmd.Env, []string{
			"SOFT_SERVE_REPO_NAME=" + repoName,
			"SOFT_SERVE_REPO_PATH=" + dir,
			"SOFT_SERVE_LOG_PATH=" + filepath.Join(cfg.DataPath, "log", "hooks.log"),
		}...)
		if user != nil {
			cmd.Env = append(cmd.Env, []string{
				"SOFT_SERVE_USERNAME=" + user.Username(),
			}...)
		}
		if len(protocol) != 0 {
			cmd.Env = append(cmd.Env, fmt.Sprintf("GIT_PROTOCOL=%s", protocol))
		}

		var version int
		for _, p := range strings.Split(protocol, ":") {
			if strings.HasPrefix(p, "version=") {
				if v, _ := strconv.Atoi(p[8:]); v > version {
					version = v
				}
			}
		}

		if err := service.Handler(ctx, cmd); err != nil {
			renderNotFound(w, r)
			return
		}

		hdrNocache(w)
		w.Header().Set("Content-Type", fmt.Sprintf("application/x-%s-advertisement", service))
		w.WriteHeader(http.StatusOK)
		if version < 2 {
			git.WritePktline(w, "# service="+service.String()) //nolint: errcheck
		}
		w.Write(refs.Bytes()) //nolint: errcheck
	} else {
		// Dumb HTTP
		updateServerInfo(ctx, dir) //nolint: errcheck
		hdrNocache(w)
		sendFile("text/plain; charset=utf-8", w, r)
	}
}

func getInfoPacks(w http.ResponseWriter, r *http.Request) {
	hdrCacheForever(w)
	sendFile("text/plain; charset=utf-8", w, r)
}

func getLooseObject(w http.ResponseWriter, r *http.Request) {
	hdrCacheForever(w)
	sendFile("application/x-git-loose-object", w, r)
}

func getPackFile(w http.ResponseWriter, r *http.Request) {
	hdrCacheForever(w)
	sendFile("application/x-git-packed-objects", w, r)
}

func getIdxFile(w http.ResponseWriter, r *http.Request) {
	hdrCacheForever(w)
	sendFile("application/x-git-packed-objects-toc", w, r)
}

func getTextFile(w http.ResponseWriter, r *http.Request) {
	hdrNocache(w)
	sendFile("text/plain", w, r)
}

func sendFile(contentType string, w http.ResponseWriter, r *http.Request) {
	dir, file := mux.Vars(r)["dir"], mux.Vars(r)["file"]
	reqFile := filepath.Join(dir, file)

	f, err := os.Stat(reqFile)
	if os.IsNotExist(err) {
		renderNotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", f.Size()))
	w.Header().Set("Last-Modified", f.ModTime().Format(http.TimeFormat))
	http.ServeFile(w, r, reqFile)
}

// getServiceType returns the Git service named by the request's "service"
// query parameter, as in info/refs?service=git-upload-pack. It reads only the
// URL: withParams calls it before the access check, which must not parse a
// request body.
func getServiceType(r *http.Request) git.Service {
	service := r.URL.Query().Get("service")
	if !strings.HasPrefix(service, "git-") {
		return ""
	}

	return git.Service(service)
}

func isSmart(r *http.Request, service git.Service) bool {
	contentType := r.Header.Get("Content-Type")
	return strings.HasPrefix(contentType, fmt.Sprintf("application/x-%s-request", service))
}

func updateServerInfo(ctx context.Context, dir string) error {
	return gitb.UpdateServerInfo(ctx, dir)
}

// HTTP error response handling functions

func renderBadRequest(w http.ResponseWriter, r *http.Request) {
	renderStatus(http.StatusBadRequest)(w, r)
}

func renderMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	if r.Proto == "HTTP/1.1" {
		renderStatus(http.StatusMethodNotAllowed)(w, r)
	} else {
		renderBadRequest(w, r)
	}
}

func renderNotFound(w http.ResponseWriter, r *http.Request) {
	renderStatus(http.StatusNotFound)(w, r)
}

func renderUnauthorized(w http.ResponseWriter, r *http.Request) {
	renderStatus(http.StatusUnauthorized)(w, r)
}

func renderForbidden(w http.ResponseWriter, r *http.Request) {
	renderStatus(http.StatusForbidden)(w, r)
}

func renderInternalServerError(w http.ResponseWriter, r *http.Request) {
	renderStatus(http.StatusInternalServerError)(w, r)
}

// Header writing functions

func hdrNocache(w http.ResponseWriter) {
	w.Header().Set("Expires", "Fri, 01 Jan 1980 00:00:00 GMT")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Cache-Control", "no-cache, max-age=0, must-revalidate")
}

func hdrCacheForever(w http.ResponseWriter) {
	now := time.Now().Unix()
	expires := now + 31536000
	w.Header().Set("Date", fmt.Sprintf("%d", now))
	w.Header().Set("Expires", fmt.Sprintf("%d", expires))
	w.Header().Set("Cache-Control", "public, max-age=31536000")
}

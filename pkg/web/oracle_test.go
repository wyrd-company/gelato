package web

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/keygen"
	"github.com/golang-jwt/jwt/v5"
	"github.com/matryer/is"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/jwk"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// oracleFixture is a server with a private repository "secret", a private
// repository "broken" whose directory is gone so that it cannot be read, a
// public repository "open", all owned by "owner", a signed-in user
// "stranger" and a no-access collaborator "blocked" on the private ones.
type oracleFixture struct {
	ctx    context.Context
	be     *backend.Backend
	router http.Handler
	owner  proto.User
	tokens map[string]string
}

func newOracleFixture(t *testing.T) *oracleFixture {
	t.Helper()
	is := is.New(t)
	ctx, be, _ := newLFSTestContext(t)

	// Bearer tokens are signed and checked with the SSH host key, which
	// must be on disk for both to use the same key.
	cfg := config.FromContext(ctx)
	cfg.SSH.KeyPath = filepath.Join(t.TempDir(), "host_ed25519")
	_, err := keygen.New(cfg.SSH.KeyPath, keygen.WithKeyType(keygen.Ed25519), keygen.WithWrite())
	is.NoErr(err)
	is.NoErr(be.SetAllowKeyless(ctx, true))

	f := &oracleFixture{ctx: ctx, be: be, router: lfsTestRouter(ctx), tokens: map[string]string{}}
	f.owner, err = be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	ownerCtx := proto.WithUserContext(ctx, f.owner)
	for name, private := range map[string]bool{"secret": true, "broken": true, "open": false} {
		_, err := be.CreateRepository(ctx, name, f.owner, proto.RepositoryOptions{Private: private})
		is.NoErr(err)
	}
	for _, name := range []string{"owner", "stranger", "blocked"} {
		user := f.owner
		if name != "owner" {
			user, err = be.CreateUser(ctx, name, proto.UserOptions{})
			is.NoErr(err)
		}
		f.tokens[name], err = be.CreateAccessToken(ctx, user, "test", time.Now().Add(time.Hour))
		is.NoErr(err)
	}
	for _, repo := range []string{"secret", "broken"} {
		is.NoErr(be.AddCollaborator(ownerCtx, repo, "blocked", access.NoAccess))
	}
	is.NoErr(os.RemoveAll(filepath.Join(cfg.DataPath, "repos", "broken.git")))
	return f
}

// mintJWT signs a bearer token for user, as `jwt` over SSH and
// git-lfs-authenticate do.
func mintJWT(ctx context.Context, t *testing.T, user proto.User, audience ...string) string {
	t.Helper()
	is := is.New(t)
	cfg := config.FromContext(ctx)
	kp, err := jwk.NewPair(cfg)
	is.NoErr(err)

	now := time.Now()
	token := jwt.NewWithClaims(jwk.SigningMethod, jwt.RegisteredClaims{
		Subject:   fmt.Sprintf("%s#%d", user.Username(), user.ID()),
		ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
		NotBefore: jwt.NewNumericDate(now),
		IssuedAt:  jwt.NewNumericDate(now),
		Issuer:    cfg.HTTP.PublicURL,
		Audience:  audience,
	})
	token.Header["kid"] = kp.JWK().KeyID
	signed, err := token.SignedString(kp.PrivateKey())
	is.NoErr(err)
	return "Bearer " + signed
}

// oracleRequest is a request whose path names a repository with %s.
type oracleRequest struct {
	method, path, contentType, body string
}

const oracleOID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// The files the dumb HTTP requests below ask for, relative to a Git
// directory.
const (
	oracleLooseObject = "objects/ab/cdef0123456789abcdef0123456789abcdef01"
	oraclePack        = "objects/pack/pack-0123456789abcdef0123456789abcdef01234567.pack"
	oraclePackIndex   = "objects/pack/pack-0123456789abcdef0123456789abcdef01234567.idx"
)

var oracleRequests = []oracleRequest{
	{http.MethodGet, "/%s.git/info/refs?service=git-upload-pack", "", ""},
	{http.MethodGet, "/%s.git/info/refs?service=git-receive-pack", "", ""},
	{http.MethodGet, "/%s.git/info/refs", "", ""},
	{http.MethodGet, "/%s/info/refs?service=git-upload-pack", "", ""},
	{http.MethodPost, "/%s.git/git-upload-pack", "application/x-git-upload-pack-request", "0000"},
	{http.MethodPost, "/%s.git/git-receive-pack", "application/x-git-receive-pack-request", "0000"},
	{http.MethodPost, "/%s.git/git-upload-archive", "application/x-git-upload-archive-request", "0000"},
	{http.MethodGet, "/%s.git/HEAD", "", ""},
	{http.MethodGet, "/%s.git/HEAD?service=git-receive-pack", "", ""},
	{http.MethodGet, "/%s.git/objects/info/packs", "", ""},
	{http.MethodGet, "/%s.git/objects/info/packs?service=git-receive-pack", "", ""},
	{http.MethodGet, "/%s.git/objects/info/packs?go-get=1", "", ""},
	{http.MethodGet, "/%s.git/objects/info/alternates", "", ""},
	{http.MethodGet, "/%s.git/objects/info/http-alternates", "", ""},
	{http.MethodGet, "/%s.git/" + oracleLooseObject, "", ""},
	{http.MethodGet, "/%s.git/" + oraclePack, "", ""},
	{http.MethodGet, "/%s.git/" + oraclePackIndex, "", ""},
	{http.MethodPost, "/%s.git/info/lfs/objects/batch", lfs.MediaType, `{"operation":"download","objects":[]}`},
	{http.MethodPost, "/%s.git/info/lfs/objects/batch?service=git-receive-pack", lfs.MediaType, `{"operation":"upload","objects":[]}`},
	{http.MethodGet, "/%s.git/info/lfs/objects/basic/" + oracleOID, "", ""},
	{http.MethodGet, "/%s.git/info/lfs/objects/basic/" + oracleOID + "?go-get=1", "", ""},
	{http.MethodPut, "/%s.git/info/lfs/objects/basic/" + oracleOID, "application/octet-stream", "x"},
	{http.MethodPost, "/%s.git/info/lfs/objects/basic/verify", lfs.MediaType, `{"oid":"` + oracleOID + `","size":1}`},
	{http.MethodGet, "/%s.git/info/lfs/locks", lfs.MediaType, ""},
	{http.MethodPost, "/%s.git/info/lfs/locks", lfs.MediaType, `{"path":"a"}`},
	{http.MethodPost, "/%s.git/info/lfs/locks/verify", lfs.MediaType, `{}`},
	{http.MethodPost, "/%s.git/info/lfs/locks/1/unlock", lfs.MediaType, `{}`},
	{http.MethodGet, "/%s?go-get=1", "", ""},
	{http.MethodGet, "/%s/sub/pkg?go-get=1", "", ""},
	{http.MethodGet, "/%s", "", ""},
}

// oracleRequestFor returns the request in oracleRequests with method and path.
func oracleRequestFor(t *testing.T, method, path string) oracleRequest {
	t.Helper()
	for _, q := range oracleRequests {
		if q.method == method && q.path == path {
			return q
		}
	}
	t.Fatalf("no request %s %s", method, path)
	return oracleRequest{}
}

// creates reports whether the request may create a missing repository.
func (q oracleRequest) creates() bool {
	return strings.Contains(q.path, "info/refs?service=git-receive-pack") ||
		strings.HasSuffix(q.path, "/git-receive-pack")
}

// answer is what a caller can compare between two repository names.
type answer struct {
	code                                  int
	wwwAuth, lfsAuth, contentType, body   string
	location, contentLength, cacheControl string
}

func (f *oracleFixture) do(t *testing.T, q oracleRequest, name, authorization string) (a answer) {
	t.Helper()
	target := fmt.Sprintf(q.path, name)
	req := httptest.NewRequestWithContext(f.ctx, q.method, target, strings.NewReader(q.body))
	if q.contentType != "" {
		req.Header.Set("Content-Type", q.contentType)
		req.Header.Set("Accept", q.contentType)
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	w := httptest.NewRecorder()
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("%s %s: handler panicked: %v", q.method, target, p)
			a = answer{code: -1}
		}
	}()
	f.router.ServeHTTP(w, req)
	h := w.Result().Header
	return answer{
		code:          w.Code,
		wwwAuth:       h.Get("WWW-Authenticate"),
		lfsAuth:       h.Get("LFS-Authenticate"),
		contentType:   h.Get("Content-Type"),
		body:          w.Body.String(),
		location:      h.Get("Location"),
		contentLength: h.Get("Content-Length"),
		cacheControl:  h.Get("Cache-Control"),
	}
}

// basicAuth is an Authorization header for HTTP basic authentication.
func basicAuth(username, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password))
}

// oracleCaller is someone who cannot read "secret" or "broken".
type oracleCaller struct {
	name string
	// anon is the anonymous access setting for the caller's requests.
	anon access.AccessLevel
	// authorization returns the Authorization header for a request that
	// names the repository.
	authorization func(repo string) string
	// mayCreate is set for callers whose push to a missing name creates it.
	mayCreate bool
}

func (f *oracleFixture) callers(t *testing.T) []oracleCaller {
	t.Helper()
	stranger, err := f.be.User(f.ctx, "stranger")
	if err != nil {
		t.Fatal(err)
	}
	fixed := func(h string) func(string) string { return func(string) string { return h } }
	cert := certauth.NewIdentity(&ssh.Certificate{
		CertType:        ssh.UserCert,
		KeyId:           "certwriter",
		ValidPrincipals: []string{"user:certwriter", "repo:open:write"},
	})
	return []oracleCaller{
		{name: "anonymous, anonymous access no-access", anon: access.NoAccess, authorization: fixed("")},
		{name: "anonymous, anonymous access read-only", anon: access.ReadOnlyAccess, authorization: fixed("")},
		{name: "anonymous, anonymous access read-write", anon: access.ReadWriteAccess, authorization: fixed("")},
		{name: "anonymous, anonymous access admin", anon: access.AdminAccess, authorization: fixed("")},
		{name: "signed in with an access token", anon: access.ReadOnlyAccess, authorization: fixed("Token " + f.tokens["stranger"]), mayCreate: true},
		{name: "signed in with a token as password", anon: access.ReadOnlyAccess, authorization: fixed(basicAuth("stranger", f.tokens["stranger"])), mayCreate: true},
		{name: "no-access collaborator", anon: access.ReadWriteAccess, authorization: fixed("Token " + f.tokens["blocked"]), mayCreate: true},
		{name: "bearer token for the requested repository", anon: access.ReadOnlyAccess, authorization: func(repo string) string {
			return mintJWT(f.ctx, t, stranger, repo)
		}, mayCreate: true},
		{name: "bearer token among others for the requested repository", anon: access.ReadOnlyAccess, authorization: func(repo string) string {
			return mintJWT(f.ctx, t, stranger, "a", repo, "b")
		}, mayCreate: true},
		{name: "bearer token for another repository", anon: access.ReadWriteAccess, authorization: fixed(mintJWT(f.ctx, t, stranger, "elsewhere"))},
		{name: "bearer token for no repository", anon: access.ReadOnlyAccess, authorization: fixed(mintJWT(f.ctx, t, stranger))},
		{name: "certificate bearer token", anon: access.ReadOnlyAccess, authorization: func(repo string) string {
			return mintJWT(f.ctx, t, cert, repo)
		}},
		{name: "unparsable bearer token", anon: access.ReadWriteAccess, authorization: fixed("Bearer garbage")},
		{name: "wrong password", anon: access.ReadWriteAccess, authorization: fixed(basicAuth("stranger", "wrong"))},
	}
}

// A caller who cannot read a repository gets the same answer over HTTP for a
// private repository, one that cannot be read, and one that does not exist,
// on every Git, LFS and go-get route.
func TestPrivateAndMissingRepositoriesAnswerAlike(t *testing.T) {
	f := newOracleFixture(t)
	for _, c := range f.callers(t) {
		t.Run(c.name, func(t *testing.T) {
			if err := f.be.SetAnonAccess(f.ctx, c.anon); err != nil {
				t.Fatal(err)
			}
			for _, q := range oracleRequests {
				private := f.do(t, q, "secret", c.authorization("secret"))
				broken := f.do(t, q, "broken", c.authorization("broken"))
				if private.code < 400 {
					t.Errorf("%s %s: private: status %d, want a refusal", q.method, q.path, private.code)
				}
				if broken != private {
					t.Errorf("%s %s: cannot be read: %+v, private: %+v; want the same", q.method, q.path, broken, private)
				}
				if c.mayCreate && q.creates() {
					continue
				}
				missing := f.do(t, q, "ghost", c.authorization("ghost"))
				if missing != private {
					t.Errorf("%s %s: missing: %+v, private: %+v; want the same", q.method, q.path, missing, private)
				}
			}
			if _, err := f.be.Repository(f.ctx, "ghost"); err == nil {
				t.Error("a request created the missing repository")
			}
		})
	}
}

// The answers callers get are the ones Git and Git LFS clients act on: a
// challenge for anonymous callers, not found for signed-in ones, and
// forbidden for bad credentials.
func TestUnreadableRepositoryAnswers(t *testing.T) {
	is := is.New(t)
	f := newOracleFixture(t)
	stranger, err := f.be.User(f.ctx, "stranger")
	is.NoErr(err)
	fetch := oracleRequests[0]
	batch := oracleRequestFor(t, http.MethodPost, "/%s.git/info/lfs/objects/batch")

	a := f.do(t, fetch, "secret", "")
	is.Equal(a.code, http.StatusUnauthorized)
	is.True(strings.Contains(a.wwwAuth, "Basic"))
	a = f.do(t, batch, "secret", "")
	is.Equal(a.code, http.StatusUnauthorized)
	is.True(strings.Contains(a.body, "credentials needed"))

	a = f.do(t, fetch, "secret", "Token "+f.tokens["stranger"])
	is.Equal(a.code, http.StatusNotFound)
	is.Equal(a.wwwAuth, "")
	a = f.do(t, batch, "secret", "Token "+f.tokens["stranger"])
	is.Equal(a.code, http.StatusNotFound)
	is.True(strings.Contains(a.body, "repository not found"))

	for _, authorization := range []string{
		"Bearer garbage",
		mintJWT(f.ctx, t, stranger, "elsewhere"),
		mintJWT(f.ctx, t, stranger, "secret.git"),
	} {
		is.Equal(f.do(t, fetch, "secret", authorization).code, http.StatusForbidden)
		a = f.do(t, batch, "secret", authorization)
		is.Equal(a.code, http.StatusForbidden)
		is.True(strings.Contains(a.body, "bad credentials"))
	}
}

// A push to a missing name by a signed-in user still creates it, while a
// push to a private repository they cannot read is refused as not found.
func TestPushCreatesOnlyMissingRepositories(t *testing.T) {
	is := is.New(t)
	f := newOracleFixture(t)
	stranger, err := f.be.User(f.ctx, "stranger")
	is.NoErr(err)
	advert := oracleRequest{http.MethodGet, "/%s.git/info/refs?service=git-receive-pack", "", ""}
	push := oracleRequest{http.MethodPost, "/%s.git/git-receive-pack", "application/x-git-receive-pack-request", "0000"}

	is.Equal(f.do(t, advert, "secret", "Token "+f.tokens["stranger"]).code, http.StatusNotFound)
	is.Equal(f.do(t, push, "secret", "Token "+f.tokens["stranger"]).code, http.StatusNotFound)
	is.Equal(f.do(t, advert, "broken", "Token "+f.tokens["owner"]).code, http.StatusNotFound)

	is.Equal(f.do(t, advert, "new1", "Token "+f.tokens["stranger"]).code, http.StatusOK)
	is.Equal(f.do(t, advert, "new2", mintJWT(f.ctx, t, stranger, "new2")).code, http.StatusOK)
	for _, name := range []string{"new1", "new2"} {
		_, err := f.be.Repository(f.ctx, name)
		is.NoErr(err)
	}

	// Anonymous callers cannot create repositories, even when anonymous
	// access lets them write.
	is.NoErr(f.be.SetAnonAccess(f.ctx, access.ReadWriteAccess))
	a := f.do(t, advert, "new3", "")
	is.Equal(a.code, http.StatusUnauthorized)
	is.Equal(a, f.do(t, advert, "secret", ""))
	_, err = f.be.Repository(f.ctx, "new3")
	is.True(err != nil)
}

// A caller who may read but not write is told so, since the repository's
// existence is no secret from them; and a push service named on a route
// that is not a push changes nothing.
func TestReadersAreToldTheyCannotWrite(t *testing.T) {
	is := is.New(t)
	f := newOracleFixture(t)
	is.NoErr(f.be.AddCollaborator(proto.WithUserContext(f.ctx, f.owner), "secret", "stranger", access.ReadOnlyAccess))
	reader := "Token " + f.tokens["stranger"]

	is.Equal(f.do(t, oracleRequests[0], "secret", reader).code, http.StatusOK)
	is.Equal(f.do(t, oracleRequests[1], "secret", reader).code, http.StatusForbidden)
	is.Equal(f.do(t, oracleRequests[5], "secret", reader).code, http.StatusForbidden)
	a := f.do(t, oracleRequests[1], "open", "")
	is.Equal(a.code, http.StatusUnauthorized)
	is.True(strings.Contains(a.wwwAuth, "Basic"))

	head := f.do(t, oracleRequests[7], "secret", reader)
	is.Equal(head.code, http.StatusOK)
	is.Equal(f.do(t, oracleRequests[8], "secret", reader), head)
	packs := f.do(t, oracleRequests[9], "open", "")
	is.Equal(f.do(t, oracleRequests[10], "open", ""), packs)
}

// A request whose method does not fit its route is refused before anything
// else, so it neither tells whether the repository exists nor creates one.
func TestWrongMethodIsRefusedFirst(t *testing.T) {
	is := is.New(t)
	f := newOracleFixture(t)
	is.NoErr(f.be.SetAnonAccess(f.ctx, access.ReadWriteAccess))
	for _, name := range []string{"secret", "ghost", "ghost/objects/info", "secret/objects/info"} {
		for _, authorization := range []string{"", "Token " + f.tokens["stranger"]} {
			for _, q := range []oracleRequest{
				{http.MethodGet, "/%s/git-receive-pack", "", ""},
				{http.MethodGet, "/%s.git/git-receive-pack", "", ""},
				{http.MethodPost, "/%s.git/info/refs?service=git-receive-pack", "", ""},
				{http.MethodDelete, "/%s.git/info/lfs/objects/batch", "", ""},
			} {
				is.Equal(f.do(t, q, name, authorization).code, http.StatusMethodNotAllowed)
			}
		}
	}
	for _, name := range []string{"ghost", "ghost/objects/info", "secret/objects/info"} {
		_, err := f.be.Repository(f.ctx, name)
		is.True(err != nil)
	}
}

// go-get answers with the closest repository the caller may read, and passes
// over one they may not read as if it did not exist.
func TestGoGetOnlyNamesReadableRepositories(t *testing.T) {
	is := is.New(t)
	f := newOracleFixture(t)
	ownerCtx := proto.WithUserContext(f.ctx, f.owner)
	_, err := f.be.CreateRepository(ownerCtx, "secret/inner", f.owner, proto.RepositoryOptions{})
	is.NoErr(err)
	_, err = f.be.CreateRepository(ownerCtx, "open/hidden", f.owner, proto.RepositoryOptions{Private: true})
	is.NoErr(err)
	get := func(path, authorization string) answer {
		return f.do(t, oracleRequest{http.MethodGet, "%s", "", ""}, path, authorization)
	}
	goImport := func(repo string) string {
		return `content="localhost:23232/` + repo + ` git http://localhost:23232/` + repo + `.git"`
	}

	for _, authorization := range []string{"", "Token " + f.tokens["stranger"], "Token " + f.tokens["blocked"]} {
		// Inside a private repository: not found, like inside a missing one.
		a := get("/secret/pkg?go-get=1", authorization)
		is.Equal(a.code, http.StatusNotFound)
		is.True(!strings.Contains(a.body, "go-import"))
		is.Equal(a, get("/ghost/pkg?go-get=1", authorization))

		// A readable repository inside an unreadable one is found.
		a = get("/secret/inner/pkg?go-get=1", authorization)
		is.Equal(a.code, http.StatusOK)
		is.True(strings.Contains(a.body, goImport("secret/inner")))

		// An unreadable repository inside a readable one is passed over.
		a = get("/open/hidden/pkg?go-get=1", authorization)
		is.Equal(a.code, http.StatusOK)
		is.True(strings.Contains(a.body, goImport("open")))
		is.Equal(a, get("/open/missing/pkg?go-get=1", authorization))
	}

	// The owner finds the private repository.
	a := get("/secret/pkg?go-get=1", "Token "+f.tokens["owner"])
	is.Equal(a.code, http.StatusOK)
	is.True(strings.Contains(a.body, goImport("secret")))

	// Bad credentials are refused before any lookup.
	is.Equal(get("/open/pkg?go-get=1", "Bearer garbage").code, http.StatusForbidden)
}

// A bearer token reaches only the repositories its audience names, also on
// go-get, which answers with a repository the token was not issued for the
// requested path: the repository selected for the answer must be one the
// token names, and others are passed over as ones the caller may not read.
func TestGoGetBearerTokenReachesOnlyItsRepositories(t *testing.T) {
	is := is.New(t)
	f := newOracleFixture(t)
	_, err := f.be.CreateRepository(proto.WithUserContext(f.ctx, f.owner), "open/inner", f.owner, proto.RepositoryOptions{Private: true})
	is.NoErr(err)
	stranger, err := f.be.User(f.ctx, "stranger")
	is.NoErr(err)
	get := func(path, authorization string) answer {
		return f.do(t, oracleRequest{http.MethodGet, "%s", "", ""}, path, authorization)
	}
	goImport := func(repo string) string {
		return `content="localhost:23232/` + repo + ` git http://localhost:23232/` + repo + `.git"`
	}

	for _, tt := range []struct {
		name     string
		user     proto.User
		audience []string
		path     string
		want     string // the repository named, or "" for not found
	}{
		{"stranger, token for the repository selected", stranger, []string{"open"}, "/open/inner/pkg", "open"},
		{"stranger, token for the path only", stranger, []string{"open/inner/pkg"}, "/open/inner/pkg", ""},
		{"stranger, token for the unreadable child", stranger, []string{"open/inner"}, "/open/inner/pkg", ""},
		{"stranger, token for another repository", stranger, []string{"elsewhere"}, "/open/inner/pkg", ""},
		{"owner, token for the child", f.owner, []string{"open/inner"}, "/open/inner/pkg", "open/inner"},
		{"owner, token for the parent only", f.owner, []string{"open"}, "/open/inner/pkg", "open"},
		{"owner, token for both", f.owner, []string{"open", "open/inner"}, "/open/inner/pkg", "open/inner"},
		{"owner, token for the path only", f.owner, []string{"open/inner/pkg"}, "/open/inner/pkg", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := get(tt.path+"?go-get=1", mintJWT(f.ctx, t, tt.user, tt.audience...))
			if tt.want == "" {
				if a.code != http.StatusNotFound || strings.Contains(a.body, "go-import") {
					t.Errorf("status %d, body %q; want not found", a.code, a.body)
				}
				return
			}
			if a.code != http.StatusOK || !strings.Contains(a.body, goImport(tt.want)) {
				t.Errorf("status %d, body %q; want the go-import of %s", a.code, a.body, tt.want)
			}
		})
	}

	// With a token for the name asked about, a private repository and a
	// missing one answer the same.
	private := get("/secret/pkg?go-get=1", mintJWT(f.ctx, t, stranger, "secret"))
	missing := get("/ghost/pkg?go-get=1", mintJWT(f.ctx, t, stranger, "ghost"))
	is.Equal(private.code, http.StatusNotFound)
	is.Equal(missing, private)
}

// A bearer token that names no account, such as one issued to a certificate
// identity, leaves its caller anonymous on go-get and still reaches only the
// repositories its audience names.
func TestGoGetCertificateTokenReachesOnlyItsRepositories(t *testing.T) {
	is := is.New(t)
	f := newOracleFixture(t)
	_, err := f.be.CreateRepository(proto.WithUserContext(f.ctx, f.owner), "open/inner", f.owner, proto.RepositoryOptions{Private: true})
	is.NoErr(err)
	cert := certauth.NewIdentity(&ssh.Certificate{
		CertType:        ssh.UserCert,
		KeyId:           "certwriter",
		ValidPrincipals: []string{"user:certwriter", "repo:open:write", "repo:open/inner:write"},
	})
	get := func(path, authorization string) answer {
		return f.do(t, oracleRequest{http.MethodGet, "%s", "", ""}, path, authorization)
	}
	goImport := `content="localhost:23232/open git http://localhost:23232/open.git"`

	for _, tt := range []struct {
		name     string
		audience []string
		path     string
		found    bool
	}{
		{"token for the repository selected", []string{"open"}, "/open/pkg", true},
		{"token for the parent of a private repository", []string{"open"}, "/open/inner/pkg", true},
		{"token for another repository", []string{"elsewhere"}, "/open/pkg", false},
		{"token for the path only", []string{"open/inner/pkg"}, "/open/inner/pkg", false},
		{"token for the private repository", []string{"open/inner"}, "/open/inner/pkg", false},
		{"token for no repository", nil, "/open/pkg", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := get(tt.path+"?go-get=1", mintJWT(f.ctx, t, cert, tt.audience...))
			if tt.found {
				if a.code != http.StatusOK || !strings.Contains(a.body, goImport) {
					t.Errorf("status %d, body %q; want the go-import of open", a.code, a.body)
				}
				return
			}
			if a.code != http.StatusNotFound || strings.Contains(a.body, "go-import") {
				t.Errorf("status %d, body %q; want not found", a.code, a.body)
			}
		})
	}
}

package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/charmbracelet/keygen"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/git"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"golang.org/x/crypto/ssh"
)

func TestLFSRepositoryAccessUsesStoredName(t *testing.T) {
	ctx, be, _ := newLFSTestContext(t)
	cfg := config.FromContext(ctx)
	cfg.SSH.KeyPath = filepath.Join(t.TempDir(), "host-key")
	keys, err := keygen.New(cfg.SSH.KeyPath, keygen.WithKeyType(keygen.Ed25519), keygen.WithWrite())
	if err != nil {
		t.Fatal(err)
	}
	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{PublicKeys: []ssh.PublicKey{keys.PublicKey()}})
	if err != nil {
		t.Fatal(err)
	}
	restricted, err := be.CreateUser(ctx, "restricted", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := be.CreateRepository(ctx, "shared", owner, proto.RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := be.AddCollaborator(proto.WithUserContext(ctx, owner), repo.Name(), restricted.Username(), access.NoAccess); err != nil {
		t.Fatal(err)
	}
	if err := be.SetAllowKeyless(ctx, false); err != nil {
		t.Fatal(err)
	}
	cert := certauth.NewIdentity(&ssh.Certificate{ValidPrincipals: []string{"user:owner", "repo:shared:read"}})
	router := lfsTestRouter(ctx)
	for _, actor := range []struct {
		name string
		user proto.User
		want int
	}{
		{"owner account", owner, http.StatusOK},
		{"restricted account", restricted, http.StatusForbidden},
		{"SSH certificate identity", cert, http.StatusUnauthorized},
	} {
		t.Run(actor.name, func(t *testing.T) {
			// HTTP bearer credentials are scoped to a repository and a stored
			// account. An SSH certificate identity is not a stored account.
			tokenCtx := proto.WithUserContext(proto.WithRepositoryContext(ctx, repo), actor.user)
			var buf bytes.Buffer
			if err := git.LFSAuthenticate(tokenCtx, git.ServiceCommand{
				Args:   []string{repo.Name(), lfs.OperationDownload},
				Stdout: &buf,
			}); err != nil {
				t.Fatal(err)
			}
			var auth lfs.AuthenticateResponse
			if err := json.NewDecoder(&buf).Decode(&auth); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"shared", "shared/.git/.git", "shared.git.git.git"} {
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/"+name+"/info/lfs/locks", nil)
				req.Header.Set("Authorization", auth.Header["Authorization"])
				req.Header.Set("Accept", lfs.MediaType)
				resp := httptest.NewRecorder()
				router.ServeHTTP(resp, req)
				if resp.Code != actor.want {
					t.Errorf("%s: status = %d, want %d", name, resp.Code, actor.want)
				}
			}
		})
	}
}

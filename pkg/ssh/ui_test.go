package ssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/log/v2"
	"charm.land/ssh"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/ui/common"
	"github.com/wyrd-company/gelato/pkg/ui/components/tabs"
	"github.com/wyrd-company/gelato/pkg/ui/pages/repo"
	gossh "golang.org/x/crypto/ssh"
)

// uiTest is a backend with a private repository "secret" and a public one
// "open", both owned by "owner".
type uiTest struct {
	ctx      context.Context
	cfg      *config.Config
	be       *backend.Backend
	ownerCtx context.Context
}

func newUITest(t *testing.T) *uiTest {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx := config.WithContext(context.Background(), cfg)
	ctx = log.WithContext(ctx, log.New(io.Discard))
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	ctx = db.WithContext(ctx, dbx)
	ds := database.New(ctx, dbx)
	ctx = store.WithContext(ctx, ds)
	be := backend.New(ctx, cfg, dbx, ds)
	ctx = backend.WithContext(ctx, be)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ownerCtx := proto.WithUserContext(ctx, owner)
	for name, private := range map[string]bool{"secret": true, "open": false} {
		if _, err := be.CreateRepository(ownerCtx, name, owner, proto.RepositoryOptions{Private: private}); err != nil {
			t.Fatal(err)
		}
	}
	return &uiTest{ctx: ctx, cfg: cfg, be: be, ownerCtx: ownerCtx}
}

// sessionCtx returns the context of a session with a new key, signed in as
// user when it is not nil.
func (u *uiTest) sessionCtx(t *testing.T, user func(pk gossh.PublicKey) proto.User) context.Context {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := gossh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(u.ctx, ssh.ContextKeyPublicKey, pk) //nolint:staticcheck
	if user != nil {
		ctx = proto.WithUserContext(ctx, user(pk))
	}
	return ctx
}

// newUI starts the UI of a session in ctx.
func (u *uiTest) newUI(ctx context.Context) *UI {
	c := common.NewCommon(ctx, 80, 40)
	c.SetValue(common.ConfigKey, u.cfg)
	ui := NewUI(c, "")
	ui.Init()
	return ui
}

// runCmd runs cmd, and the commands of a batch it returns, and returns the
// messages they give within a second each.
func runCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(time.Second):
		return nil
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		var msgs []tea.Msg
		for _, c := range batch {
			msgs = append(msgs, runCmd(c)...)
		}
		return msgs
	}
	return []tea.Msg{msg}
}

func isMissingRepo(msg tea.Msg) bool {
	err, ok := msg.(common.ErrorMsg)
	return ok && errors.Is(err, common.ErrMissingRepo)
}

// A session that has a repository open loses it as soon as the caller can no
// longer read it: the next tab load or page that reads it, and the next open
// from the list or by name, answer as for a repository that does not exist.
func TestUIChecksAccessWhileSessionIsOpen(t *testing.T) {
	for _, tt := range []struct {
		name string
		repo string
		// user signs the session in; nil leaves it anonymous.
		user func(*testing.T, *uiTest) func(gossh.PublicKey) proto.User
		// revoke takes the caller's read access away.
		revoke func(*testing.T, *uiTest)
	}{
		{
			name: "collaborator removed",
			repo: "secret",
			user: func(t *testing.T, u *uiTest) func(gossh.PublicKey) proto.User {
				return func(pk gossh.PublicKey) proto.User {
					user, err := u.be.CreateUser(u.ctx, "reader", proto.UserOptions{PublicKeys: []gossh.PublicKey{pk}})
					if err != nil {
						t.Fatal(err)
					}
					if err := u.be.AddCollaborator(u.ownerCtx, "secret", "reader", access.ReadOnlyAccess); err != nil {
						t.Fatal(err)
					}
					return user
				}
			},
			revoke: func(t *testing.T, u *uiTest) {
				if err := u.be.RemoveCollaborator(u.ownerCtx, "secret", "reader"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "public repository made private, anonymous caller",
			repo: "open",
			revoke: func(t *testing.T, u *uiTest) {
				if err := u.be.SetPrivate(u.ownerCtx, "open", true); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := newUITest(t)
			var user func(gossh.PublicKey) proto.User
			if tt.user != nil {
				user = tt.user(t, u)
			}
			ui := u.newUI(u.sessionCtx(t, user))

			// Open the repository from the list, as selecting it does.
			msg := ui.setRepoCmd(tt.repo)()
			opened, ok := msg.(repo.RepoMsg)
			if !ok {
				t.Fatalf("open %s: got %T %v, want the repository", tt.repo, msg, msg)
			}
			ui.Update(msg)
			if ui.activePage != repoPage {
				t.Fatalf("active page = %d, want the repository page", ui.activePage)
			}
			if _, err := opened.Open(); err != nil {
				t.Fatalf("reading the open repository: %v", err)
			}
			_, cmd := ui.Update(tabs.ActiveTabMsg(1))
			for _, msg := range runCmd(cmd) {
				if isMissingRepo(msg) {
					t.Fatal("switching tab with access: repository reported missing")
				}
			}

			tt.revoke(t, u)

			// Pages load their content through the repository's Open.
			if _, err := opened.Open(); !errors.Is(err, common.ErrMissingRepo) {
				t.Errorf("reading the open repository after access was removed: %v, want %v", err, common.ErrMissingRepo)
			}

			// Switching tab checks again.
			_, cmd = ui.Update(tabs.ActiveTabMsg(2))
			missing := false
			for _, msg := range runCmd(cmd) {
				missing = missing || isMissingRepo(msg)
			}
			if !missing {
				t.Error("switching tab after access was removed: repository not reported missing")
			}

			// Opening it again, from the list or by name, answers as for
			// a repository that does not exist.
			for _, name := range []string{tt.repo, "ghost"} {
				if msg := ui.setRepoCmd(name)(); !isMissingRepo(msg) {
					t.Errorf("open %s from the list: got %T %v, want %v", name, msg, msg, common.ErrMissingRepo)
				}
				if msg := ui.initialRepoCmd(name)(); msg != nil {
					t.Errorf("open %s by name: got %T %v, want nothing", name, msg, msg)
				}
			}

			// Going back from the error shows the list, not the repository.
			ui.Update(common.ErrorMsg(common.ErrMissingRepo))
			if ui.activePage != selectionPage {
				t.Errorf("active page after the error = %d, want the list", ui.activePage)
			}
		})
	}
}

// A caller who cannot read a repository cannot open it in the UI, and gets
// the answer for a repository that does not exist.
func TestUIAnswersPrivateAsMissing(t *testing.T) {
	u := newUITest(t)
	for _, tt := range []struct {
		name string
		user func(pk gossh.PublicKey) proto.User
	}{
		{"anonymous", nil},
		{"signed-in user", func(pk gossh.PublicKey) proto.User {
			user, err := u.be.CreateUser(u.ctx, "stranger", proto.UserOptions{PublicKeys: []gossh.PublicKey{pk}})
			if err != nil {
				t.Fatal(err)
			}
			return user
		}},
		{"certificate without principals", func(gossh.PublicKey) proto.User {
			return certauth.NewIdentity(&gossh.Certificate{CertType: gossh.UserCert, KeyId: "cert", ValidPrincipals: []string{"user:cert"}})
		}},
		{"certificate for another repository", func(gossh.PublicKey) proto.User {
			return certauth.NewIdentity(&gossh.Certificate{CertType: gossh.UserCert, KeyId: "cert", ValidPrincipals: []string{"user:cert", "repo:open:read"}})
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ui := u.newUI(u.sessionCtx(t, tt.user))
			for _, name := range []string{"secret", "ghost"} {
				if msg := ui.setRepoCmd(name)(); !isMissingRepo(msg) {
					t.Errorf("open %s from the list: got %T %v, want %v", name, msg, msg, common.ErrMissingRepo)
				}
				if msg := ui.initialRepoCmd(name)(); msg != nil {
					t.Errorf("open %s by name: got %T %v, want nothing", name, msg, msg)
				}
			}
		})
	}
}

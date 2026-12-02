package backend

import (
	"context"
	"fmt"
	"sync"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/store"
)

// Backend is the Gelato backend that handles users, repositories, and
// server settings management and operations.
type Backend struct {
	ctx    context.Context
	cfg    *config.Config
	db     *db.DB
	store  store.Store
	logger *log.Logger

	// importGate reports why imports, mirror syncs and remote pushes are
	// off, or "" when they may run. It checks the git version on first use,
	// so nothing has to happen in a particular order at startup.
	importGate func() string
}

// New returns a new Gelato backend.
func New(ctx context.Context, cfg *config.Config, db *db.DB, st store.Store) *Backend {
	logger := log.FromContext(ctx).WithPrefix("backend")
	b := &Backend{
		ctx:    ctx,
		cfg:    cfg,
		db:     db,
		store:  st,
		logger: logger,
	}

	b.importGate = sync.OnceValue(b.checkGitVersion)

	return b
}

// ImportsDisabledReason returns why imports, mirror syncs and remote pushes
// are off, or "" when they may run. The reason is for the server log; users
// get proto.ErrImportsDisabled.
func (d *Backend) ImportsDisabledReason() string {
	return d.importGate()
}

// minRemoteGitVersion is the oldest git that honours the settings the remote
// checks depend on: http.curloptResolve (git 2.37), which pins a checked
// address, and http.followRedirects through GIT_CONFIG_* (git 2.31). Older
// git ignores them without an error, which would leave the checks without
// effect.
var minRemoteGitVersion = git.Version{Major: 2, Minor: 37}

// binVersion reads the installed git version. Tests replace it.
var binVersion = git.BinVersion

// checkGitVersion returns why git commands that reach remotes must not run,
// or "" when the installed git is new enough. A version that cannot be read
// keeps them off too.
func (d *Backend) checkGitVersion() string {
	v, err := binVersion()
	if err != nil {
		return fmt.Sprintf("cannot determine git version: %v", err)
	}
	if v.Less(minRemoteGitVersion) {
		return fmt.Sprintf("git %s is older than %s, which imports, mirror syncs and remote pushes need", v, minRemoteGitVersion)
	}
	return ""
}

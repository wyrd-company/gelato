package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/git"
)

// authorizeRoute is a request as authorize sees it.
type authorizeRoute struct {
	name    string
	service git.Service
	file    string
	method  string
}

var authorizeRoutes = []authorizeRoute{
	{"fetch advertisement", git.UploadPackService, "info/refs", http.MethodGet},
	{"fetch", git.UploadPackService, "git-upload-pack", http.MethodPost},
	{"archive", git.UploadArchiveService, "git-upload-archive", http.MethodPost},
	{"push advertisement", git.ReceivePackService, "info/refs", http.MethodGet},
	{"push", git.ReceivePackService, "git-receive-pack", http.MethodPost},
	{"dumb advertisement", "", "info/refs", http.MethodGet},
	{"dumb file", "", "HEAD", http.MethodGet},
	{"dumb pack list", "", "objects/info/packs", http.MethodGet},
	{"lfs batch", "", "info/lfs/objects/batch", http.MethodPost},
	{"lfs download", "", "info/lfs/objects/basic/00", http.MethodGet},
	{"lfs upload", "", "info/lfs/objects/basic/00", http.MethodPut},
	{"lfs verify", "", "info/lfs/objects/basic/verify", http.MethodPost},
	{"lfs lock", "", "info/lfs/locks", http.MethodPost},
	{"lfs locks", "", "info/lfs/locks", http.MethodGet},
	{"lfs verify locks", "", "info/lfs/locks/verify", http.MethodPost},
	{"lfs unlock", "", "info/lfs/locks/1/unlock", http.MethodPost},
}

func isPush(rt authorizeRoute) bool {
	return rt.service == git.ReceivePackService && isPushEndpoint(rt.file)
}

// A caller who cannot read a repository gets the same verdict whether it is
// private (no access) or missing (whatever level the caller has for a name
// that does not exist), on every route. The one difference is a push to a
// missing name by a caller who may write, which creates it.
func TestAuthorizeAnswersPrivateAsMissing(t *testing.T) {
	for _, c := range []struct {
		name     string
		badCreds bool
		// missing is the caller's level for a name that does not exist.
		missing access.AccessLevel
	}{
		{"anonymous, anonymous access no-access", false, access.NoAccess},
		{"anonymous, anonymous access read-only", false, access.ReadOnlyAccess},
		{"anonymous, anonymous access read-write", false, access.ReadWriteAccess},
		{"anonymous, anonymous access admin", false, access.AdminAccess},
		{"signed in", false, access.ReadWriteAccess},
		{"certificate without principal", false, access.NoAccess},
		{"bad credentials", true, access.ReadOnlyAccess},
		{"bad credentials, anonymous access read-write", true, access.ReadWriteAccess},
	} {
		for _, rt := range authorizeRoutes {
			private := authorize(rt.service, rt.file, rt.method, false, access.NoAccess, c.badCreds)
			missing := authorize(rt.service, rt.file, rt.method, false, c.missing, c.badCreds)

			want := denyUnreadable
			if c.badCreds {
				want = denyCredentials
			}
			if private != want {
				t.Errorf("%s, %s: private: got %v, want %v", c.name, rt.name, private, want)
			}

			if isPush(rt) && !c.badCreds && c.missing >= access.ReadWriteAccess {
				if missing != createThenServe {
					t.Errorf("%s, %s: missing: got %v, want %v", c.name, rt.name, missing, createThenServe)
				}
				continue
			}
			if missing != private {
				t.Errorf("%s, %s: missing: got %v, private: %v; want the same", c.name, rt.name, missing, private)
			}
		}
	}
}

// Callers who may read the repository are served, or told they may not
// write to it.
func TestAuthorizeReadersAndWriters(t *testing.T) {
	for _, level := range []access.AccessLevel{access.ReadOnlyAccess, access.ReadWriteAccess, access.AdminAccess} {
		for _, rt := range authorizeRoutes {
			needsWrite := rt.service == git.ReceivePackService ||
				strings.HasPrefix(rt.file, "info/lfs") && lfsNeedsWrite(rt.file, rt.method)
			want := serve
			if needsWrite && level < access.ReadWriteAccess {
				want = denyWrite
			}
			if got := authorize(rt.service, rt.file, rt.method, true, level, false); got != want {
				t.Errorf("%s, %s: got %v, want %v", level, rt.name, got, want)
			}
			if got := authorize(rt.service, rt.file, rt.method, true, level, true); got != denyCredentials {
				t.Errorf("%s, %s, bad credentials: got %v, want %v", level, rt.name, got, denyCredentials)
			}
		}
	}
}

// Only the push advertisement and the push itself create a missing
// repository; a push service named on any other route does not.
func TestAuthorizeCreatesOnlyFromPushEndpoints(t *testing.T) {
	for _, file := range []string{
		"HEAD", "objects/info/packs", "objects/info/alternates",
		"objects/pack/pack-0000000000000000000000000000000000000000.pack",
		"info/lfs/objects/batch", "info/lfs/locks",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if got := authorize(git.ReceivePackService, file, method, false, access.AdminAccess, false); got == createThenServe {
				t.Errorf("push service on %s %s: got %v", method, file, got)
			}
		}
	}
	for _, file := range []string{"info/refs", "git-receive-pack"} {
		if got := authorize(git.ReceivePackService, file, http.MethodGet, false, access.ReadWriteAccess, false); got != createThenServe {
			t.Errorf("push to %s: got %v, want %v", file, got, createThenServe)
		}
		if got := authorize(git.ReceivePackService, file, http.MethodGet, false, access.ReadOnlyAccess, false); got != denyUnreadable {
			t.Errorf("push to %s without write access: got %v, want %v", file, got, denyUnreadable)
		}
	}
}

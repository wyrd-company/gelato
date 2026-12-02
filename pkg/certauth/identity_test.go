package certauth

import (
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"golang.org/x/crypto/ssh"
)

func TestIdentityMapsAdminPrincipal(t *testing.T) {
	for _, principal := range []string{"admin", "role:admin", "TEAM:ADMIN", "access-level:admin", "ACCESS-LEVEL:ADMIN-ACCESS"} {
		t.Run(principal, func(t *testing.T) {
			identity := NewIdentity(&ssh.Certificate{
				KeyId:           "key-id",
				ValidPrincipals: []string{"user:alice", "repo:private/repo:none", principal},
			})

			if got := identity.Username(); got != "alice" {
				t.Fatalf("Username() = %q, want alice", got)
			}
			if !identity.IsAdmin() {
				t.Fatal("IsAdmin() = false, want true")
			}
			if got := identity.AccessLevel("private/repo"); got != access.AdminAccess {
				t.Fatalf("AccessLevel() = %s, want %s", got, access.AdminAccess)
			}
		})
	}
}

func TestIdentityMapsAccessPrincipals(t *testing.T) {
	identity := NewIdentity(&ssh.Certificate{
		KeyId: "key-id",
		ValidPrincipals: []string{
			"user:bob",
			"access-level:read",
			"repo:platform/api:write",
		},
	})

	if got := identity.AccessLevel("other/repo"); got != access.ReadOnlyAccess {
		t.Fatalf("AccessLevel(other/repo) = %s, want %s", got, access.ReadOnlyAccess)
	}
	if got := identity.AccessLevel("platform/api"); got != access.ReadWriteAccess {
		t.Fatalf("AccessLevel(platform/api) = %s, want %s", got, access.ReadWriteAccess)
	}
}

// A repository grant names one repository by its stored name, letter case
// included; the prefix and the level may be written in any case. A "none"
// principal also takes access away from the names that differ from it only
// in case.
func TestIdentityRepositoryGrantMatchesTheExactName(t *testing.T) {
	for _, tt := range []struct {
		principal string
		repo      string
		want      access.AccessLevel
	}{
		{"repo:platform/api:write", "platform/api", access.ReadWriteAccess},
		{"REPO:platform/api:WRITE", "platform/api", access.ReadWriteAccess},
		{"repo:platform/api:write", "Platform/API", access.NoAccess},
		{"repo:Platform/API:write", "platform/api", access.NoAccess},
		{"repo:PLATFORM/API:admin", "platform/api", access.NoAccess},
	} {
		identity := NewIdentity(&ssh.Certificate{KeyId: "key-id", ValidPrincipals: []string{"user:bob", tt.principal}})
		if got := identity.AccessLevel(tt.repo); got != tt.want {
			t.Errorf("%s: AccessLevel(%s) = %s, want %s", tt.principal, tt.repo, got, tt.want)
		}
	}

	identity := NewIdentity(&ssh.Certificate{KeyId: "key-id", ValidPrincipals: []string{"user:bob", "access-level:write", "repo:Platform/API:none"}})
	for _, repo := range []string{"Platform/API", "platform/api"} {
		if got := identity.AccessLevel(repo); got != access.NoAccess {
			t.Errorf("none: AccessLevel(%s) = %s, want %s", repo, got, access.NoAccess)
		}
	}
	if got := identity.AccessLevel("platform/other"); got != access.ReadWriteAccess {
		t.Errorf("none: AccessLevel(platform/other) = %s, want %s", got, access.ReadWriteAccess)
	}
}

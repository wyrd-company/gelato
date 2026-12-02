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

// A "none" principal keeps its matching rules: the principal and the name
// are lowercased, then another spelling of the name is cleaned up, so a
// mixed-case .git suffix still matches; Unicode case folding plays no part,
// so a different letter that folds to the same one does not.
func TestIdentityNonePrincipalMatchingRules(t *testing.T) {
	for _, tt := range []struct {
		principal, repo string
		want            bool
	}{
		{"repo:Team/Docs:none", "team/docs", true},
		{"repo:Team/Docs.GIT:none", "Team/Docs", true},
		{"REPO: /Team//Docs.Git/ :NO-ACCESS", "team/docs", true},
		{"repo:team/docs/.GIT:none", "Team/Docs", true},
		{"repo:team/ſervice:none", "team/service", false},
		{"repo:team/docs.git.git:none", "team/docs", false},
		{"repo:team/other:none", "team/docs", false},
	} {
		level, ok := repoAccessPrincipal(tt.principal, tt.repo)
		if ok != tt.want || level != access.NoAccess {
			t.Errorf("repoAccessPrincipal(%q, %q) = %s, %t; want no-access, %t", tt.principal, tt.repo, level, ok, tt.want)
		}
	}

	// Grants are matched exactly, whatever the case of the prefix and level.
	for _, tt := range []struct {
		principal, repo string
		want            bool
	}{
		{"REPO:Team/Docs:WRITE", "Team/Docs", true},
		{"repo:Team/Docs:write", "team/docs", false},
		{"repo:Team/Docs.git:write", "Team/Docs", false},
		{"repo: Team/Docs:write", "Team/Docs", false},
	} {
		if level, ok := repoAccessPrincipal(tt.principal, tt.repo); ok != tt.want || (ok && level != access.ReadWriteAccess) {
			t.Errorf("repoAccessPrincipal(%q, %q) = %s, %t; want read-write, %t", tt.principal, tt.repo, level, ok, tt.want)
		}
	}
}

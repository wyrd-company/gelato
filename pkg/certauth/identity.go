package certauth

import (
	"fmt"
	"hash/fnv"
	"path"
	"strings"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/utils"
	"golang.org/x/crypto/ssh"
)

const (
	principalRolePrefix        = "role:"
	principalAccessLevelPrefix = "access-level:"
	principalRepoPrefix        = "repo:"
	principalTeamPrefix        = "team:"
)

// Identity is a synthetic Gelato user derived from a verified SSH certificate.
type Identity struct {
	cert       *ssh.Certificate
	username   string
	admin      bool
	principals []string
}

func NewIdentity(cert *ssh.Certificate) *Identity {
	principals := append([]string{}, cert.ValidPrincipals...)
	username := usernameFromCertificate(cert)
	return &Identity{
		cert:       cert,
		username:   username,
		admin:      hasAdminPrincipal(principals),
		principals: principals,
	}
}

func (i *Identity) ID() int64 {
	// Negative IDs cannot accidentally match unowned repositories, whose
	// owner ID is 0 in the upstream data model.
	h := fnv.New64a()
	_, _ = h.Write([]byte(i.username))
	return -int64(h.Sum64()&((1<<63)-1)) - 1
}

func (i *Identity) Username() string {
	return i.username
}

func (i *Identity) IsAdmin() bool {
	return i.admin
}

func (i *Identity) PublicKeys() []ssh.PublicKey {
	if i == nil || i.cert == nil || i.cert.Key == nil {
		return nil
	}
	return []ssh.PublicKey{i.cert.Key}
}

func (i *Identity) Password() string {
	return ""
}

func (i *Identity) Certificate() *ssh.Certificate {
	return i.cert
}

func (i *Identity) Principals() []string {
	return append([]string{}, i.principals...)
}

func AccessLevelForUser(user interface{}, repo string) (access.AccessLevel, bool) {
	identity, ok := user.(*Identity)
	if !ok || identity == nil {
		return access.NoAccess, false
	}
	return identity.AccessLevel(repo), true
}

// AccessLevel returns the certificate's access for the resolved repository
// name, the name the repository is stored under.
func (i *Identity) AccessLevel(repo string) access.AccessLevel {
	if i == nil {
		return access.NoAccess
	}
	if i.admin {
		return access.AdminAccess
	}

	globalLevel := access.NoAccess
	repoLevel := access.NoAccess
	hasRepoNone := false
	for _, principal := range i.principals {
		if level, ok := globalAccessPrincipal(principal); ok {
			globalLevel = max(globalLevel, level)
		}
		if level, ok := repoAccessPrincipal(principal, repo); ok {
			repoLevel = max(repoLevel, level)
			hasRepoNone = hasRepoNone || level == access.NoAccess
		}
	}
	if hasRepoNone {
		return repoLevel
	}
	return max(globalLevel, repoLevel)
}

func usernameFromCertificate(cert *ssh.Certificate) string {
	for _, principal := range cert.ValidPrincipals {
		for _, prefix := range []string{"user:", "username:", "email:"} {
			if value, ok := strings.CutPrefix(principal, prefix); ok && value != "" {
				return strings.ToLower(sanitizeUsername(value))
			}
		}
	}
	if cert.KeyId != "" {
		return strings.ToLower(sanitizeUsername(cert.KeyId))
	}
	return "cert-" + strings.TrimPrefix(ssh.FingerprintSHA256(cert.Key), "SHA256:")
}

func sanitizeUsername(value string) string {
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	if b.Len() == 0 {
		return "cert-user"
	}
	return b.String()
}

func hasAdminPrincipal(principals []string) bool {
	for _, principal := range principals {
		normalized := strings.ToLower(strings.TrimSpace(principal))
		if normalized == "admin" || normalized == principalRolePrefix+"admin" || normalized == principalTeamPrefix+"admin" {
			return true
		}
		if parsed, ok := globalAccessPrincipal(normalized); ok && parsed >= access.AdminAccess {
			return true
		}
	}
	return false
}

func globalAccessPrincipal(principal string) (access.AccessLevel, bool) {
	normalized := strings.ToLower(strings.TrimSpace(principal))
	value, ok := strings.CutPrefix(normalized, principalAccessLevelPrefix)
	if !ok {
		return access.NoAccess, false
	}
	return parsePrincipalAccess(value)
}

// repoAccessPrincipal returns the level a repo:<name>:<level> principal
// gives for the repository stored as repo, and whether it applies to it. The
// prefix and the level are matched ignoring case. A grant applies only to the
// repository whose stored name is exactly <name>, letter case included, since
// repository names that differ only in case name different repositories. A
// "none" principal also applies when <name> is another spelling of the
// repository's name, or differs from it only in letter case: it can only take
// access away.
func repoAccessPrincipal(principal, repo string) (access.AccessLevel, bool) {
	trimmed := strings.TrimSpace(principal)
	if len(trimmed) < len(principalRepoPrefix) || !strings.EqualFold(trimmed[:len(principalRepoPrefix)], principalRepoPrefix) {
		return access.NoAccess, false
	}

	repoName, level, ok := strings.Cut(trimmed[len(principalRepoPrefix):], ":")
	if !ok {
		return access.NoAccess, false
	}
	parsed, ok := parsePrincipalAccess(level)
	if !ok || repoName == repo {
		return parsed, ok
	}
	if parsed == access.NoAccess {
		cleaned := path.Clean("/" + utils.SanitizeRepo(strings.TrimSpace(repoName)))
		return parsed, strings.EqualFold(cleaned[1:], repo)
	}
	return access.NoAccess, false
}

func parsePrincipalAccess(value string) (access.AccessLevel, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "admin", "admin-access":
		return access.AdminAccess, true
	case "write", "read-write", "rw":
		return access.ReadWriteAccess, true
	case "read", "read-only", "ro":
		return access.ReadOnlyAccess, true
	case "none", "no-access":
		return access.NoAccess, true
	default:
		return access.NoAccess, false
	}
}

func PrincipalSummary(principals []string) string {
	return fmt.Sprintf("[%s]", strings.Join(principals, " "))
}

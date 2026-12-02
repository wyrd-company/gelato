package utils

import (
	"fmt"
	"path"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// SanitizeRepo returns a sanitized version of the given repository name: the
// form a request names a repository in, with ANSI escape codes removed, the
// path cleaned, no leading slash and one trailing ".git" removed. A
// repository is stored under a name it leaves unchanged (see ValidateRepo),
// so a request whose sanitized name it would change again names none.
func SanitizeRepo(repo string) string {
	repo = Sanitize(repo)
	// We need to use an absolute path for the path to be cleaned correctly.
	repo = strings.TrimPrefix(repo, "/")
	repo = "/" + repo

	// We're using path instead of filepath here because this is not OS dependent
	// looking at you Windows
	repo = path.Clean(repo)
	repo = strings.TrimSuffix(repo, ".git")
	return repo[1:]
}

// ResolveRepo returns the name a request names a repository by, cleaned up
// once with SanitizeRepo, and whether that is the name's final form, which a
// further cleanup leaves unchanged. A name whose cleanup does not settle in
// one step, such as "api.git.git", names no repository. Clean a request's
// name once, where the request enters, and look the result up exactly: a
// second cleanup would let such a name through.
func ResolveRepo(repo string) (string, bool) {
	name := SanitizeRepo(repo)
	return name, SanitizeRepo(name) == name
}

// Sanitize strips ANSI escape codes from the given string.
func Sanitize(s string) string {
	return ansi.Strip(s)
}

// ValidateUsername returns an error if any of the given usernames are invalid.
func ValidateUsername(username string) error {
	if username == "" {
		return fmt.Errorf("username cannot be empty")
	}

	if !unicode.IsLetter(rune(username[0])) {
		return fmt.Errorf("username must start with a letter")
	}

	for _, r := range username {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' {
			return fmt.Errorf("username can only contain letters, numbers, and hyphens")
		}
	}

	return nil
}

// ValidateRepo returns an error if the given repository name cannot name a
// new repository. SanitizeRepo must leave the name unchanged, so it is the
// one form every request for the repository reduces to, and no segment may
// end in ".git", in any letter case: every repository's directory ends in
// ".git", so such a name would place the repository inside another one's
// directory, or reach another repository's on a file system that ignores
// letter case.
func ValidateRepo(repo string) error {
	if repo == "" {
		return fmt.Errorf("repo cannot be empty")
	}

	for _, r := range repo {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.' && r != '/' {
			return fmt.Errorf("repo can only contain letters, numbers, hyphens, underscores, periods, and slashes")
		}
	}

	if SanitizeRepo(repo) != repo {
		return fmt.Errorf("repo cannot have empty, '.' or '..' path segments, a slash at either end, or a .git suffix")
	}

	for _, segment := range strings.Split(repo, "/") {
		if strings.HasSuffix(strings.ToLower(segment), ".git") {
			return fmt.Errorf("repo path segments cannot end in .git")
		}
	}

	return nil
}

package utils

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func TestValidateRepo(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		for _, repo := range []string{
			"lower",
			"Upper",
			"with-dash",
			"with/slash",
			"withnumb3r5",
			"with.dot",
			"with_underline",
			"a/b/c",
			"foo.github/bar",
			"gitfoo/bar.gitx",
			"git",
			"a/git",
			"dots..inside",
			"manual.GIT",
			"handbook.Git",
			"team/api.gIT",
			"api.git.GIT",
		} {
			t.Run(repo, func(t *testing.T) {
				if err := ValidateRepo(repo); err != nil {
					t.Errorf("expected no error, got %v", err)
				}
			})
		}
	})
	t.Run("invalid", func(t *testing.T) {
		for _, repo := range []string{
			"with$",
			"with@",
			"with!",
			"",
			".",
			"..",
			".git",
			"..git",
			"nested.git/refs/heads/x",
			"A.GIT/b",
			"victim.git/hooks",
			"team/victim.Git/x",
			"foo/.git",
			"foo/..git",
			"foo/../bar",
			"foo/./bar",
			"foo//bar",
			"/leading",
			"trailing/",
			"suffix.git",
			"suffix.GIT/x",
			"double.git.git",
			"double.GIT.git",
			"a/b/..",
		} {
			t.Run(repo, func(t *testing.T) {
				if err := ValidateRepo(repo); err == nil {
					t.Error("expected an error, got nil")
				}
			})
		}
	})
}

func TestSanitizeRepo(t *testing.T) {
	cases := []struct {
		in, out string
	}{
		{"lower", "lower"},
		{"Upper", "Upper"},
		{"with/slash", "with/slash"},
		{"with.dot", "with.dot"},
		{"/with_forward_slash", "with_forward_slash"},
		{"withgitsuffix.git", "withgitsuffix"},
	}
	for _, c := range cases {
		t.Run(c.in, func(t *testing.T) {
			if got := SanitizeRepo(c.in); got != c.out {
				t.Errorf("expected %q, got %q", c.out, got)
			}
		})
	}
}

// A name a repository can be created under is the one form every request
// for it reduces to: SanitizeRepo leaves it unchanged, so cleaning it up
// again, as each layer a request passes through does, still gives it. A name
// that cleans up to another valid name is refused, and only the last segment
// can end in .git, and then not in lowercase. The names are built from the
// pieces that path cleaning, the .git suffix and escape codes act on.
func TestValidRepoNamesAreStable(t *testing.T) {
	pieces := []string{"a", "B", "/", "//", ".", "..", ".git", ".GIT", "git", "\x1b[31m", "\x1b[0m", "-", "_"}
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec
	for range 50000 {
		var b strings.Builder
		for range 1 + rng.IntN(10) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		in := b.String()
		if ValidateRepo(in) != nil {
			continue
		}
		if got := SanitizeRepo(in); got != in {
			t.Fatalf("ValidateRepo accepts %q, which SanitizeRepo changes to %q", in, got)
		}
		segments := strings.Split(in, "/")
		for i, segment := range segments {
			last := i == len(segments)-1
			if (!last && strings.HasSuffix(strings.ToLower(segment), ".git")) || strings.HasSuffix(segment, ".git") ||
				segment == "" || segment == "." || segment == ".." {
				t.Fatalf("ValidateRepo accepts %q, with the segment %q", in, segment)
			}
		}
	}
}

func TestResolveRepo(t *testing.T) {
	for _, tt := range []struct {
		in, out string
		ok      bool
	}{
		{"api", "api", true},
		{"api.git", "api", true},
		{"/team/api.git", "team/api", true},
		{"team/api/", "team/api", true},
		{"api.git.git", "api.git", false},
		{"api/.git/.git", "api/.git/", false},
		{"api.git.git.git", "api.git.git", false},
		{"..git", ".", false},
		{"", "", true},
	} {
		if got, ok := ResolveRepo(tt.in); got != tt.out || ok != tt.ok {
			t.Errorf("ResolveRepo(%q) = %q, %t; want %q, %t", tt.in, got, ok, tt.out, tt.ok)
		}
	}
}

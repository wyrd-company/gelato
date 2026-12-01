package backend

import (
	"slices"
	"testing"
)

// TestSourcesOf checks how a mirror sync maps a local ref back to the remote
// refs a remote's fetch refspecs write it from, which decides what it
// prunes: through pattern and exact refspecs with a destination, not
// through a refspec without one, and not at all when a source the ref maps
// back to is excluded by a negative refspec, as git does for --prune.
func TestSourcesOf(t *testing.T) {
	for _, tc := range []struct {
		name     string
		refspecs []string
		ref      string
		want     []string
	}{
		{"mirror", []string{"+refs/*:refs/*"}, "refs/remotes/backup/main", []string{"refs/remotes/backup/main"}},
		{"tracking", []string{"+refs/heads/*:refs/remotes/backup/*"}, "refs/remotes/backup/main", []string{"refs/heads/main"}},
		{"tracking, other namespace", []string{"+refs/heads/*:refs/remotes/backup/*"}, "refs/heads/main", nil},
		{"pattern with a suffix", []string{"refs/heads/*-x:refs/remotes/r/*-y"}, "refs/remotes/r/a-y", []string{"refs/heads/a-x"}},
		{"pattern with a suffix, no match", []string{"refs/heads/*-x:refs/remotes/r/*-y"}, "refs/remotes/r/a-z", nil},
		{"exact", []string{"refs/heads/main:refs/remotes/r/main"}, "refs/remotes/r/main", []string{"refs/heads/main"}},
		{"exact, other ref", []string{"refs/heads/main:refs/remotes/r/main"}, "refs/remotes/r/other", nil},
		{"no destination", []string{"refs/heads/*"}, "refs/heads/main", nil},
		{"two refspecs", []string{"+refs/heads/*:refs/remotes/r/*", "+refs/heads/main:refs/remotes/r/main"}, "refs/remotes/r/main", []string{"refs/heads/main", "refs/heads/main"}},
		{"excluded by a negative refspec", []string{"+refs/*:refs/*", "^refs/remotes/backup/*"}, "refs/remotes/backup/main", nil},
		{"not excluded by a negative refspec", []string{"+refs/*:refs/*", "^refs/remotes/backup/*"}, "refs/heads/main", []string{"refs/heads/main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refspecs []refspec
			for _, s := range tc.refspecs {
				refspecs = append(refspecs, parseRefspec(s))
			}
			if got := sourcesOf(tc.ref, refspecs); !slices.Equal(got, tc.want) {
				t.Errorf("sourcesOf(%q, %q) = %q, want %q", tc.ref, tc.refspecs, got, tc.want)
			}
		})
	}
}

// TestIsStaleRef checks the rule a mirror sync prunes by: a ref is removed
// when a remote's refspec writes it and none of the remotes whose refspecs
// write it has its source.
func TestIsStaleRef(t *testing.T) {
	mirror := remoteRefs{
		refspecs: []refspec{parseRefspec("+refs/*:refs/*")},
		has:      map[string]bool{"refs/heads/main": true},
	}
	tracking := remoteRefs{
		refspecs: []refspec{parseRefspec("+refs/heads/*:refs/remotes/backup/*")},
		has:      map[string]bool{"refs/heads/main": true},
	}
	for _, tc := range []struct {
		ref  string
		want bool
	}{
		{"refs/heads/main", false},
		{"refs/heads/gone", true},
		{"refs/remotes/backup/main", false},
		{"refs/remotes/backup/gone", true},
	} {
		if got := isStaleRef(tc.ref, []remoteRefs{mirror, tracking}); got != tc.want {
			t.Errorf("isStaleRef(%q) = %t, want %t", tc.ref, got, tc.want)
		}
	}
	// No remote's refspec writes the ref, so it is not the sync's to remove.
	if isStaleRef("refs/notes/commits", []remoteRefs{tracking}) {
		t.Error("isStaleRef(refs/notes/commits) with only a tracking remote = true, want false")
	}
}

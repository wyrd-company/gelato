package backend

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/wyrd-company/gelato/pkg/test"
)

// TestRefPatternsOverlap checks when two ref patterns, as refspecs write
// them, can match the same ref.
func TestRefPatternsOverlap(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"refs/*", "refs/remotes/backup/*", true},
		{"refs/remotes/origin/*", "refs/remotes/backup/*", false},
		{"refs/heads/*", "refs/tags/*", false},
		{"refs/*", "refs/tags/*", true},
		{"refs/remotes/r/*-y", "refs/remotes/r/a*", true},
		{"refs/remotes/r/*-y", "refs/remotes/r/*-z", false},
		{"refs/remotes/r/main", "refs/remotes/r/*", true},
		{"refs/remotes/r/main", "refs/remotes/s/*", false},
		{"refs/pinned/main", "refs/pinned/main", true},
		{"refs/pinned/main", "refs/pinned/other", false},
	} {
		if got := refPatternsOverlap(tc.a, tc.b); got != tc.want {
			t.Errorf("refPatternsOverlap(%q, %q) = %t, want %t", tc.a, tc.b, got, tc.want)
		}
		if got := refPatternsOverlap(tc.b, tc.a); got != tc.want {
			t.Errorf("refPatternsOverlap(%q, %q) = %t, want %t", tc.b, tc.a, got, tc.want)
		}
	}
}

// TestRemotesToPrune checks which remotes a mirror sync fetches with
// --prune, from the repository's git configuration: only those for which no
// ref their fetch could remove can be written by another of the
// repository's remotes, tags included when tag pruning is on for the remote
// and tags are fetched by another.
func TestRemotesToPrune(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config [][2]string
		want   map[string]bool
	}{
		{"one mirror remote", [][2]string{
			{"remote.origin.fetch", "+refs/*:refs/*"},
		}, map[string]bool{"origin": true}},
		{"two tracking remotes", [][2]string{
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.backup.fetch", "+refs/heads/*:refs/remotes/backup/*"},
		}, map[string]bool{"origin": true, "backup": true}},
		{"mirror remote beside a tracking remote", [][2]string{
			{"remote.origin.fetch", "+refs/*:refs/*"},
			{"remote.backup.fetch", "+refs/heads/*:refs/remotes/backup/*"},
		}, map[string]bool{"origin": false, "backup": false}},
		{"tag pruning beside a remote that fetches tags", [][2]string{
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.origin.pruneTags", "true"},
			{"remote.backup.fetch", "+refs/heads/*:refs/remotes/backup/*"},
		}, map[string]bool{"origin": false, "backup": true}},
		{"tag pruning from fetch.pruneTags", [][2]string{
			{"fetch.pruneTags", "true"},
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.backup.fetch", "+refs/heads/*:refs/remotes/backup/*"},
		}, map[string]bool{"origin": false, "backup": false}},
		{"remote setting over fetch.pruneTags", [][2]string{
			{"fetch.pruneTags", "true"},
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.backup.fetch", "+refs/heads/*:refs/remotes/backup/*"},
			{"remote.backup.pruneTags", "false"},
		}, map[string]bool{"origin": false, "backup": true}},
		{"tag pruning beside a remote that fetches no tags", [][2]string{
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.origin.pruneTags", "true"},
			{"remote.backup.fetch", "+refs/heads/*:refs/remotes/backup/*"},
			{"remote.backup.tagOpt", "--no-tags"},
		}, map[string]bool{"origin": true, "backup": true}},
		{"exact refspec under another remote's pattern", [][2]string{
			{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"remote.backup.fetch", "+refs/heads/main:refs/remotes/origin/main"},
		}, map[string]bool{"origin": false, "backup": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "repo.git")
			test.RunGit(t, filepath.Dir(repo), "init", "--bare", repo)
			var names []string
			for _, kv := range tc.config {
				test.RunGit(t, repo, "config", "--add", kv[0], kv[1])
			}
			for name := range tc.want {
				names = append(names, name)
			}
			got, err := remotesToPrune(context.Background(), repo, names, names)
			if err != nil {
				t.Fatal(err)
			}
			for name, want := range tc.want {
				if got[name] != want {
					t.Errorf("prune %s = %t, want %t", name, got[name], want)
				}
			}
		})
	}
}

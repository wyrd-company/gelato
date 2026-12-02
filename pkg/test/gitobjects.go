package test

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1" //nolint:gosec // Git object IDs are SHA-1.
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Commit commits files, a map of file names to contents at the top of the
// tree, to the bare repository at dir and points ref (such as
// "refs/heads/main") at the commit. It writes the Git objects and the ref
// directly, so that no hook runs and no Git command is needed. The commit
// has no parent, and the same files and message always give the same commit
// ID, which it returns: unlike CommitFilesToBareRepository, it lets tests
// compare output that names commits across separate repositories.
func Commit(tb testing.TB, dir, ref, message string, files map[string]string) string {
	tb.Helper()

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)

	var tree []byte
	for _, name := range names {
		tree = append(tree, []byte("100644 "+name+"\x00")...)
		tree = append(tree, writeObject(tb, dir, "blob", []byte(files[name]))...)
	}
	treeID := hex.EncodeToString(writeObject(tb, dir, "tree", tree))
	// A fixed time gives the same commit ID for the same files each time.
	when := "1767225600 +0000"
	commit := fmt.Sprintf("tree %s\nauthor test <test@example.com> %s\ncommitter test <test@example.com> %s\n\n%s\n",
		treeID, when, when, message)
	id := hex.EncodeToString(writeObject(tb, dir, "commit", []byte(commit)))
	SetRef(tb, dir, ref, id)
	return id
}

// SetRef points ref (such as "refs/tags/v1") at the object id in the bare
// repository at dir.
func SetRef(tb testing.TB, dir, ref, id string) {
	tb.Helper()

	p := filepath.Join(dir, filepath.FromSlash(ref))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(id+"\n"), 0o644); err != nil { //nolint:gosec
		tb.Fatal(err)
	}
}

// writeObject stores a loose Git object in the bare repository at dir and
// returns its ID.
func writeObject(tb testing.TB, dir, typ string, content []byte) []byte {
	tb.Helper()

	data := append([]byte(fmt.Sprintf("%s %d\x00", typ, len(content))), content...)
	sum := sha1.Sum(data) //nolint:gosec // Git object IDs are SHA-1.
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		tb.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		tb.Fatal(err)
	}
	id := hex.EncodeToString(sum[:])
	p := filepath.Join(dir, "objects", id[:2], id[2:])
	if _, err := os.Stat(p); err == nil {
		// Objects are named by their content: this one is stored.
		return sum[:]
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o444); err != nil { //nolint:gosec
		tb.Fatal(err)
	}
	return sum[:]
}

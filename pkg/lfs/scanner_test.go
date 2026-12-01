package lfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/test"
)

// TestSearchPointerBlobsStopsWhenCancelled checks that the pointer search
// returns once its context is cancelled, even while no one reads the
// pointers it still has to send.
func TestSearchPointerBlobsStopsWhenCancelled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repo.git")
	files := make(map[string]string)
	for i := range 5 {
		sum := sha256.Sum256(fmt.Appendf(nil, "object %d\n", i))
		p := Pointer{Oid: hex.EncodeToString(sum[:]), Size: 9}
		files[fmt.Sprintf("object-%d.bin", i)] = p.String()
	}
	test.CommitFilesToBareRepository(t, path, files)
	repo, err := git.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pointers := make(chan PointerBlob)
	errs := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		SearchPointerBlobs(ctx, repo, pointers, errs)
		close(done)
	}()

	// Take one pointer, then stop reading, as a caller that fails does, and
	// cancel once the search is waiting to send the next one.
	select {
	case <-pointers:
	case <-time.After(30 * time.Second):
		t.Fatal("no pointer found")
	}
	waitForPointerSend(t)
	cancel()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the pointer search did not return after its context was cancelled")
	}
}

// waitForPointerSend waits until the goroutine that sends found pointers is
// blocked, waiting for a reader.
func waitForPointerSend(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	buf := make([]byte, 1<<20)
	for time.Now().Before(deadline) {
		n := runtime.Stack(buf, true)
		for _, g := range strings.Split(string(buf[:n]), "\n\n") {
			header, _, _ := strings.Cut(g, "\n")
			if strings.Contains(g, "lfs.createPointerResultsFromCatFileBatch(") &&
				(strings.Contains(header, "[chan send") || strings.Contains(header, "[select")) {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the pointer search never waited to send a pointer")
}

package lfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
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

	// Take one pointer, then stop reading, as a caller that fails does.
	select {
	case <-pointers:
	case <-time.After(30 * time.Second):
		t.Fatal("no pointer found")
	}
	cancel()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the pointer search did not return after its context was cancelled")
	}
}

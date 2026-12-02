package lfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/test"
)

// searches numbers the pointer searches the tests start, so each can find
// its own goroutines.
var searches atomic.Int64

// TestSearchPointerBlobsStopsWhenCancelled checks that the pointer search
// returns once its context is cancelled while it waits to send a pointer
// that no one reads.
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
	pointers := make(chan PointerBlob)
	errs := make(chan error, 1)
	done := make(chan struct{})
	label := fmt.Sprintf("search-%d", searches.Add(1))
	go pprof.Do(context.Background(), pprof.Labels("pointer-search", label), func(context.Context) {
		defer close(done)
		SearchPointerBlobs(ctx, repo, pointers, errs)
	})
	// However the test ends, read what the search still sends, so it can
	// finish and leaves nothing behind for the next test.
	t.Cleanup(func() {
		cancel()
		go func() {
			for range pointers { //nolint:revive
			}
		}()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Error("the pointer search did not finish after the test")
		}
	})

	// Take one pointer, then stop reading, as a caller that fails does, and
	// cancel once this search is waiting to send the next one.
	select {
	case <-pointers:
	case <-time.After(30 * time.Second):
		t.Fatal("no pointer found")
	}
	waitForPointerSend(t, label)
	cancel()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the pointer search did not return after its context was cancelled")
	}
}

// waitForPointerSend waits until the goroutine of the pointer search
// labelled label that sends found pointers is parked at the send: in the
// goroutine profile, a stack with that label whose innermost shown frame is
// the sender and whose innermost frame is runtime.gopark.
func waitForPointerSend(t *testing.T, label string) {
	t.Helper()
	labels := fmt.Sprintf(`# labels: {"pointer-search":%q}`, label)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var dump bytes.Buffer
		if err := pprof.Lookup("goroutine").WriteTo(&dump, 1); err != nil {
			t.Fatal(err)
		}
		for _, g := range strings.Split(dump.String(), "\n\n") {
			if parkedSender(g, labels) {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the pointer search never waited to send a pointer")
}

// parkedSender reports whether the goroutine profile entry g, at debug
// level 1, has the given labels line and is the pointer sender parked.
func parkedSender(g, labels string) bool {
	lines := strings.Split(g, "\n")
	if len(lines) < 3 || lines[1] != labels {
		return false
	}
	// "1 @ 0x... 0x...": the first address is the innermost frame.
	_, pcs, ok := strings.Cut(lines[0], " @ ")
	if !ok {
		return false
	}
	first, _, _ := strings.Cut(pcs, " ")
	pc, err := strconv.ParseUint(strings.TrimPrefix(first, "0x"), 16, 64)
	if err != nil {
		return false
	}
	fn := runtime.FuncForPC(uintptr(pc) - 1)
	if fn == nil || fn.Name() != "runtime.gopark" {
		return false
	}
	// The innermost frame shown, as the profile leaves runtime frames out.
	fields := strings.Split(lines[2], "\t")
	return len(fields) >= 3 && strings.HasPrefix(fields[2], "github.com/wyrd-company/gelato/pkg/lfs.createPointerResultsFromCatFileBatch+")
}

// holdBlobReads puts a git stand-in first on PATH, for the rest of the
// test, whose cat-file --batch reads every object name it is given and then
// waits a minute without answering: the pointer search's blob reads stall
// after git has listed the objects. Other git commands run git.
func holdBlobReads(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	test.WriteGitWrapper(t, dir, `if [ "$1" = cat-file ] && [ "$2" = --batch ]; then cat >/dev/null; exec sleep 60; fi`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestSearchPointerBlobsReportsItsContextEnding checks that a pointer search
// whose context ends while git reads the blobs, before any pointer is
// found, reports the context's error rather than ending as if it had found
// every pointer.
func TestSearchPointerBlobsReportsItsContextEnding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repo.git")
	sum := sha256.Sum256([]byte("object\n"))
	test.CommitFilesToBareRepository(t, path, map[string]string{
		"object.bin": Pointer{Oid: hex.EncodeToString(sum[:]), Size: 7}.String(),
	})
	repo, err := git.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	// Without the stand-in the search finds the pointer and reports nothing.
	pointers, errs := make(chan PointerBlob, 10), make(chan error, 1)
	SearchPointerBlobs(context.Background(), repo, pointers, errs)
	if n := len(pointers); n != 1 {
		t.Fatalf("search found %d pointers, want 1", n)
	}
	if err, ok := <-errs; ok {
		t.Fatalf("search reported %v, want nothing", err)
	}

	holdBlobReads(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	pointers, errs = make(chan PointerBlob, 10), make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		SearchPointerBlobs(ctx, repo, pointers, errs)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the pointer search did not return within 30s of its deadline")
	}
	if n := len(pointers); n != 0 {
		t.Errorf("search found %d pointers while its blob reads were held, want 0", n)
	}
	err, ok := <-errs
	if !ok || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("search reported %v (reported %t), want an error wrapping %v", err, ok, context.DeadlineExceeded)
	}
}

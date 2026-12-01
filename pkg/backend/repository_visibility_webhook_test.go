package backend

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/webhook"
)

// The visibility webhook is sent each time a repository's visibility
// changes, with the new visibility, and not when it is set to the value it
// already has.
func TestVisibilityWebhookOnChangeOnly(t *testing.T) {
	s := newTestServer(t)
	repo := s.createTestRepo(t, "repo", proto.RepositoryOptions{})

	newDeliveries := s.watchVisibilityWebhook(t, repo)

	for _, step := range []struct {
		private bool
		want    []bool // the visibility sent, one entry per delivery
	}{
		{false, nil},
		{true, []bool{true}},
		{true, nil},
		{false, []bool{false}},
		{false, nil},
	} {
		if err := s.be.SetPrivate(s.ctx, "repo", step.private); err != nil {
			t.Fatal(err)
		}
		if got := newDeliveries(); !slices.Equal(got, step.want) {
			t.Errorf("setting private=%t sent %v, want %v", step.private, got, step.want)
		}
	}
}

// watchVisibilityWebhook adds a visibility webhook to the repository and
// returns a function that reports the visibility sent in each delivery made
// since its last call.
func (s *testServer) watchVisibilityWebhook(t *testing.T, repo proto.Repository) func() []bool {
	t.Helper()

	// Deliveries to this address fail, but each attempt is recorded.
	var hookID int64
	if err := s.db.TransactionContext(s.ctx, func(tx *db.Tx) error {
		var err error
		hookID, err = s.be.store.CreateWebhook(s.ctx, tx, repo.ID(), "http://127.0.0.1:1/", "", int(webhook.ContentTypeJSON), true)
		if err != nil {
			return err
		}
		return s.be.store.CreateWebhookEvents(s.ctx, tx, hookID, []int{int(webhook.EventRepositoryVisibilityChange)})
	}); err != nil {
		t.Fatal(err)
	}

	seen := map[string]bool{}
	return func() []bool {
		t.Helper()
		ds, err := s.be.store.ListWebhookDeliveriesByWebhookID(s.ctx, s.db, hookID)
		if err != nil {
			t.Fatal(err)
		}
		var private []bool
		for _, d := range ds {
			if seen[d.ID.String()] {
				continue
			}
			seen[d.ID.String()] = true
			d, err := s.be.store.GetWebhookDeliveryByID(s.ctx, s.db, hookID, d.ID)
			if err != nil {
				t.Fatal(err)
			}
			var payload webhook.RepositoryEvent
			if err := json.Unmarshal([]byte(d.RequestBody), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Action != webhook.RepositoryEventActionVisibilityChange {
				t.Errorf("delivery action = %q, want %q", payload.Action, webhook.RepositoryEventActionVisibilityChange)
			}
			private = append(private, payload.Repository.Private)
		}
		return private
	}
}

// Setting the same visibility at the same time from several requests, on
// one server or on two that share the database, sends one webhook per change.
func TestVisibilityWebhookOnceForConcurrentSets(t *testing.T) {
	s := newTestServer(t)
	repo := s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	newDeliveries := s.watchVisibilityWebhook(t, repo)
	servers := []*testServer{s, s.another(t)}

	const requestsPerServer = 4
	for _, private := range []bool{true, false, true, false} {
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make(chan error, len(servers)*requestsPerServer)
		for _, srv := range servers {
			for range requestsPerServer {
				wg.Go(func() {
					<-start
					errs <- srv.be.SetPrivate(srv.ctx, "repo", private)
				})
			}
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Errorf("setting private=%t: %v", private, err)
			}
		}
		if got := newDeliveries(); !slices.Equal(got, []bool{private}) {
			t.Errorf("setting private=%t from %d requests sent %v, want [%t]", private, len(servers)*requestsPerServer, got, private)
		}
	}
}

// Setting the visibility of a repository that does not exist reports that it
// was not found and leaves the data directory as it was, also when a
// directory with the repository's name is there.
func TestSetVisibilityOfMissingRepository(t *testing.T) {
	for _, tt := range []struct {
		name     string
		dir      bool // a directory with the repository's name exists
		exported bool // it holds git-daemon-export-ok
	}{
		{"no directory", false, false},
		{"directory", true, false},
		{"exported directory", true, true},
	} {
		for _, private := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, private=%t", tt.name, private), func(t *testing.T) {
				s := newTestServer(t)
				dir := s.be.repoPath("missing")
				exportOK := filepath.Join(dir, "git-daemon-export-ok")
				if tt.dir {
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				if tt.exported {
					if err := os.WriteFile(exportOK, nil, 0o644); err != nil { //nolint:gosec
						t.Fatal(err)
					}
				}

				err := s.be.SetPrivate(s.ctx, "missing", private)
				if !errors.Is(err, proto.ErrRepoNotFound) {
					t.Errorf("SetPrivate = %v, want %v", err, proto.ErrRepoNotFound)
				}
				_, dirErr := os.Stat(dir)
				if dirExists := dirErr == nil; dirExists != tt.dir {
					t.Errorf("directory exists = %t, want %t", dirExists, tt.dir)
				}
				_, exportErr := os.Stat(exportOK)
				if exported := exportErr == nil; exported != tt.exported {
					t.Errorf("git-daemon-export-ok exists = %t, want %t", exported, tt.exported)
				}
			})
		}
	}
}

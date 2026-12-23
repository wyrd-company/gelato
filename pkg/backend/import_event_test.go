package backend

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/events"
	"github.com/wyrd-company/gelato/pkg/messages"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/test"
)

// addedEvent is a repository.added event, with what its subscriber finds
// when it looks at the repository as the event arrives.
type addedEvent struct {
	Repository, Remote string
	Mirror             bool
	// LFSFiles and LFSRows count the repository's stored LFS objects.
	LFSFiles, LFSRows int
	// Changes counts the creates and imports still recorded as under way.
	Changes int
}

// addedSubscriber records the repository.added events published to it.
type addedSubscriber struct {
	t   *testing.T
	be  *Backend
	cfg *config.Config

	mu    sync.Mutex
	added []addedEvent
}

// subscribeAdded makes be publish its events, those of its imports
// included, to the returned subscriber.
func subscribeAdded(t *testing.T, be *Backend, cfg *config.Config) *addedSubscriber {
	t.Helper()
	s := &addedSubscriber{t: t, be: be, cfg: cfg}
	be.ctx = events.WithPublisher(be.ctx, s)
	return s
}

func (s *addedSubscriber) Close() error { return nil }

func (s *addedSubscriber) PublishRepositoryEvent(_ context.Context, event messages.RepositoryEvent) error {
	if event.Type != messages.EventRepositoryAdded {
		return nil
	}

	got := addedEvent{Repository: event.Repository, Remote: event.Remote, Mirror: event.Mirror}
	repo, err := s.be.Repository(context.Background(), event.Repository)
	if err != nil {
		s.t.Errorf("repository %q as its event arrives: %v", event.Repository, err)
	} else {
		got.LFSFiles = len(storedLFSFiles(s.t, s.cfg, repo))
	}
	for table, n := range map[string]*int{"lfs_objects": &got.LFSRows, "repository_changes": &got.Changes} {
		if err := s.be.db.GetContext(context.Background(), n, "SELECT COUNT(*) FROM "+table); err != nil {
			s.t.Errorf("count %s: %v", table, err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.added = append(s.added, got)
	return nil
}

// want checks that exactly the events in want were published, in order.
func (s *addedSubscriber) want(want ...addedEvent) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.added) != len(want) || len(want) > 0 && !reflect.DeepEqual(s.added, want) {
		s.t.Errorf("repository.added events = %+v, want %+v", s.added, want)
	}
}

// TestImportRepositoryEventFollowsImport checks that an import, by a
// database admin or a certificate admin, publishes one repository.added
// event, once the import has finished: every LFS object it asked for is
// stored by then.
func TestImportRepositoryEventFollowsImport(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	// More than one batch, so an event sent between batches is caught.
	const n = lfsBatch + 1
	for _, tc := range []struct {
		name   string
		opts   proto.RepositoryOptions
		lfsOff bool
		stored int
	}{
		{name: "with LFS", opts: proto.RepositoryOptions{LFSEndpoint: "https://1.1.1.1/source.git"}, stored: n},
		{name: "mirror with LFS", opts: proto.RepositoryOptions{LFSEndpoint: "https://1.1.1.1/source.git", Mirror: true}, stored: n},
		{name: "without LFS"},
		{name: "with LFS off on the server", opts: proto.RepositoryOptions{LFSEndpoint: "https://1.1.1.1/source.git"}, lfsOff: true},
	} {
		for _, kind := range []string{"database user", "certificate"} {
			t.Run(kind+" "+tc.name, func(t *testing.T) {
				be, cfg := newImportBackend(t)
				cfg.LFS.Enabled = !tc.lfsOff
				subscriber := subscribeAdded(t, be, cfg)
				objects := lfsObjects("event", n)
				withFakeLFSClient(t, objects)
				remote := serveEventSource(t, cfg, objects)

				if _, err := importWithin(t, 30*time.Second, be, "imported", importers(t, be, true)[kind], remote, tc.opts); err != nil {
					t.Fatalf("import: %v", err)
				}
				subscriber.want(addedEvent{
					Repository: "imported",
					Remote:     remote,
					Mirror:     tc.opts.Mirror,
					LFSFiles:   tc.stored,
					LFSRows:    tc.stored,
				})
			})
		}
	}
}

// TestImportRepositoryFailurePublishesNoEvent checks that an import that
// fails while cloning or while fetching LFS objects
// publishes no repository.added event, and that importing the name again
// publishes one.
func TestImportRepositoryFailurePublishesNoEvent(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	for _, tc := range []struct {
		name string
		// remote replaces the remote of the import that fails.
		remote  string
		breakIt func(c *fakeLFSClient, objects []lfsObject)
	}{
		{name: "clone fails", remote: "ssh://127.0.0.1:1/x.git"},
		{name: "LFS fetch fails after one object", breakIt: func(c *fakeLFSClient, _ []lfsObject) { c.failAfter = 1 }},
		{name: "LFS fetch leaves an object out", breakIt: func(c *fakeLFSClient, objects []lfsObject) {
			c.omit = map[string]bool{objects[2].pointer.Oid: true}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, cfg := newImportBackend(t)
			subscriber := subscribeAdded(t, be, cfg)
			objects := lfsObjects("event", 3)
			client, _ := withFakeLFSClient(t, objects)
			if tc.breakIt != nil {
				tc.breakIt(client, objects)
			}
			remote := serveEventSource(t, cfg, objects)
			failing := remote
			if tc.remote != "" {
				failing = tc.remote
			}
			admin := importers(t, be, true)["database user"]
			opts := proto.RepositoryOptions{LFSEndpoint: "https://1.1.1.1/source.git"}

			if _, err := importWithin(t, 30*time.Second, be, "imported", admin, failing, opts); !errors.Is(err, proto.ErrImportFailed) {
				t.Fatalf("import error = %v, want %v", err, proto.ErrImportFailed)
			}
			subscriber.want()

			client.failAfter, client.omit = 0, nil
			if _, err := importWithin(t, 30*time.Second, be, "imported", admin, remote, opts); err != nil {
				t.Fatalf("second import: %v", err)
			}
			subscriber.want(addedEvent{Repository: "imported", Remote: remote, LFSFiles: 3, LFSRows: 3})
		})
	}
}

// TestCreateRepositoryPublishesEvent checks that creating a repository, on
// request or for a push, publishes one repository.added event, and that a
// create that is refused publishes none.
func TestCreateRepositoryPublishesEvent(t *testing.T) {
	be, cfg := newImportBackend(t)
	subscriber := subscribeAdded(t, be, cfg)
	user := importers(t, be, false)["database user"]

	if _, err := be.CreateRepository(be.ctx, "created", user, proto.RepositoryOptions{}); err != nil {
		t.Fatal(err)
	}
	subscriber.want(addedEvent{Repository: "created"})

	if _, err := be.CreateRepository(be.ctx, "created", user, proto.RepositoryOptions{}); !errors.Is(err, proto.ErrRepoExist) {
		t.Fatalf("second create = %v, want %v", err, proto.ErrRepoExist)
	}
	_, finish, err := be.CreateRepositoryForPush(be.ctx, "pushed", user, proto.RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	finish(true)
	subscriber.want(addedEvent{Repository: "created"}, addedEvent{Repository: "pushed"})
}

// serveEventSource serves a repository holding LFS pointers to objects over
// ssh, and returns its remote.
func serveEventSource(t *testing.T, cfg *config.Config, objects []lfsObject) string {
	t.Helper()
	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), lfsPointerFiles(objects))
	return "ssh://git@" + test.ServeGitOverSSH(t, root, clientKey).Addr + "/source.git"
}

package backend

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/proto"
)

// Every getter and setter of a repository's settings reports a missing
// repository as not found: not as a database or filesystem error, and not by
// succeeding without a change.
func TestMissingRepositorySettings(t *testing.T) {
	s := newTestServer(t)
	ctx := s.ctx
	be := s.be

	for name, fn := range map[string]func() error{
		"Description": func() error {
			_, err := be.Description(ctx, "ghost")
			return err
		},
		"IsMirror": func() error {
			_, err := be.IsMirror(ctx, "ghost")
			return err
		},
		"IsPrivate": func() error {
			_, err := be.IsPrivate(ctx, "ghost")
			return err
		},
		"IsHidden": func() error {
			_, err := be.IsHidden(ctx, "ghost")
			return err
		},
		"ProjectName": func() error {
			_, err := be.ProjectName(ctx, "ghost")
			return err
		},
		"SetHidden":      func() error { return be.SetHidden(ctx, "ghost", true) },
		"SetMirror":      func() error { return be.SetMirror(ctx, "ghost", true) },
		"SetDescription": func() error { return be.SetDescription(ctx, "ghost", "desc") },
		"SetPrivate":     func() error { return be.SetPrivate(ctx, "ghost", true) },
		"SetProjectName": func() error { return be.SetProjectName(ctx, "ghost", "name") },
		"Collaborators": func() error {
			_, err := be.Collaborators(ctx, "ghost")
			return err
		},
		"AddCollaborator":    func() error { return be.AddCollaborator(ctx, "ghost", "admin", access.ReadOnlyAccess) },
		"RemoveCollaborator": func() error { return be.RemoveCollaborator(ctx, "ghost", "admin") },
		"RenameRepository":   func() error { return be.RenameRepository(ctx, "ghost", "other") },
		"DeleteRepository":   func() error { return be.DeleteRepository(ctx, "ghost") },
	} {
		t.Run(name, func(t *testing.T) {
			err := fn()
			if !errors.Is(err, proto.ErrRepoNotFound) {
				t.Fatalf("got %v, want %v", err, proto.ErrRepoNotFound)
			}
			if strings.Contains(err.Error(), s.cfg.DataPath) {
				t.Errorf("error names the data path: %v", err)
			}
		})
	}

	if _, err := os.Stat(be.repoPath("ghost")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat of the missing repository's directory = %v, want it not to exist", err)
	}
}

// A setting that cannot be written gives an error that does not name the
// server's data path.
func TestRepositorySettingErrorHidesDataPath(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	s.createTestRepo(t, "taken", proto.RepositoryOptions{})

	// A directory where the description file belongs cannot be written.
	desc := filepath.Join(s.be.repoPath("repo"), "description")
	if err := os.Remove(desc); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(desc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.be.SetDescription(s.ctx, "repo", "new"); err == nil || strings.Contains(err.Error(), s.cfg.DataPath) {
		t.Errorf("SetDescription = %v, want an error without the data path", err)
	}

	// A git config that cannot be read cannot be changed.
	if err := os.WriteFile(filepath.Join(s.be.repoPath("repo"), "config"), []byte("[broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.be.SetMirror(s.ctx, "repo", false); err == nil || strings.Contains(err.Error(), s.cfg.DataPath) {
		t.Errorf("SetMirror = %v, want an error without the data path", err)
	}

	// A file where the new name's parent directory belongs stops a rename.
	if err := os.WriteFile(filepath.Join(s.cfg.DataPath, "repos", "group"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.be.RenameRepository(s.ctx, "taken", "group/taken"); err == nil || strings.Contains(err.Error(), s.cfg.DataPath) {
		t.Errorf("RenameRepository = %v, want an error without the data path", err)
	}
}

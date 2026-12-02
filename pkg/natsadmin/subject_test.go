package natsadmin

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/wyrd-company/gelato/pkg/messages"
	"github.com/wyrd-company/gelato/pkg/test"
)

// TestAdminCommandRunsOnlyOnItsActionSubject checks that a signed admin
// command arriving on another action's subject, or on a subject that names
// no action, is refused before it changes anything or publishes an event,
// and that the same commands run when each arrives on its own subject.
func TestAdminCommandRunsOnlyOnItsActionSubject(t *testing.T) {
	h := newAdminHarness(t)
	admin, adminCert := h.certificate(t, "user:certadmin", "role:admin")
	prefix := h.server.cfg.NATS.SubjectPrefix

	// A repository with a branch and a tag for the destructive commands.
	if resp := h.request(t, admin, adminCert, messages.ActionRepoCreate, map[string]interface{}{
		"repository": "existing",
	}); !resp.OK {
		t.Fatalf("repo.create on its own subject returned error %q, want success", resp.Error)
	}
	path := filepath.Join(h.server.cfg.DataPath, "repos", "existing.git")
	test.CommitToBareRepository(t, path, "README.md", "# Existing\n")
	test.RunGit(t, path, "branch", "feature", "main")
	test.RunGit(t, path, "tag", "v1", "main")

	cases := []struct {
		name    string
		subject string
		action  string
		payload map[string]interface{}
	}{
		{
			name:    "create on the tag subject",
			subject: messages.AdminSubject(prefix, messages.ActionRepoTag),
			action:  messages.ActionRepoCreate,
			payload: map[string]interface{}{"repository": "created"},
		},
		{
			name:    "create on a subject that names no action",
			subject: messages.AdminSubject(prefix, "repo.unknown"),
			action:  messages.ActionRepoCreate,
			payload: map[string]interface{}{"repository": "created"},
		},
		{
			name:    "branch delete on the tag subject",
			subject: messages.AdminSubject(prefix, messages.ActionRepoTag),
			action:  messages.ActionRepoBranch,
			payload: map[string]interface{}{"repository": "existing", "operation": "delete", "branch": "feature"},
		},
		{
			name:    "tag delete on the branch subject",
			subject: messages.AdminSubject(prefix, messages.ActionRepoBranch),
			action:  messages.ActionRepoTag,
			payload: map[string]interface{}{"repository": "existing", "operation": "delete", "tag": "v1"},
		},
		{
			name:    "rename on the create subject",
			subject: messages.AdminSubject(prefix, messages.ActionRepoCreate),
			action:  messages.ActionRepoRename,
			payload: map[string]interface{}{"repository": "existing", "newName": "moved"},
		},
	}

	published := len(h.published.Events())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := h.requestOn(t, tc.subject, admin, adminCert, tc.action, tc.payload)
			if resp.OK {
				t.Errorf("%s payload on %s succeeded, want refusal", tc.action, tc.subject)
			}
			if want := "payload action does not match the subject"; resp.Error != want {
				t.Errorf("error = %q, want %q", resp.Error, want)
			}
			if resp.RequestID == "" {
				t.Error("refusal has no requestId")
			}

			for _, name := range []string{"created", "moved"} {
				if _, err := h.be.Repository(h.ctx, name); err == nil {
					t.Errorf("refused command left repository %q behind", name)
				}
			}
			branches, tags := h.refs(t, "existing")
			if !slices.Contains(branches, "feature") {
				t.Errorf("branches after refusal = %v, want feature kept", branches)
			}
			if !slices.Contains(tags, "v1") {
				t.Errorf("tags after refusal = %v, want v1 kept", tags)
			}
			if got := h.published.Events(); len(got) != published {
				t.Errorf("refused command published events %v, want none", got[published:])
			}
		})
	}

	// The same commands run when each arrives on its own subject, so the
	// refusals above came from the subject alone.
	for _, tc := range cases[2:] {
		if resp := h.request(t, admin, adminCert, tc.action, tc.payload); !resp.OK {
			t.Fatalf("%s on its own subject returned error %q, want success", tc.action, resp.Error)
		}
	}
	if resp := h.request(t, admin, adminCert, cases[0].action, cases[0].payload); !resp.OK {
		t.Fatalf("%s on its own subject returned error %q, want success", cases[0].action, resp.Error)
	}
	branches, tags := h.refs(t, "moved")
	if slices.Contains(branches, "feature") {
		t.Errorf("branches after repo.branch delete = %v, want feature gone", branches)
	}
	if slices.Contains(tags, "v1") {
		t.Errorf("tags after repo.tag delete = %v, want v1 gone", tags)
	}
	if _, err := h.be.Repository(h.ctx, "created"); err != nil {
		t.Errorf("repository after repo.create on its own subject: %v", err)
	}
}

// refs returns the branches and tags of the named repository.
func (h *adminHarness) refs(t *testing.T, name string) (branches, tags []string) {
	t.Helper()

	repo, err := h.be.Repository(h.ctx, name)
	if err != nil {
		t.Fatalf("repository %q: %v", name, err)
	}
	r, err := repo.Open()
	if err != nil {
		t.Fatal(err)
	}
	if branches, err = r.Branches(); err != nil {
		t.Fatal(err)
	}
	if tags, err = r.Tags(); err != nil {
		t.Fatal(err)
	}
	return branches, tags
}

// TestAdminCommandOnAnotherSubjectStillNeedsAdmin checks that the checks
// made before the subject's, such as the admin principal, still run and
// give their own refusal when the subject does not match either.
func TestAdminCommandOnAnotherSubjectStillNeedsAdmin(t *testing.T) {
	h := newAdminHarness(t)
	writer, writerCert := h.certificate(t, "user:certwriter", "repo:repo1:write")

	resp := h.requestOn(t, messages.AdminSubject(h.server.cfg.NATS.SubjectPrefix, messages.ActionRepoTag),
		writer, writerCert, messages.ActionRepoCreate, map[string]interface{}{"repository": "repo1"})
	if resp.OK {
		t.Fatal("repo.create with a non-admin certificate on the tag subject succeeded, want refusal")
	}
	if want := "admin principal is required"; resp.Error != want {
		t.Errorf("error = %q, want %q", resp.Error, want)
	}
	if _, err := h.be.Repository(h.ctx, "repo1"); err == nil {
		t.Error("refused repo.create left a repository behind")
	}
}

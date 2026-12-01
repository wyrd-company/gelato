package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/test"
	"github.com/wyrd-company/gelato/pkg/webhook"
)

// adminCommands are repository commands a server admin may run, with REPO in
// place of the test repository's name: every repository-scoped command, and
// commands that create a repository or change one by name.
var adminCommands = append(slices.Clone(repoScopedCommands),
	[]string{"create", "fresh"},
	[]string{"create", "fresh", "--private", "--hidden", "-d", "described", "-n", "named"},
	[]string{"branch", "default", "REPO", "feature"},
	[]string{"branch", "delete", "REPO", "feature"},
	[]string{"private", "REPO", "true"},
	[]string{"hidden", "REPO", "false"},
	[]string{"mirror", "REPO", "false"},
	[]string{"collab", "add", "REPO", "someone", "read-only"},
	[]string{"webhook", "update", "REPO", "1", "--active=false"},
)

// newAdminHarness is a collabHarness whose test repository has content (a
// commit on its default branch, a branch "feature" and a tag "v1"), a webhook
// for every event, and a user "someone".
func newAdminHarness(t *testing.T, private bool) *collabHarness {
	t.Helper()
	h := newCollabHarness(t, private)
	h.userCtx(t, "someone", false)

	cfg := config.FromContext(h.ctx)
	dir := filepath.Join(cfg.DataPath, "repos", collabTestRepo+".git")
	head, err := os.ReadFile(filepath.Join(dir, "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	commit := test.Commit(t, dir, strings.TrimSpace(strings.TrimPrefix(string(head), "ref:")), "first",
		map[string]string{"README.md": "# shared\n"})
	test.SetRef(t, dir, "refs/heads/feature", commit)
	test.SetRef(t, dir, "refs/tags/v1", commit)

	repo, err := h.be.Repository(h.ctx, collabTestRepo)
	if err != nil {
		t.Fatal(err)
	}
	events := make([]int, 0, len(webhook.Events()))
	for _, e := range webhook.Events() {
		events = append(events, int(e))
	}
	// Deliveries to this address fail, but each attempt is recorded.
	dbx := db.FromContext(h.ctx)
	ds := store.FromContext(h.ctx)
	if err := dbx.TransactionContext(h.ctx, func(tx *db.Tx) error {
		id, err := ds.CreateWebhook(h.ctx, tx, repo.ID(), "http://127.0.0.1:1/", "", int(webhook.ContentTypeJSON), true)
		if err != nil {
			return err
		}
		return ds.CreateWebhookEvents(h.ctx, tx, id, events)
	}); err != nil {
		t.Fatal(err)
	}
	return h
}

// adminResult is what a command did on an adminHarness: its error and output
// (see stableOutput), then the server's state (see serverState).
func adminResult(t *testing.T, h *collabHarness, ctx context.Context, args []string) string {
	t.Helper()
	stdout, stderr, err := runRepoOutput(ctx, withRepoName(args, collabTestRepo)...)
	return fmt.Sprintf("error: %v\nstdout: %q\nstderr: %q\n", err, stableOutput(stdout), stderr) + serverState(t, h, ctx)
}

// timeColumns are the table columns that say how long ago something
// happened, such as "now" or "1 second ago", and so depend on when a command
// runs.
var timeColumns = map[string]bool{"Created At": true, "Updated At": true}

// stableOutput returns command output without what depends on when the
// command ran. A table is written one row per line with its cells trimmed and
// without its time columns, whose width also sets the other cells' padding.
// Other lines are kept as they are.
func stableOutput(out string) string {
	var b strings.Builder
	var drop map[int]bool
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "┌"):
			// A new table: its first row names the columns.
			drop = nil
			continue
		case strings.HasPrefix(line, "├"), strings.HasPrefix(line, "└"):
			continue
		case !strings.HasPrefix(line, "│"):
			b.WriteString(line + "\n")
			continue
		}
		cells := strings.Split(strings.Trim(line, "│"), "│")
		if drop == nil {
			drop = map[int]bool{}
			for i, c := range cells {
				drop[i] = timeColumns[strings.TrimSpace(c)]
			}
		}
		var kept []string
		for i, c := range cells {
			if !drop[i] {
				kept = append(kept, strings.TrimSpace(c))
			}
		}
		b.WriteString(strings.Join(kept, " | ") + "\n")
	}
	return b.String()
}

// serverState describes the repositories of an adminHarness, with their
// settings, collaborators, refs, webhooks and the webhook deliveries made. The
// account of the caller signed in to ctx (or, for a caller with no account,
// no owner and an empty sender) reads as CALLER, so that the states of
// harnesses used by different callers compare equal when the callers did the
// same.
func serverState(t *testing.T, h *collabHarness, ctx context.Context) string {
	t.Helper()
	var b strings.Builder

	// who names the user with ID id, and gives the username a payload
	// should carry for them.
	caller := proto.UserFromContext(ctx)
	var callerID int64
	var callerName string
	if caller != nil {
		callerID, callerName = caller.ID(), caller.Username()
	}
	who := func(id int64) (label, username string) {
		if id == callerID {
			return "CALLER", callerName
		}
		if id == 0 {
			return "none", ""
		}
		u, err := h.be.UserByID(h.ctx, id)
		if err != nil {
			return fmt.Sprintf("user %d (%v)", id, err), ""
		}
		return u.Username(), u.Username()
	}
	owner := func(id int64) string {
		label, _ := who(id)
		return label
	}

	repos, err := h.be.Repositories(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(repos, func(a, b proto.Repository) int { return strings.Compare(a.Name(), b.Name()) })
	for _, r := range repos {
		fmt.Fprintf(&b, "repository %s: owner %s, description %q, project %q, private %t, hidden %t, mirror %t\n",
			r.Name(), owner(r.UserID()), r.Description(), r.ProjectName(), r.IsPrivate(), r.IsHidden(), r.IsMirror())
		collabs, err := h.be.Collaborators(h.ctx, r.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range collabs {
			level, _, err := h.be.IsCollaborator(h.ctx, r.Name(), c)
			fmt.Fprintf(&b, "  collaborator %s: %s %v\n", c, level, err)
		}
		gr, err := r.Open()
		if err != nil {
			t.Fatal(err)
		}
		head, err := gr.HEAD()
		if err == nil {
			fmt.Fprintf(&b, "  HEAD %s\n", head.Name())
		}
		branches, _ := gr.Branches()
		tags, _ := gr.Tags()
		fmt.Fprintf(&b, "  branches %v, tags %v\n", branches, tags)

		hooks, err := h.be.ListWebhooks(h.ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		for _, hook := range hooks {
			fmt.Fprintf(&b, "  webhook %d: %s, active %t, events %v\n", hook.ID, hook.URL, hook.Active, hook.Events)
			dels, err := h.be.ListWebhookDeliveries(h.ctx, r, hook.ID)
			if err != nil {
				t.Fatal(err)
			}
			// Deliveries are listed in a fixed order, whatever times
			// they were made at.
			var lines []string
			for _, d := range dels {
				full, err := h.be.WebhookDelivery(h.ctx, r, hook.ID, d.ID)
				if err != nil {
					t.Fatal(err)
				}
				lines = append(lines, fmt.Sprintf("    delivery %s: %s\n", d.Event, normalizePayload(t, full.RequestBody, who)))
			}
			slices.Sort(lines)
			b.WriteString(strings.Join(lines, ""))
		}
	}
	return b.String()
}

// normalizePayload returns a webhook payload without its times, with its
// users named by who.
func normalizePayload(t *testing.T, body string, who func(int64) (string, string)) string {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("delivery body %q: %v", body, err)
	}
	for _, key := range []string{"sender", "collaborator"} {
		if u, ok := payload[key].(map[string]any); ok {
			payload[key] = userField(t, u, who)
		}
	}
	if r, ok := payload["repository"].(map[string]any); ok {
		delete(r, "created_at")
		delete(r, "updated_at")
		if o, ok := r["owner"].(map[string]any); ok {
			r["owner"] = userField(t, o, who)
		}
	}
	out, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// userField returns a payload user as who names its ID, followed by its
// username when that is not the one who gives.
func userField(t *testing.T, u map[string]any, who func(int64) (string, string)) string {
	t.Helper()
	id, ok := u["id"].(float64)
	if !ok {
		t.Fatalf("payload user %v has no numeric ID", u)
	}
	label, want := who(int64(id))
	if username, _ := u["username"].(string); username != want {
		return fmt.Sprintf("%s (username %q)", label, username)
	}
	return label
}

// The holder of a configured admin key runs every repository command as a
// database admin does, on private and public repositories, whether the key
// belongs to no account or to an account that is not an admin: each command
// gives the same output, leaves the server in the same state and makes the
// same webhook deliveries. The only difference is who the command acted as:
// the sender of the deliveries and the owner of a repository it creates are
// the key's account, or empty and none for a key that belongs to no account.
func TestConfiguredAdminKeyRunsRepositoryCommandsAsAdmin(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{true, false} {
		visibility := "public"
		if private {
			visibility = "private"
		}
		for _, args := range adminCommands {
			t.Run(visibility+"/"+strings.Join(args, " "), func(t *testing.T) {
				t.Parallel()
				admin := newAdminHarness(t, private)
				adminCtx, _ := withKey(t, admin.userCtx(t, "root", true))
				want := adminResult(t, admin, adminCtx, args)
				if strings.Contains(want, "error: unauthorized") || strings.Contains(want, "error: repository not found") {
					t.Fatalf("database admin refused:\n%s", want)
				}

				for _, account := range []string{"", "keyholder"} {
					h := newAdminHarness(t, private)
					ctx := configuredKeyCtx(t, h, account)
					if got := adminResult(t, h, ctx, args); got != want {
						t.Errorf("configured admin key (account %q):\n%s\nwant, as a database admin:\n%s", account, got, want)
					}
				}
			})
		}
	}
}

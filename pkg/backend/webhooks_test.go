package backend

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/webhook"
)

// Webhooks and their deliveries are only reachable through the repository
// they belong to.
func TestWebhooksAreReachedThroughTheirRepository(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx := config.WithContext(context.Background(), cfg)
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	ctx = db.WithContext(ctx, dbx)
	ds := database.New(ctx, dbx)
	ctx = store.WithContext(ctx, ds)
	be := New(ctx, cfg, dbx, ds)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	hooked, err := be.CreateRepository(ctx, "hooked", owner, proto.RepositoryOptions{Private: true})
	if err != nil {
		t.Fatal(err)
	}
	other, err := be.CreateRepository(ctx, "other", owner, proto.RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}

	const url = "https://93.184.216.34/hook"
	if err := be.CreateWebhook(ctx, hooked, url, webhook.ContentTypeJSON, "secret", []webhook.Event{webhook.EventPush}, true); err != nil {
		t.Fatal(err)
	}
	hooks, err := be.ListWebhooks(ctx, hooked)
	if err != nil {
		t.Fatal(err)
	}
	if len(hooks) != 1 {
		t.Fatalf("got %d webhooks, want 1", len(hooks))
	}
	id := hooks[0].ID
	deliveryID := uuid.New()
	if err := ds.CreateWebhookDelivery(ctx, dbx, deliveryID, id, int(webhook.EventPush), url, "POST", nil,
		"X-Test: header", "request body", 200, "", "response body"); err != nil {
		t.Fatal(err)
	}

	// Through its own repository.
	dels, err := be.ListWebhookDeliveries(ctx, hooked, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(dels) != 1 || dels[0].ID != deliveryID {
		t.Fatalf("got deliveries %v, want %s", dels, deliveryID)
	}
	del, err := be.WebhookDelivery(ctx, hooked, id, deliveryID)
	if err != nil {
		t.Fatal(err)
	}
	if del.RequestBody != "request body" {
		t.Fatalf("got request body %q", del.RequestBody)
	}

	// Through another repository.
	if dels, err := be.ListWebhookDeliveries(ctx, other, id); !errors.Is(err, db.ErrRecordNotFound) || len(dels) != 0 {
		t.Errorf("ListWebhookDeliveries through another repository = %v, %v; want record not found", dels, err)
	}
	if del, err := be.WebhookDelivery(ctx, other, id, deliveryID); !errors.Is(err, db.ErrRecordNotFound) || del.RequestBody != "" {
		t.Errorf("WebhookDelivery through another repository = %q, %v; want record not found", del.RequestBody, err)
	}
	if err := be.UpdateWebhook(ctx, other, id, url, webhook.ContentTypeJSON, "secret", []webhook.Event{webhook.EventBranchTagCreate}, true); !errors.Is(err, db.ErrRecordNotFound) {
		t.Errorf("UpdateWebhook through another repository = %v; want record not found", err)
	}
	if err := be.DeleteWebhook(ctx, other, id); !errors.Is(err, db.ErrRecordNotFound) {
		t.Errorf("DeleteWebhook through another repository = %v; want record not found", err)
	}
	if err := be.RedeliverWebhookDelivery(ctx, other, id, deliveryID); !errors.Is(err, db.ErrRecordNotFound) {
		t.Errorf("RedeliverWebhookDelivery through another repository = %v; want record not found", err)
	}
	if _, err := be.Webhook(ctx, other, id); !errors.Is(err, db.ErrRecordNotFound) {
		t.Errorf("Webhook through another repository = %v; want record not found", err)
	}

	// The webhook is unchanged.
	wh, err := be.Webhook(ctx, hooked, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(wh.Events) != 1 || wh.Events[0] != webhook.EventPush {
		t.Errorf("got events %v, want [push]", wh.Events)
	}
}

func TestUpdateWebhookSecretAndContentType(t *testing.T) {
	s := newTestServer(t)
	repo := s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	const url = "https://93.184.216.34/hook"
	events := []webhook.Event{webhook.EventPush}
	if err := s.be.CreateWebhook(s.ctx, repo, url, webhook.ContentTypeJSON, "", events, true); err != nil {
		t.Fatal(err)
	}
	hooks, err := s.be.ListWebhooks(s.ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(hooks) != 1 {
		t.Fatalf("got %d webhooks, want 1", len(hooks))
	}
	id := hooks[0].ID

	const updatedSecret = "updated-test-secret"
	for _, contentType := range []webhook.ContentType{webhook.ContentTypeJSON, webhook.ContentTypeForm} {
		if err := s.be.UpdateWebhook(s.ctx, repo, id, url, contentType, updatedSecret, events, true); err != nil {
			t.Fatalf("update webhook with content type %v: %v", contentType, err)
		}
		hook, err := s.be.Webhook(s.ctx, repo, id)
		if err != nil {
			t.Fatal(err)
		}
		if hook.Secret != updatedSecret {
			t.Error("webhook did not retain the updated secret")
		}
		if hook.ContentType != contentType {
			t.Errorf("got content type %v, want %v", hook.ContentType, contentType)
		}
		if len(hook.Events) != 1 || hook.Events[0] != webhook.EventPush {
			t.Errorf("got events %v, want [push]", hook.Events)
		}
	}
}

package backend

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/sshutils"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"golang.org/x/crypto/ssh"
)

func TestStoredDSAKeyDoesNotBlockUserLookup(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	ctx := log.WithContext(config.WithContext(context.Background(), cfg), log.New(&logs))
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	ds := database.New(ctx, dbx)
	ctx = store.WithContext(ctx, ds)
	be := New(ctx, cfg, dbx, ds)

	alice, err := be.CreateUser(ctx, "alice", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := os.ReadFile("testdata/dsa.pub")
	if err != nil {
		t.Fatal(err)
	}
	legacyFields := strings.Fields(string(legacy))
	if len(legacyFields) != 2 {
		t.Fatal("expected a key type and base64 body in the DSA fixture")
	}
	legacyBytes, err := base64.StdEncoding.DecodeString(legacyFields[1])
	if err != nil || len(legacyBytes) == 0 {
		t.Fatal("invalid base64 body in the DSA fixture")
	}
	var keyID int64
	if err := dbx.GetContext(ctx, &keyID, dbx.Rebind(`
		INSERT INTO public_keys (user_id, public_key, updated_at)
		VALUES (?, ?, CURRENT_TIMESTAMP) RETURNING id`), alice.ID(), strings.TrimSpace(string(legacy))); err != nil {
		t.Fatal(err)
	}

	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	if err := be.AddPublicKey(ctx, alice.Username(), key); err != nil {
		t.Fatal(err)
	}
	token, err := be.CreateAccessToken(ctx, alice, "test", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	assertKeys := func(t *testing.T, keys []ssh.PublicKey) {
		t.Helper()
		if len(keys) != 1 || !sshutils.KeysEqual(keys[0], key) {
			t.Fatalf("public keys = %v, want only the Ed25519 key", keys)
		}
	}
	for _, tt := range []struct {
		name string
		find func() (proto.User, error)
	}{
		{"username", func() (proto.User, error) { return be.User(ctx, "alice") }},
		{"id", func() (proto.User, error) { return be.UserByID(ctx, alice.ID()) }},
		{"public key", func() (proto.User, error) { return be.UserByPublicKey(ctx, key) }},
		{"access token", func() (proto.User, error) { return be.UserByAccessToken(ctx, token) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			user, err := tt.find()
			if err != nil {
				t.Fatal(err)
			}
			if user.ID() != alice.ID() {
				t.Fatalf("user ID = %d, want %d", user.ID(), alice.ID())
			}
			assertKeys(t, user.PublicKeys())
		})
	}
	t.Run("public key list", func(t *testing.T) {
		keys, err := be.ListPublicKeys(ctx, alice.Username())
		if err != nil {
			t.Fatal(err)
		}
		assertKeys(t, keys)
	})
	for _, field := range []string{"skipping unreadable SSH public key", "username=alice", "key_type=ssh-dss", "key_id=" + strconv.FormatInt(keyID, 10)} {
		if !strings.Contains(logs.String(), field) {
			t.Errorf("expected %q in the warning log", field)
		}
	}
	if strings.Contains(logs.String(), legacyFields[1]) || bytes.Contains(logs.Bytes(), legacyBytes) {
		t.Error("warning log contains DSA key material")
	}

	t.Run("remove by ID", func(t *testing.T) {
		if _, err := be.CreateUser(ctx, "bob", proto.UserOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := be.RemovePublicKeyByID(ctx, "bob", keyID); !errors.Is(err, db.ErrRecordNotFound) {
			t.Fatalf("removing another user's key = %v, want record not found", err)
		}
		if err := be.RemovePublicKeyByID(ctx, "alice", keyID); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := dbx.GetContext(ctx, &count, dbx.Rebind(`SELECT COUNT(*) FROM public_keys WHERE id = ?`), keyID); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatal("legacy key is still stored")
		}
		keys, err := be.ListPublicKeys(ctx, alice.Username())
		if err != nil {
			t.Fatal(err)
		}
		assertKeys(t, keys)
	})
}

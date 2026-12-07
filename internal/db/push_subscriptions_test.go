package db

import (
	"context"
	"encoding/base64"
	"testing"
	"time"
)

func TestPushSubscriptionsFollowOwnerAndState(t *testing.T) {
	database := migratedTestDB(t)
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0).UTC()

	alice, err := database.CreateUser(ctx, "alice", "hash", false, nil, now)
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	bob, err := database.CreateUser(ctx, "bob", "hash", false, &alice.ID, now)
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	subscribe := func(user *User, endpoint string, threads bool) {
		t.Helper()
		if err := database.SavePushSubscription(ctx, user.ID, endpoint, "p256dh-"+endpoint, "auth-"+endpoint, threads, now); err != nil {
			t.Fatalf("subscribe %s: %v", endpoint, err)
		}
	}

	subscribe(alice, "https://push.example/alice-phone", true)
	subscribe(alice, "https://push.example/alice-desktop", false)
	subscribe(bob, "https://push.example/bob", true)

	personal, err := database.ListPushSubscriptions(ctx, alice.ID)
	if err != nil {
		t.Fatalf("ListPushSubscriptions: %v", err)
	}
	if len(personal) != 2 {
		t.Fatalf("alice has %d subscriptions, want 2", len(personal))
	}
	if !personal[0].Threads || personal[1].Threads || personal[0].CreatedAt != now || personal[0].P256dh != "p256dh-https://push.example/alice-phone" {
		t.Errorf("stored subscriptions = %+v", personal)
	}

	// New-thread pushes skip the browsers that did not opt in and the
	// thread's author.
	threadPushes, err := database.ListThreadPushSubscriptions(ctx, alice.ID)
	if err != nil {
		t.Fatalf("ListThreadPushSubscriptions: %v", err)
	}
	if len(threadPushes) != 1 || threadPushes[0].UserID != bob.ID {
		t.Fatalf("new-thread subscriptions for a thread by alice = %+v, want bob's only", threadPushes)
	}

	// Signing in as someone else on the same browser moves the endpoint.
	subscribe(bob, "https://push.example/alice-phone", false)
	owner, err := database.ListPushSubscriptions(ctx, bob.ID)
	if err != nil {
		t.Fatalf("ListPushSubscriptions(bob): %v", err)
	}
	if len(owner) != 2 {
		t.Fatalf("bob has %d subscriptions after taking over an endpoint, want 2", len(owner))
	}
	for _, subscription := range owner {
		if subscription.Endpoint == "https://push.example/alice-phone" && subscription.Threads {
			t.Error("the moved subscription kept the previous new-thread choice")
		}
	}

	// A disabled member receives no pushes, and enabling them restores it.
	if _, err := database.DisableUser(ctx, alice.ID, now); err != nil {
		t.Fatalf("DisableUser: %v", err)
	}
	if personal, err := database.ListPushSubscriptions(ctx, alice.ID); err != nil || len(personal) != 0 {
		t.Errorf("disabled alice has subscriptions %v, err %v", personal, err)
	}
	if _, err := database.EnableUser(ctx, alice.ID); err != nil {
		t.Fatalf("EnableUser: %v", err)
	}
	if personal, err := database.ListPushSubscriptions(ctx, alice.ID); err != nil || len(personal) != 1 {
		t.Errorf("re-enabled alice has subscriptions %v, err %v", personal, err)
	}
}

func TestPushSubscriptionRemovalRules(t *testing.T) {
	database := migratedTestDB(t)
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0).UTC()

	alice, err := database.CreateUser(ctx, "alice", "hash", false, nil, now)
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	bob, err := database.CreateUser(ctx, "bob", "hash", false, &alice.ID, now)
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	if err := database.SavePushSubscription(ctx, alice.ID, "https://push.example/alice", "key", "secret", false, now); err != nil {
		t.Fatalf("subscribe alice: %v", err)
	}

	// A member cannot remove another member's subscription.
	removed, err := database.DeletePushSubscription(ctx, bob.ID, "https://push.example/alice")
	if err != nil || removed {
		t.Fatalf("bob removed alice's subscription: removed %v, err %v", removed, err)
	}
	assertCount(t, database, `SELECT COUNT(*) FROM push_subscriptions WHERE user_id = ?`, alice.ID, 1)

	removed, err = database.DeletePushSubscription(ctx, alice.ID, "https://push.example/alice")
	if err != nil || !removed {
		t.Fatalf("alice removed her subscription: removed %v, err %v", removed, err)
	}
	assertCount(t, database, `SELECT COUNT(*) FROM push_subscriptions WHERE user_id = ?`, alice.ID, 0)
}

func TestEnsureVAPIDKeysCreatesOnceAndKeepsPair(t *testing.T) {
	database := migratedTestDB(t)
	ctx := context.Background()

	first, err := database.EnsureVAPIDKeys(ctx)
	if err != nil {
		t.Fatalf("first EnsureVAPIDKeys: %v", err)
	}
	if first.PublicKey == "" || first.PrivateKey == "" || first.PublicKey == first.PrivateKey {
		t.Fatalf("generated keys = %+v", first)
	}
	// The browser's applicationServerKey is an unpadded base64url P-256 point,
	// which is 65 bytes.
	public, err := base64.RawURLEncoding.DecodeString(first.PublicKey)
	if err != nil || len(public) != 65 {
		t.Errorf("public key decodes to %d bytes, err %v, want 65", len(public), err)
	}

	// The admin settings save writes its own keys only, so it must not
	// replace the pair that browsers already subscribed with.
	if err := database.SetSettings(ctx, Settings{ForumName: "Renamed", DiscordWebhooks: []string{"https://discord.com/api/webhooks/1/aaa"}}); err != nil {
		t.Fatalf("SetSettings: %v", err)
	}
	second, err := database.EnsureVAPIDKeys(ctx)
	if err != nil {
		t.Fatalf("second EnsureVAPIDKeys: %v", err)
	}
	if second != first {
		t.Errorf("keys changed between calls: %+v then %+v", first, second)
	}

	// A pair that lost one half is replaced whole, because the stored half
	// cannot be completed with a matching key.
	if _, err := database.Exec(`DELETE FROM settings WHERE key = ?`, settingVAPIDPrivateKey); err != nil {
		t.Fatalf("delete private key: %v", err)
	}
	repaired, err := database.EnsureVAPIDKeys(ctx)
	if err != nil {
		t.Fatalf("EnsureVAPIDKeys on a half-stored pair: %v", err)
	}
	if repaired.PublicKey == first.PublicKey || repaired.PrivateKey == "" {
		t.Errorf("half-stored pair was not replaced: %+v", repaired)
	}
}

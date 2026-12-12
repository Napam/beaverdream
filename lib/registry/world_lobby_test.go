package registry_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Napam/beaverdream/lib/registry"
)

// One vote per account per world: voting twice and removing a missing vote
// change nothing, the count covers every account, Mine is per reader, and the
// votes go with their world.
func TestWorldUpvotesToggleAndCount(t *testing.T) {
	ctx := context.Background()
	reg := newRegistry(t, &fakeClock{t: time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)})
	ada, err := reg.CreateIdentityWithPassword(ctx, "ada", "password-1", "Ada")
	if err != nil {
		t.Fatalf("create ada: %v", err)
	}
	bob, err := reg.CreateIdentityWithPassword(ctx, "bob", "password-2", "Bob")
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	ids := []string{"world-1", "world-2"}
	for _, id := range ids {
		if _, err := reg.CreateWorldRecord(ctx, id, "slug-"+id, ""); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}

	if err := reg.SetWorldUpvote(ctx, "world-1", ada.ID, false); err != nil {
		t.Fatalf("remove a missing vote: %v", err)
	}
	for range 2 {
		if err := reg.SetWorldUpvote(ctx, "world-1", ada.ID, true); err != nil {
			t.Fatalf("ada votes: %v", err)
		}
	}
	if err := reg.SetWorldUpvote(ctx, "world-1", bob.ID, true); err != nil {
		t.Fatalf("bob votes: %v", err)
	}

	votes, err := reg.GetWorldUpvotes(ctx, ids, ada.ID)
	if err != nil {
		t.Fatalf("read votes: %v", err)
	}
	if got := votes["world-1"]; got.Count != 2 || !got.Mine {
		t.Errorf("world-1 for ada = %+v, want 2 votes and mine", got)
	}
	if _, ok := votes["world-2"]; ok {
		t.Error("world-2 has votes it never got")
	}

	if err := reg.SetWorldUpvote(ctx, "world-1", ada.ID, false); err != nil {
		t.Fatalf("ada removes her vote: %v", err)
	}
	votes, err = reg.GetWorldUpvotes(ctx, ids, ada.ID)
	if err != nil {
		t.Fatalf("read votes after removal: %v", err)
	}
	if got := votes["world-1"]; got.Count != 1 || got.Mine {
		t.Errorf("world-1 for ada after removal = %+v, want 1 vote, not mine", got)
	}

	if err := reg.SetWorldUpvote(
		ctx,
		"missing",
		ada.ID,
		true,
	); !errors.Is(
		err,
		registry.ErrNotFound,
	) {
		t.Errorf("vote for a missing world = %v, want ErrNotFound", err)
	}
	if err := reg.SetWorldUpvote(
		ctx,
		"world-1",
		"missing",
		true,
	); !errors.Is(
		err,
		registry.ErrNotFound,
	) {
		t.Errorf("vote by a missing account = %v, want ErrNotFound", err)
	}

	if err := reg.DeleteWorldRecord(ctx, "world-1"); err != nil {
		t.Fatalf("delete world: %v", err)
	}
	if _, err := reg.CreateWorldRecord(ctx, "world-1", "slug-world-1", ""); err != nil {
		t.Fatalf("recreate world: %v", err)
	}
	votes, err = reg.GetWorldUpvotes(ctx, ids, bob.ID)
	if err != nil {
		t.Fatalf("read votes after the delete: %v", err)
	}
	if len(votes) != 0 {
		t.Errorf("votes after the world delete = %+v, want none", votes)
	}
}

// Post stats are unknown until written, then overwritten whole, and a zero
// last post time round-trips as zero.
func TestWorldPostStatsSetAndRead(t *testing.T) {
	ctx := context.Background()
	reg := newRegistry(t, &fakeClock{t: time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)})
	for _, id := range []string{"world-1", "world-2"} {
		if _, err := reg.CreateWorldRecord(ctx, id, "slug-"+id, ""); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	ids := []string{"world-1", "world-2"}

	stats, err := reg.GetWorldPostStats(ctx, ids)
	if err != nil {
		t.Fatalf("read before a write: %v", err)
	}
	if len(stats) != 0 {
		t.Fatalf("stats before a write = %+v, want none", stats)
	}

	lastPost := time.Date(2026, 5, 6, 1, 2, 3, 0, time.UTC)
	if err := reg.SetWorldPostStats(ctx, registry.WorldPostStats{
		WorldID: "world-1", PostCount: 5, LastPostAt: lastPost,
	}); err != nil {
		t.Fatalf("set stats: %v", err)
	}
	if err := reg.SetWorldPostStats(ctx, registry.WorldPostStats{WorldID: "world-2"}); err != nil {
		t.Fatalf("set empty stats: %v", err)
	}
	stats, err = reg.GetWorldPostStats(ctx, ids)
	if err != nil {
		t.Fatalf("read stats: %v", err)
	}
	if got := stats["world-1"]; got.PostCount != 5 || !got.LastPostAt.Equal(lastPost) {
		t.Errorf("world-1 = %+v, want 5 posts at %v", got, lastPost)
	}
	if got, ok := stats["world-2"]; !ok || got.PostCount != 0 || !got.LastPostAt.IsZero() {
		t.Errorf("world-2 = %+v (row %v), want a known zero row", got, ok)
	}

	if err := reg.SetWorldPostStats(ctx, registry.WorldPostStats{WorldID: "world-1"}); err != nil {
		t.Fatalf("reset stats: %v", err)
	}
	stats, err = reg.GetWorldPostStats(ctx, []string{"world-1"})
	if err != nil {
		t.Fatalf("read reset stats: %v", err)
	}
	if got := stats["world-1"]; got.PostCount != 0 || !got.LastPostAt.IsZero() {
		t.Errorf("world-1 after reset = %+v, want zero", got)
	}
}

// Any reader gets the display name and username of an active creator. A
// world with no creator or a disabled one is absent.
func TestWorldCreatorsSkipMissingAndDisabled(t *testing.T) {
	ctx := context.Background()
	reg := newRegistry(t, &fakeClock{t: time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)})
	admin := newAdmin(t, reg)
	ada, err := reg.CreateIdentityWithPassword(ctx, "ada", "password-1", "Ada L")
	if err != nil {
		t.Fatalf("create ada: %v", err)
	}
	bob, err := reg.CreateIdentityWithPassword(ctx, "bob", "password-2", "Bob")
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	worlds := map[string]string{"world-ada": ada.ID, "world-bob": bob.ID, "world-none": ""}
	for id, creator := range worlds {
		if _, err := reg.CreateWorldRecord(ctx, id, "slug-"+id, creator); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	if err := reg.DisableIdentity(ctx, admin.IdentityID, bob.ID); err != nil {
		t.Fatalf("disable bob: %v", err)
	}

	creators, err := reg.GetWorldCreators(ctx, []string{"world-ada", "world-bob", "world-none"})
	if err != nil {
		t.Fatalf("read creators: %v", err)
	}
	if got := creators["world-ada"]; got.DisplayName != "Ada L" || got.Username != "ada" {
		t.Errorf("world-ada creator = %+v, want Ada L / ada", got)
	}
	if got, ok := creators["world-bob"]; ok {
		t.Errorf("a disabled creator is readable: %+v", got)
	}
	if got, ok := creators["world-none"]; ok {
		t.Errorf("a world with no creator has one: %+v", got)
	}
}

// The lobby reads take any number of worlds, past SQLite's limit on bound
// parameters.
func TestLobbyReadsTakeManyWorlds(t *testing.T) {
	ctx := context.Background()
	reg := newRegistry(t, &fakeClock{t: time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)})
	ada, err := reg.CreateIdentityWithPassword(ctx, "ada", "password-1", "Ada")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.CreateWorldRecord(ctx, "world-1", "slug-1", ada.ID); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetWorldUpvote(ctx, "world-1", ada.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetWorldPostStats(ctx, registry.WorldPostStats{
		WorldID: "world-1", PostCount: 3,
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetWorldHealth(ctx, registry.WorldHealth{
		WorldID: "world-1", PageBytes: 7,
	}); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 40000)
	for i := range ids {
		ids[i] = fmt.Sprintf("missing-%d", i)
	}
	ids[len(ids)/2] = "world-1"

	votes, err := reg.GetWorldUpvotes(ctx, ids, ada.ID)
	if err != nil || votes["world-1"].Count != 1 || len(votes) != 1 {
		t.Errorf("upvotes = %v, %v; want one vote on world-1", votes, err)
	}
	stats, err := reg.GetWorldPostStats(ctx, ids)
	if err != nil || stats["world-1"].PostCount != 3 || len(stats) != 1 {
		t.Errorf("post stats = %v, %v; want 3 posts on world-1", stats, err)
	}
	creators, err := reg.GetWorldCreators(ctx, ids)
	if err != nil || creators["world-1"].DisplayName != "Ada" || len(creators) != 1 {
		t.Errorf("creators = %v, %v; want Ada for world-1", creators, err)
	}
	health, err := reg.GetWorldHealth(ctx, ids)
	if err != nil || health["world-1"].PageBytes != 7 || len(health) != 1 {
		t.Errorf("health = %v, %v; want 7 bytes on world-1", health, err)
	}
}

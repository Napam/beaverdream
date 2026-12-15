package handlers

import (
	"context"
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster"
)

func TestAuthorResolverCachesAndSkipsReplies(t *testing.T) {
	counts := map[string]int{}
	resolver := &authorResolver{
		names: make(map[string]string),
		lookup: func(_ context.Context, id string) string {
			counts[id]++
			return "name-" + id
		},
	}
	ctx := context.Background()
	for range 5 {
		if got := resolver.turnAuthor(ctx, webmaster.TurnPost, "dave"); got != "name-dave" {
			t.Fatalf("post author = %q, want the resolved name", got)
		}
	}
	if counts["dave"] != 1 {
		t.Errorf("lookups for dave = %d, want 1 cached lookup", counts["dave"])
	}
	if got := resolver.turnAuthor(ctx, webmaster.TurnReply, "Naps"); got != "Naps" {
		t.Errorf("reply author = %q, want it untouched", got)
	}
	if counts["Naps"] != 0 {
		t.Errorf("reply author performed %d lookups, want none", counts["Naps"])
	}
	if got := resolver.turnAuthor(ctx, webmaster.TurnChangeset, "dave"); got != "dave" {
		t.Errorf("changeset author = %q, want it untouched", got)
	}
}

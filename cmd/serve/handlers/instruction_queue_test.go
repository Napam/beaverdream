package handlers_test

import (
	"context"
	"net/url"
	"slices"
	"testing"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
)

// turnInstructions lists the stored turns oldest first, each as its
// instruction, or "post" for a turn that answered posts.
func turnInstructions(t *testing.T, queries *sqlc.Queries) []string {
	t.Helper()
	turns, err := queries.ListChangesets(context.Background(), 20)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	var got []string
	for _, turn := range slices.Backward(turns) {
		if turn.Body == "" {
			got = append(got, "post")
			continue
		}
		got = append(got, turn.Body)
	}
	return got
}

func TestInstructionsQueueBehindARunningTurn(t *testing.T) {
	h, queries := setup(t)

	release := h.LockChangesetsForTest()
	held, err := queries.CreatePost(context.Background(), sqlc.CreatePostParams{
		Author: "dave", Body: "mocknoop from a player",
	})
	if err != nil {
		t.Fatalf("create post: %v", err)
	}
	h.QueuePost(createdPostRow(held))
	for _, instruction := range []string{"mocknoop first", "mocknoop second"} {
		postAdmin(t, h.SendInstruction, "/admin/changeset",
			url.Values{"instruction": {instruction}})
	}
	if got := turnInstructions(t, queries); len(got) != 0 {
		t.Fatalf("turns ran while the world was busy: %q", got)
	}
	release()
	waitIdle(t, h)

	want := []string{"mocknoop first", "mocknoop second", "post"}
	if got := turnInstructions(t, queries); !slices.Equal(got, want) {
		t.Errorf("turns = %q, want %q", got, want)
	}
	turns, err := queries.ListChangesets(context.Background(), 20)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	for _, turn := range turns {
		if turn.Body != "" && turn.Author != "admin (admin)" {
			t.Errorf("turn %q is by %q, want the sender", turn.Body, turn.Author)
		}
	}
}

func TestResetDropsQueuedInstructions(t *testing.T) {
	h, queries := setup(t)

	release := h.LockChangesetsForTest()
	postAdmin(t, h.SendInstruction, "/admin/changeset",
		url.Values{"instruction": {"mockedit dropped"}, "also_post": {"1"}})
	reset := make(chan struct{})
	go func() {
		defer close(reset)
		postAdmin(t, h.ResetWorld, "/admin/reset", url.Values{})
	}()
	waitFor(t, "reset to drop the queue", h.IdleForTest)
	release()
	<-reset

	sendInstruction(t, h, url.Values{"instruction": {"mocknoop after"}})
	want := []string{"mocknoop after"}
	if got := turnInstructions(t, queries); !slices.Equal(got, want) {
		t.Errorf("turns = %q, want %q", got, want)
	}
}

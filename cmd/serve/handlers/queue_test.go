package handlers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
)

// A visitor's posts are never throttled: a second post right after the first
// still reaches the model, in the same turn or the next.
func TestQuickSecondPostFromTheSameVisitorReachesTheModel(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	for _, body := range []string{"mocknoop one", "mocknoop two"} {
		rec := postForm(t, h.CreatePost, "/posts", url.Values{"body": {body}})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("post %q: status = %d", body, rec.Code)
		}
	}
	posts, err := queries.ListPosts(ctx)
	if err != nil || len(posts) != 2 {
		t.Fatalf("posts = %d, err = %v, want both stored", len(posts), err)
	}
	waitFor(t, "a turn for each post", func() bool {
		for _, post := range posts {
			turn, err := queries.TurnForPost(ctx, post.ID)
			if err != nil || turn == 0 {
				return false
			}
		}
		return true
	})
}

// The cap keeps the newest post ids, whatever order the posts reached the
// queue in: a request stores its post before it queues it, so two concurrent
// posts can arrive crossed.
func TestBatchCapKeepsTheNewestPostsWhateverTheArrivalOrder(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	var rows []sqlc.CreatePostRow
	for i := range 12 {
		row, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   fmt.Sprintf("mocknoop post %d", i),
		})
		if err != nil {
			t.Fatalf("create post: %v", err)
		}
		rows = append(rows, row)
	}
	for i := len(rows) - 1; i >= 0; i-- {
		h.HoldPost(createdPostRow(rows[i]))
	}
	h.RunPending()

	runs, err := queries.ListChangesets(ctx, 5)
	if err != nil || len(runs) != 1 {
		t.Fatalf("turns = %d, err = %v, want one batch turn", len(runs), err)
	}
	triggers, err := queries.ListTriggerPosts(ctx, runs[0].ID)
	if err != nil {
		t.Fatalf("list triggers: %v", err)
	}
	if len(triggers) != 10 {
		t.Fatalf("triggers = %d, want the newest 10", len(triggers))
	}
	if triggers[0].ID != rows[2].ID || triggers[9].ID != rows[11].ID {
		t.Errorf("triggers run %d..%d, want %d..%d",
			triggers[0].ID, triggers[9].ID, rows[2].ID, rows[11].ID)
	}
}

// A queued post that still matches its stored row is answered.
func TestRunPendingAnswersAStoredPost(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	post, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
		Author: "dave",
		Body:   "make it pink",
	})
	if err != nil {
		t.Fatalf("create post: %v", err)
	}
	h.QueuePost(sqlc.Post(post))
	h.RunPending()

	waitFor(t, "the rewrite", func() bool {
		turns, err := queries.ListChangesets(ctx, 10)
		return err == nil && len(turns) == 1
	})
}

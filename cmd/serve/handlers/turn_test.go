package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

func TestModelFailureLeavesSiteAlone(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	before, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	rec := postForm(t, h.CreatePost, "/posts", url.Values{
		"author": {"dave"},
		"body":   {"mockfail"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}

	posts, err := queries.ListPosts(ctx)
	if err != nil {
		t.Fatalf("list posts: %v", err)
	}
	if len(posts) != 1 {
		t.Fatalf("post was lost: %d posts", len(posts))
	}

	waitFor(t, "the failed run", func() bool {
		runs, err := queries.ListChangesets(ctx, 10)
		return err == nil && len(runs) == 1 && runs[0].Status == "error"
	})

	after, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if after.ID != before.ID {
		t.Fatalf("version advanced on a failed changeset: %d -> %d", before.ID, after.ID)
	}

	runs, err := queries.ListChangesets(ctx, 10)
	if err != nil {
		t.Fatalf("list runs: %v", err)
	}
	if runs[0].ErrorText == "" {
		t.Error("failed run has no error text")
	}
}

// The whole point of the room log: the second turn can read what the first
// turn said and did, instead of starting from a bare snapshot.
func TestSecondTurnReadsTheFirst(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	first := postFormAs(t, h.CreatePost, "/posts", url.Values{
		"body": {"make it matrix"},
	}, "dave")
	if first.Code != http.StatusSeeOther {
		t.Fatalf("first post status = %d", first.Code)
	}
	waitFor(t, "the first rewrite", func() bool {
		site, err := queries.CurrentSite(ctx)
		return err == nil && site.ID > 1
	})

	turns, err := queries.ListChangesets(ctx, 10)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	if len(turns) != 1 || turns[0].Status != "changed" {
		t.Fatalf("first turn = %+v", turns)
	}
	if turns[0].Said == "" || turns[0].Changes == "" {
		t.Fatalf("first turn did not record its words or change: %+v", turns[0])
	}

	second := postFormAs(t, h.CreatePost, "/posts", url.Values{
		"body": {"make it pink"},
	}, "kit")
	if second.Code != http.StatusSeeOther {
		t.Fatalf("second post status = %d", second.Code)
	}
	waitFor(t, "the second rewrite", func() bool {
		turns, err := queries.ListChangesets(ctx, 10)
		return err == nil && len(turns) == 2 && turns[0].Status == "changed"
	})

	turns, err = queries.ListChangesets(ctx, 10)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	var messages []webmaster.Message
	if err := json.Unmarshal([]byte(turns[0].Messages), &messages); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	if len(messages) < 2 || messages[1].Role != "user" {
		t.Fatalf("second turn has no user prompt: %+v", messages)
	}
	prompt := messages[1].Content

	if !strings.Contains(prompt, "ROOM LOG AFTER THAT, oldest first:") {
		t.Errorf("second prompt has no room log:\n%s", prompt)
	}
	if strings.Index(prompt, "ROOM LOG AFTER THAT") < strings.Index(prompt, "CURRENT STYLESHEET:") {
		t.Errorf("the room log comes before the page:\n%s", prompt)
	}
	if !strings.Contains(prompt, "#1 dave: make it matrix") {
		t.Errorf("second prompt forgot the first post:\n%s", prompt)
	}
	want := `you (v2): "` + turns[1].Said + `"`
	if !strings.Contains(prompt, want) {
		t.Errorf("second prompt does not show the first turn %q:\n%s", want, prompt)
	}
	if !strings.Contains(prompt, "["+turns[1].Changes+"]") {
		t.Errorf("second prompt does not show what the first turn changed:\n%s", prompt)
	}
}

func TestNoopTurnIsKeptAndLeavesThePage(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	before, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"mocknoop please"}})

	waitFor(t, "the kept turn", func() bool {
		turns, err := queries.ListChangesets(ctx, 10)
		return err == nil && len(turns) == 1 && turns[0].Status == "kept"
	})
	after, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if after.ID != before.ID {
		t.Errorf("a kept turn wrote version %d", after.ID)
	}
}

// Notes are the webmaster's memory, not part of the page. A failed turn must
// carry them forward, including the turn row that starts empty.
func TestFailedTurnKeepsThePreviousNotes(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	if _, err := queries.CreateTurn(ctx, sqlc.CreateTurnParams{
		Kind:   webmaster.TurnChangeset,
		Author: "webmaster",
		Body:   "seed turn",
	}); err != nil {
		t.Fatalf("create turn: %v", err)
	}
	turns, err := queries.ListChangesets(ctx, 10)
	if err != nil || len(turns) != 1 {
		t.Fatalf("list turns: %v %+v", err, turns)
	}
	if err := queries.FinishTurn(ctx, sqlc.FinishTurnParams{
		Said:     "a good turn",
		Status:   "changed",
		Notes:    "dave promised to come back. kit owes me one.",
		Messages: "[]",
		ID:       turns[0].ID,
	}); err != nil {
		t.Fatalf("finish turn: %v", err)
	}

	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"mockfail"}})
	waitFor(t, "the failed turn", func() bool {
		turns, err := queries.ListChangesets(ctx, 10)
		return err == nil && len(turns) == 2 && turns[0].Status == "error"
	})

	notes, err := queries.LatestNotes(ctx)
	if err != nil {
		t.Fatalf("latest notes: %v", err)
	}
	if !strings.Contains(notes, "kit owes me one") {
		t.Errorf("failed turn wiped the notes: %q", notes)
	}
}

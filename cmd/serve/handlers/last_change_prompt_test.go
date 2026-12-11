package handlers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// promptOf reads the user prompt a finished turn sent the model.
func promptOf(t *testing.T, messagesJSON string) string {
	t.Helper()
	var messages []webmaster.Message
	if err := json.Unmarshal([]byte(messagesJSON), &messages); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	for _, message := range messages {
		if message.Role == "user" {
			return message.Content
		}
	}
	t.Fatal("the turn has no user prompt")
	return ""
}

// The prompt for a post right after a turn shows that turn's change: the
// version, its reason and the lines it added. The first turn answers the seed,
// so it gets none.
func TestSecondPromptCarriesTheLastChange(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	first := postFormAs(t, h.CreatePost, "/posts", url.Values{
		"body": {"mocksay"},
	}, "dave")
	if first.Code != http.StatusSeeOther {
		t.Fatalf("first post status = %d", first.Code)
	}
	var changed sqlc.SiteVersion
	waitFor(t, "the first rewrite", func() bool {
		site, err := queries.CurrentSite(ctx)
		if err != nil || site.ID <= 1 {
			return false
		}
		changed = site
		return true
	})

	second := postFormAs(t, h.CreatePost, "/posts", url.Values{
		"body": {"mocknoop"},
	}, "kit")
	if second.Code != http.StatusSeeOther {
		t.Fatalf("second post status = %d", second.Code)
	}
	waitFor(t, "the second turn", func() bool {
		turns, err := queries.ListChangesets(ctx, 10)
		return err == nil && len(turns) == 2 && turns[0].Status == "kept"
	})

	turns, err := queries.ListChangesets(ctx, 10)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	prompt := promptOf(t, turns[0].Messages)
	for _, want := range []string{
		"LAST CHANGE:",
		fmt.Sprintf("version %d", changed.ID),
		`"said it first, then edited"`,
		"+h1{color:#c00}",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the second prompt is missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "refused") {
		t.Errorf("a version with no refused writes got refusal lines:\n%s", prompt)
	}
	if strings.Index(prompt, "LAST CHANGE:") < strings.Index(prompt, "NEW POST") {
		t.Errorf("the last change comes before the new post:\n%s", prompt)
	}

	firstPrompt := promptOf(t, turns[1].Messages)
	if strings.Contains(firstPrompt, "LAST CHANGE:") {
		t.Errorf("the seed turn got a last change section:\n%s", firstPrompt)
	}
}

// A turn four changes deep carries the three newest model changes, newest
// first. The seed is not a model attempt, so it is not an entry.
func TestPromptListsThreeRecentChanges(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	var changes []int64
	for i := 1; i <= 4; i++ {
		rec := postFormAs(t, h.CreatePost, "/posts", url.Values{
			"body": {"mocksay"},
		}, "dave")
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("post %d status = %d", i, rec.Code)
		}
		want := int64(i + 1)
		waitFor(t, fmt.Sprintf("change %d", i), func() bool {
			site, err := queries.CurrentSite(ctx)
			return err == nil && site.ID == want
		})
		changes = append(changes, want)
	}

	turns, err := queries.ListChangesets(ctx, 10)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	prompt := promptOf(t, turns[0].Messages)
	newest, middle, oldest := -1, -1, -1
	for _, id := range changes {
		at := strings.Index(prompt, fmt.Sprintf("version %d,", id))
		switch id {
		case changes[2]:
			newest = at
		case changes[1]:
			middle = at
		case changes[0]:
			oldest = at
		}
	}
	if newest < 0 || middle < newest || oldest < middle {
		t.Errorf("the three changes are not newest first (%d, %d, %d):\n%s",
			newest, middle, oldest, prompt)
	}
	if strings.Contains(prompt, "version 1,") {
		t.Errorf("the seed showed as a change:\n%s", prompt)
	}
}

// Refused journal and state writes on the current version are named with their
// counts, most frequent first and five at most.
func TestPromptNamesRefusedWrites(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	first := postFormAs(t, h.CreatePost, "/posts", url.Values{
		"body": {"mocksay"},
	}, "dave")
	if first.Code != http.StatusSeeOther {
		t.Fatalf("first post status = %d", first.Code)
	}
	var changed sqlc.SiteVersion
	waitFor(t, "the first rewrite", func() bool {
		site, err := queries.CurrentSite(ctx)
		if err != nil || site.ID <= 1 {
			return false
		}
		changed = site
		return true
	})

	bump := func(kind, key string, n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			err := queries.BumpVersionStat(ctx, sqlc.BumpVersionStatParams{
				VersionID: changed.ID,
				Kind:      kind,
				Key:       key,
			})
			if err != nil {
				t.Fatalf("bump %s %s: %v", kind, key, err)
			}
		}
	}
	for i := 1; i <= 6; i++ {
		bump("journal_refused", fmt.Sprintf("j%d:slow", i), i)
	}
	bump("state_refused", "gold:not enough", 7)
	bump("load", "", 1)

	second := postFormAs(t, h.CreatePost, "/posts", url.Values{
		"body": {"mocknoop"},
	}, "kit")
	if second.Code != http.StatusSeeOther {
		t.Fatalf("second post status = %d", second.Code)
	}
	waitFor(t, "the second turn", func() bool {
		turns, err := queries.ListChangesets(ctx, 10)
		return err == nil && len(turns) == 2 && turns[0].Status == "kept"
	})

	turns, err := queries.ListChangesets(ctx, 10)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	prompt := promptOf(t, turns[0].Messages)
	for _, want := range []string{
		"refused 7x: gold:not enough",
		"refused 6x: j6:slow",
		"refused 5x: j5:slow",
		"refused 4x: j4:slow",
		"refused 3x: j3:slow",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt is missing %q:\n%s", want, prompt)
		}
	}
	for _, unwanted := range []string{"j2:slow", "j1:slow"} {
		if strings.Contains(prompt, unwanted) {
			t.Errorf("a refusal outside the top five was shown (%q):\n%s", unwanted, prompt)
		}
	}
}

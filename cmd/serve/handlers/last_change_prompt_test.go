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
	if strings.Index(prompt, "LAST CHANGE:") < strings.Index(prompt, "NEW POST") {
		t.Errorf("the last change comes before the new post:\n%s", prompt)
	}

	firstPrompt := promptOf(t, turns[1].Messages)
	if strings.Contains(firstPrompt, "LAST CHANGE:") {
		t.Errorf("the seed turn got a last change section:\n%s", firstPrompt)
	}
}

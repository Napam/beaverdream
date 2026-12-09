package handlers_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// A say whose text is not a string is rejected by the tool, so the popup must
// not quote any part of it.
func TestProgressStreamQuotesOnlyStringSpeech(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("post", []string{"Quincy"})
	h.SetDraftForTest(webmaster.Draft{Calls: []webmaster.ToolCall{
		{Name: "say", Arguments: `{"text":{"notes":"OBJECTMARK"}}`},
	}})
	event := openProgress(t, h, true).next(t, []string{`id="bd-progress"`, `class="bd-pg-step`})
	if strings.Contains(event.data, "OBJECTMARK") {
		t.Errorf("the panel quoted a non-string say: %s", event.data)
	}
}

// A rejected say never reached the room, so no finished round quotes it.
func TestProgressStreamSkipsARejectedSay(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("post", []string{"Quincy"})
	h.AddRunMessageForTest(webmaster.Message{
		Role: "assistant",
		ToolCalls: []webmaster.ToolCall{
			{
				Name:      "say",
				Arguments: `{"text":"REJECTEDMARK"}`,
				Result:    "rejected: already said something",
			},
		},
	})
	event := openProgress(t, h, true).next(t, []string{`id="bd-progress"`})
	if strings.Contains(event.data, "REJECTEDMARK") {
		t.Errorf("the panel quoted a rejected say: %s", event.data)
	}
}

// The live thinking tail and the stored reason go through the same redaction.
func TestProgressStreamRedactsTheThinkingTail(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("post", []string{"Quincy"})
	h.SetDraftForTest(webmaster.Draft{
		Reasoning: `I will call https://internal.example/x with Bearer abcdefghijklmnop ` +
			`and {"password":"first second third"} now`,
	})
	event := openProgress(t, h, true).next(t, []string{`class="bd-pg-think"`})
	for _, leaked := range []string{"internal.example", "abcdefghijklmnop", "second", "third"} {
		if strings.Contains(event.data, leaked) {
			t.Errorf("the thinking tail carried %q: %s", leaked, event.data)
		}
	}
}

// A quoted credential with spaces is redacted whole.
func TestProgressReasonRedactsQuotedValues(t *testing.T) {
	h, _ := setup(t)
	if err := h.ExecForTest(context.Background(),
		`INSERT INTO turns (kind, status, error_text) VALUES ('changeset', 'error', `+
			`'provider said {"password":"first second third"} and secret = "a b c"')`); err != nil {
		t.Fatalf("seed turn: %v", err)
	}
	event := openProgress(t, h, true).next(t, []string{`data-phase="idle"`, "provider said"})
	for _, leaked := range []string{"first", "second", "third", "a b c"} {
		if strings.Contains(event.data, `>`+leaked) ||
			strings.Contains(event.data, " "+leaked+" ") {
			t.Errorf("the panel carried %q: %s", leaked, event.data)
		}
	}
}

// A link or bearer token at the end of a quoted value must not leave the rest
// of the value showing.
func TestProgressReasonRedactsQuotedValuesEndingInALink(t *testing.T) {
	h, _ := setup(t)
	if err := h.ExecForTest(context.Background(),
		`INSERT INTO turns (kind, status, error_text) VALUES ('changeset', 'error', `+
			`'oops password="HEADMARK https://x.example/TAILMARK" and token: "TWOMARK Bearer ENDMARK" done')`); err != nil {
		t.Fatalf("seed turn: %v", err)
	}
	event := openProgress(t, h, true).next(t, []string{`data-phase="idle"`, "oops"})
	for _, leaked := range []string{"HEADMARK", "TAILMARK", "TWOMARK", "ENDMARK", "x.example"} {
		if strings.Contains(event.data, leaked) {
			t.Errorf("the panel carried %q: %s", leaked, event.data)
		}
	}
}

// A silent turn's said is the model's raw prose, and no stored said of a
// failed turn is shown.
func TestProgressReasonHidesProseOfSilentTurns(t *testing.T) {
	h, _ := setup(t)
	if err := h.ExecForTest(
		context.Background(),
		`INSERT INTO turns (kind, status, said) VALUES ('changeset', 'silent', 'SILENTPROSEMARK')`,
	); err != nil {
		t.Fatalf("seed turn: %v", err)
	}
	event := openProgress(t, h, true).next(t, []string{`data-phase="idle"`, "silent"})
	if strings.Contains(event.data, "SILENTPROSEMARK") {
		t.Errorf("the panel showed a silent turn's prose: %s", event.data)
	}
}

// A provider error that mentions the stop words is still a failure with Retry.
func TestAProviderErrorMentioningAStopIsStillAFailure(t *testing.T) {
	h, _ := setup(t)
	if err := h.ExecForTest(context.Background(),
		`INSERT INTO turns (kind, status, error_text) VALUES ('changeset', 'error', `+
			`'upstream: request stopped by admin proxy')`); err != nil {
		t.Fatalf("seed turn: %v", err)
	}
	event := openProgress(t, h, true).next(t, []string{`data-phase="idle"`})
	if !strings.Contains(event.data, "failed") {
		t.Errorf("a provider error was shown as a stop: %s", event.data)
	}
}

// The busy patch of the live stream carries the cross when the page opens on a
// failed turn, and swaps it for the spinner while the retry runs.
func TestLiveStreamPatchesTheCrossAndTheSpinner(t *testing.T) {
	h, queries, failing := failingModel(t)
	failedPostTurn(t, h, queries)
	live := openLive(t, h, cursor{Version: currentVersion(t, queries)})
	live.next(t, []string{`id="bd-progress-btn"`, "the last update failed"})

	failing.Store(false)
	retry(t, h)
	live.next(t, []string{`id="bd-progress-btn"`, "what the webmaster is doing"})
	live.next(t, []string{`id="bd-progress-btn"`, "what the webmaster did"}, "failed")
	for _, event := range live.seen {
		if strings.Contains(event.data, "SECRETMODELERROR") {
			t.Errorf("the live stream carried error text: %+v", event)
		}
	}
}

// An open idle panel after a failed post turn offers Retry and keeps the error
// in the failed turn's row; the page's live stream never carries it.
func TestProgressPanelOffersRetryAfterAFailedTurn(t *testing.T) {
	h, queries, _ := failingModel(t)
	failedPostTurn(t, h, queries)
	event := openProgress(
		t,
		h,
		true,
	).next(t, []string{`data-phase="idle"`, `id="bd-progress-retry"`})
	if !strings.Contains(event.data, "500 Internal Server Error") {
		t.Errorf("the failed turn's row is missing its error: %s", event.data)
	}
}

// A failed admin instruction shows the failure but no Retry, and a player
// cannot retry it through the route.
func TestAdminInstructionFailureOffersPlayersNoRetry(t *testing.T) {
	h, queries, _ := failingModel(t)
	postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{"instruction": {"ADMINSECRET"}})
	waitFor(t, "the admin turn to fail", func() bool {
		turns, err := queries.ListChangesets(context.Background(), 5)
		return err == nil && len(turns) == 1 && turns[0].Status == "error"
	})
	event := openProgress(t, h, true).next(t, []string{`data-phase="idle"`, "did not go through"})
	if strings.Contains(event.data, `id="bd-progress-retry"`) ||
		strings.Contains(event.data, "ADMINSECRET") {
		t.Errorf("an admin failure offered a retry or leaked its text: %s", event.data)
	}
	if !strings.Contains(indexBody(t, h), "bd-pg-cross") {
		t.Error("the shell does not show the cross after a failed admin turn")
	}
	if rec := retry(t, h); rec.Code != http.StatusForbidden {
		t.Errorf("a player retry of an admin turn = %d, want 403", rec.Code)
	}
	if h.HasWorkForTest() {
		t.Error("the refused retry queued work")
	}
}

// A provider error that carries a credential assignment reaches the popup
// without the value.
func TestProgressPanelRedactsCredentialAssignmentsInErrors(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	turn, err := queries.StartTurn(ctx, sqlc.StartTurnParams{Kind: "changeset", Author: "dave"})
	if err != nil {
		t.Fatalf("start turn: %v", err)
	}
	if err := queries.FailTurn(ctx, sqlc.FailTurnParams{
		ErrorText: `bad request api_key=abcdefghijklmnop token: qrstuvwxyz123456 password=hunter2hunter2`,
		ID:        turn.ID,
	}); err != nil {
		t.Fatalf("fail turn: %v", err)
	}
	event := openProgress(t, h, true).next(t, []string{`data-phase="idle"`, "bad request"})
	for _, leaked := range []string{"abcdefghijklmnop", "qrstuvwxyz123456", "hunter2hunter2"} {
		if strings.Contains(event.data, leaked) {
			t.Errorf("the panel carried %q: %s", leaked, event.data)
		}
	}
}

// A turn an admin stopped is not a failure: no cross, no Retry.
func TestAStoppedTurnShowsNoCrossAndNoRetry(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	turn, err := queries.StartTurn(ctx, sqlc.StartTurnParams{Kind: "changeset", Author: "dave"})
	if err != nil {
		t.Fatalf("start turn: %v", err)
	}
	if err := queries.FailTurn(
		ctx,
		sqlc.FailTurnParams{ErrorText: "stopped by admin", ID: turn.ID},
	); err != nil {
		t.Fatalf("fail turn: %v", err)
	}
	if strings.Contains(indexBody(t, h), "bd-pg-cross") {
		t.Error("a stopped turn shows the cross")
	}
	event := openProgress(t, h, true).next(t, []string{`data-phase="idle"`, "stopped"})
	if strings.Contains(event.data, "did not go through") ||
		strings.Contains(event.data, `id="bd-progress-retry"`) {
		t.Errorf("a stopped turn offered a retry: %s", event.data)
	}
	if rec := retry(t, h); rec.Code != http.StatusConflict {
		t.Errorf("retry of a stopped turn = %d, want 409", rec.Code)
	}
}

// An admin viewer's panel links the world's admin page, through every patch.
// A player's stream never carries an admin URL.
func TestProgressPanelLinksTheAdminPageForAdminsOnly(t *testing.T) {
	h, _ := setup(t)
	want := "/admin/worlds/" + h.WorldForTest().Slug

	admin := openProgressAs(t, h, true, true)
	event := admin.next(t, []string{`id="bd-progress"`, `class="bd-pg-admin"`, want})
	if !strings.Contains(event.data, `target="_blank" rel="noopener"`) {
		t.Errorf("the admin link does not open in a new tab: %s", event.data)
	}
	h.BeginRunForTest("post", []string{"Quincy"})
	admin.next(t, []string{`id="bd-progress"`, `class="bd-pg-admin"`, want})

	player := openProgressAs(t, h, true, false)
	h.AddRunMessageForTest(webmaster.Message{Role: "assistant"})
	event = player.next(t, []string{`id="bd-progress"`})
	if strings.Contains(event.data, "/admin") || strings.Contains(event.data, "bd-pg-admin") {
		t.Errorf("a player's panel carries the admin link: %s", event.data)
	}
}

// A signed-out request gets 204 only on the two progress routes. Other play
// endpoints keep their answers even when their last segment is "progress".
func TestAnonymousProgressRoutesAnswer204OnlyOnTheirOwnPaths(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	b := in.newBrowser(t)

	for _, target := range []string{"/worlds/heroes/progress"} {
		resp := b.get(in.playURLFor(target))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("GET %s = %d, want 204", target, resp.StatusCode)
		}
	}
	for _, target := range []string{"/worlds/heroes/state/progress", "/worlds/heroes/journal/progress"} {
		resp := b.get(in.playURLFor(target))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s = %d, want 401", target, resp.StatusCode)
		}
	}
	resp := b.get(in.playURLFor("/worlds/progress/"))
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNoContent {
		t.Error("a world named progress got 204 instead of the gate")
	}
}

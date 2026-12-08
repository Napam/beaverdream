package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/lib/registry"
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

// The Retry button names the turn it was drawn for; a click for an older
// failure is refused.
func TestRetryRefusesAStaleTurn(t *testing.T) {
	h, queries, failing := failingModel(t)
	failed := failedPostTurn(t, h, queries)
	event := openProgress(t, h, true).next(t, []string{`id="bd-progress-retry"`})
	if !strings.Contains(event.data, "/progress/retry?turn="+strconv.FormatInt(failed.ID, 10)) {
		t.Fatalf("the retry button does not name its turn: %s", event.data)
	}
	failing.Store(false)
	req := httptest.NewRequest(
		http.MethodPost,
		"/progress/retry?turn="+strconv.FormatInt(failed.ID+1000, 10),
		nil,
	)
	rec := httptest.NewRecorder()
	h.RetryProgress(rec, withIdentity(req, "dave"))
	if rec.Code != http.StatusConflict || h.HasWorkForTest() {
		t.Errorf(
			"stale retry = %d, work = %v, want 409 and nothing queued",
			rec.Code,
			h.HasWorkForTest(),
		)
	}
}

// A retry is charged to the posters of the failed turn, so a poster over
// budget blocks it whoever clicks.
func TestRetryChecksTheBudgetOfThePosters(t *testing.T) {
	h, queries, failing := failingModel(t)
	failedPostTurn(t, h, queries)
	failing.Store(false)
	h.SetBudgetForTest(registry.Budget{Identity: 1, Global: 1000})
	if err := h.RegistryForTest().
		RecordUsage(context.Background(), "dave", h.WorldForTest().ID, 1, 1); err != nil {
		t.Fatalf("seed usage: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/progress/retry", nil)
	rec := httptest.NewRecorder()
	h.RetryProgress(rec, withIdentity(req, "erin"))
	if rec.Code != http.StatusTooManyRequests || h.HasWorkForTest() {
		t.Errorf("retry = %d, work = %v, want 429 and nothing queued", rec.Code, h.HasWorkForTest())
	}
}

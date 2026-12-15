package handlers

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Napam/beaverdream/lib/webmaster"
)

func testProgressHandlers() *Handlers {
	return &Handlers{
		hub:    newHub(),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		wake:   make(chan struct{}, 1),
		stop:   make(chan struct{}),
		now:    time.Now,
	}
}

func TestPublicProgressIsBuiltOnceAndReadsOnlySpeech(t *testing.T) {
	h := testProgressHandlers()
	h.beginRun("post", []string{"dave"})
	h.addRunMessage(webmaster.Message{
		Role:  "assistant",
		Stats: &webmaster.RoundStats{Elapsed: time.Second},
		ToolCalls: []webmaster.ToolCall{
			{
				Name:      "edit",
				Arguments: `{"css":"EDITSECRET","old":"x"}`,
				Result:    "ok",
			},
			{Name: "say", Arguments: `{"text":"hello"}`, Result: "ok"},
			{
				Name:      "done",
				Arguments: `{"reason":"REASON","notes":"NOTES","reply":"bye"}`,
				Result:    "ok",
			},
		},
	})
	h.setDraft(webmaster.Draft{
		Reasoning: "LIVE-THINKING",
		Calls: []webmaster.ToolCall{
			{Name: "edit", Arguments: `{"css":"DRAFTSECRET"}`},
			{Name: "say", Arguments: `{"text":"half a sentence"}`},
		},
	})

	progress, busy := h.publicProgress()
	if !busy {
		t.Fatal("a running turn reported not busy")
	}
	if progress.Phase != "writing" {
		t.Errorf("phase = %q, want writing", progress.Phase)
	}
	rendered := renderProgressForTest(progress)
	for _, want := range []string{"Naps replied", "hello", "bye", "half a sentence", "LIVE-THINKING"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("projection is missing %q: %s", want, rendered)
		}
	}
	for _, leaked := range []string{
		"EDITSECRET", "DRAFTSECRET", "REASON", "NOTES", "old",
	} {
		if strings.Contains(rendered, leaked) {
			t.Errorf("projection carried %q: %s", leaked, rendered)
		}
	}

	// The cached finished rounds survive a projection rebuild even when the
	// raw message list is gone; only the cached label and speech are read.
	h.liveMu.Lock()
	h.running.Messages = nil
	h.running.publicDirty = true
	h.running.publicSet = false
	h.liveMu.Unlock()
	rebuilt, _ := h.publicProgress()
	if got := renderProgressForTest(rebuilt); !strings.Contains(got, "Naps replied") ||
		!strings.Contains(got, "hello") || !strings.Contains(got, "bye") {
		t.Errorf("rebuilt projection lost cached finished speech: %s", got)
	}
	h.liveMu.Lock()
	h.running = nil
	h.liveMu.Unlock()
}

// The redacted reasoning tail is cached while reasoning is unchanged, so
// streaming tool arguments do not rescan it on every dirty refresh.
func TestPublicProgressCachesThinkingWhenReasoningIsUnchanged(t *testing.T) {
	h := testProgressHandlers()
	h.beginRun("post", []string{"dave"})
	reasoning := "prefix sk-1234567890abcdef tail"
	h.setDraft(webmaster.Draft{
		Reasoning: reasoning,
		Calls:     []webmaster.ToolCall{{Name: "edit", Arguments: `{"css":"x"}`}},
	})
	progress, _ := h.publicProgress()
	rendered := renderProgressForTest(progress)
	if strings.Contains(rendered, "sk-1234567890abcdef") {
		t.Errorf("live thinking leaked a key: %s", rendered)
	}
	if !strings.Contains(rendered, "prefix [redacted] tail") {
		t.Errorf("live thinking = %s, want redacted text", rendered)
	}

	h.liveMu.Lock()
	h.running.public.thinking = "CACHED-TAIL"
	h.running.public.reasoningRound = h.running.Round
	h.running.public.reasoningRunes = len(reasoning)
	h.running.publicDirty = true
	h.liveMu.Unlock()
	h.setDraft(webmaster.Draft{
		Reasoning: reasoning,
		Calls:     []webmaster.ToolCall{{Name: "say", Arguments: `{"text":"new"}`}},
	})
	cached, _ := h.publicProgress()
	if got := renderProgressForTest(cached); !strings.Contains(got, "CACHED-TAIL") {
		t.Errorf("argument-only draft update rescanned reasoning: %s", got)
	}

	h.setDraft(webmaster.Draft{
		Reasoning: reasoning + " more",
		Calls:     []webmaster.ToolCall{{Name: "say", Arguments: `{"text":"new"}`}},
	})
	updated, _ := h.publicProgress()
	got := renderProgressForTest(updated)
	if strings.Contains(got, "CACHED-TAIL") || !strings.Contains(got, "more") {
		t.Errorf("changed reasoning did not refresh the tail: %s", got)
	}
	h.liveMu.Lock()
	h.running = nil
	h.liveMu.Unlock()
}

func renderProgressForTest(progress webmaster.Progress) string {
	var b strings.Builder
	b.WriteString(progress.Phase)
	for _, round := range progress.Rounds {
		b.WriteString("|" + round.Label + ":" + round.Phase)
		b.WriteString(strings.Join(round.Texts, ","))
		b.WriteString(round.Thinking)
	}
	return b.String()
}

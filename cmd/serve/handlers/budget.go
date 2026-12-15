package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// Budget reports today's token use for the play session's identity and the
// configured limits. It never calls the model and never writes.
func (h *Handlers) Budget(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	if p == nil {
		writeStateError(w, http.StatusUnauthorized, "sign in to play")
		return
	}
	used, limit := int64(0), int64(0)
	if h.reg != nil {
		status, err := h.reg.BudgetStatus(r.Context(), p.IdentityID, h.effectiveBudget(r.Context()))
		if err != nil {
			h.logger.Error("Failed to read the budget", slog.Any("error", err))
			writeStateError(w, http.StatusInternalServerError, "could not read the budget")
			return
		}
		used, limit = status.IdentityUsed, status.IdentityLimit
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(struct {
		Used  int64 `json:"used"`
		Limit int64 `json:"limit"`
	}{Used: used, Limit: limit})
}

// recordUsage charges a finished post turn to the distinct identities that
// wrote the batch. It runs after the version and turn are committed. Admin
// instruction turns write nothing, and the registry skips admin shares. A
// failed turn that still stored its row is charged too, so a model that keeps
// failing cannot spend free tokens.
func (h *Handlers) recordUsage(
	ctx context.Context,
	origin string,
	triggers []sqlc.Post,
	turnID int64,
	res webmaster.Result,
) {
	world := h.worldInfo()
	if h.reg == nil || origin == "admin" || origin == autoRepairOrigin || world.ID == "" {
		return
	}
	ids := postAuthorIDs(triggers)
	if len(ids) == 0 {
		return
	}
	var tokens int64
	for _, round := range res.Rounds {
		tokens += round.PromptTokens + round.CompletionTokens
	}
	if tokens <= 0 {
		return
	}
	chargeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := h.reg.RecordBatchUsage(chargeCtx, world.ID, tokens, ids, turnID); err != nil {
		h.logger.Error("Failed to charge turn usage",
			slog.Int64("turn_id", turnID),
			slog.Int64("tokens", tokens),
			slog.Any("error", err),
		)
	}
}

// promptCharge is what the provider reported for a finished turn's first
// request: the prompt tokens it charged and the complete request runes that
// prompt held, tools and framing included. Both are zero when nothing was
// reported, and then the rune estimate decides.
type promptCharge struct {
	tokens int64
	runes  int64
}

// promptChargeFromRounds reads the first attempted round's charge. Later
// rounds carry tool results and reasoning and must not stand in for the
// initial request when the first round reported no usage; a missing first
// charge leaves the fallback estimate to decide.
func promptChargeFromRounds(rounds []webmaster.RoundStats) promptCharge {
	if len(rounds) == 0 {
		return promptCharge{}
	}
	first := rounds[0]
	if first.PromptTokens <= 0 || first.Trace == nil || first.Trace.PromptRunes <= 0 {
		return promptCharge{}
	}
	return promptCharge{
		tokens: first.PromptTokens,
		runes:  int64(first.Trace.PromptRunes),
	}
}

func (c promptCharge) measured() bool {
	return c.tokens > 0 && c.runes > 0
}

// tokensFor turns a rune count into tokens with the charge's measured ratio
// when the provider reported one, and the four-runes-per-token estimate
// otherwise. The unit it used rides along for the compaction log.
func (c promptCharge) tokensFor(runes int64) (int64, string) {
	if runes <= 0 {
		return 0, "rune estimate"
	}
	if c.measured() {
		return (runes*c.tokens + c.runes - 1) / c.runes, "reported prompt tokens"
	}
	return runes / 4, "rune estimate"
}

// estimatePromptTokens predicts the complete next request from the measured
// initial request, adjusting for the page change and for history removed by
// compaction. Without a measurement it adds the fixed prompt overhead to the
// history and page and divides by four runes per token.
func estimatePromptTokens(
	charge promptCharge,
	overheadRunes, historyRunes, pageRunes, baseHistoryRunes, basePageRunes int64,
) (int64, string) {
	if charge.measured() {
		runes := charge.runes + (pageRunes - basePageRunes) + (historyRunes - baseHistoryRunes)
		if runes < 1 {
			runes = 1
		}
		return (runes*charge.tokens + charge.runes - 1) / charge.runes, "reported prompt tokens"
	}
	runes := overheadRunes + historyRunes + pageRunes
	if runes < 1 {
		runes = 1
	}
	return runes / 4, "rune estimate"
}

// utcDayStart is the timestamp the "today" changeset count starts from.
func utcDayStart() string {
	return time.Now().UTC().Format("2006-01-02T00:00:00.000Z")
}

// effectiveBudget returns the daily budgets a check runs under: a stored
// setting wins (including a stored 0, unlimited), else the configured env
// budget. A failed read is logged and falls back to the configured budget.
func (h *Handlers) effectiveBudget(ctx context.Context) registry.Budget {
	budget := h.budget
	if h.reg == nil {
		return budget
	}
	if v, ok, err := h.reg.DailyTokensIdentity(ctx); err != nil {
		h.logger.Error("Failed to read the per-identity budget", slog.Any("error", err))
	} else if ok {
		budget.Identity = v
	}
	if v, ok, err := h.reg.DailyTokensGlobal(ctx); err != nil {
		h.logger.Error("Failed to read the global budget", slog.Any("error", err))
	} else if ok {
		budget.Global = v
	}
	return budget
}

// budgetRefused answers an over-budget post. Datastar and JSON callers get a
// 429 with reason budget; a plain form gets the typed text back in a small
// app-owned page, without a world render, so a reload does not lose it.
func (h *Handlers) budgetRefused(w http.ResponseWriter, r *http.Request, body string) {
	if isDatastar(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": false, "reason": "budget", "error": "no tokens left today",
		})
		return
	}
	if wantsHTML(r) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusTooManyRequests)
		action := h.basePath() + "/posts"
		_, _ = fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>out of tokens</title>
<main style="max-width:48rem;margin:2rem auto;font:16px system-ui;padding:0 1rem">
<p>No tokens are left for today. Your message was not posted.</p>
<form method="post" action="%s"><textarea name="body" rows="4" style="width:100%%">%s</textarea>
<p><button type="submit">try again</button></p></form>
<p><a href="%s/">back to the world</a></p></main>`,
			html.EscapeString(action), html.EscapeString(body),
			html.EscapeString(h.basePath()))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok": false, "reason": "budget", "error": "no tokens left today",
	})
}

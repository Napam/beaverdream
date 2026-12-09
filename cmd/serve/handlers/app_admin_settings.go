package handlers

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/web/pages"
	"github.com/starfederation/datastar-go/datastar"
)

// overrideOn reports one field's toggle from a settings post. The form
// always submits field_override_present=1 and submits field_override=1 only
// when checked. A post without the marker is a legacy client and keeps the
// old save behavior (toggle on).
func overrideOn(r *http.Request, field string) bool {
	if _, present := r.PostForm[field+"_override_present"]; !present {
		return true
	}
	return r.PostFormValue(field+"_override") == "1"
}

// SetLimits saves the compaction budget when its override is on, or clears
// the row when it is off so the default applies again. The page cap and the
// room log budget follow from it.
func (a *App) SetLimits(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	p := principalFrom(r)
	var err error
	if !overrideOn(r, "tokens") {
		err = a.reg.ClearCompactAfterTokens(r.Context(), p.IdentityID)
	} else {
		tokens, parseErr := strconv.Atoi(strings.TrimSpace(r.PostFormValue("tokens")))
		if parseErr != nil {
			err = registry.ErrCompactAfterTokensRange
		} else {
			err = a.reg.SetCompactAfterTokens(r.Context(), p.IdentityID, tokens)
		}
	}
	switch {
	case errors.Is(err, registry.ErrCompactAfterTokensRange):
		a.settingsAnswer(w, r, fmt.Sprintf(
			"enter a whole number of tokens from %d to %d.",
			registry.MinCompactAfterTokens, registry.MaxCompactAfterTokens,
		))
		return
	case err != nil:
		a.logger.Error("Failed to change the compaction budget", slog.Any("error", err))
		a.settingsAnswer(w, r, "could not change the limits")
		return
	}
	a.logger.Info("Compaction budget changed", slog.String("identity_id", p.IdentityID))
	a.settingsAnswer(w, r, "")
}

// envTurnDefaults are the env values behind the turn cards: Config first,
// then the runner the app builds worlds with.
func (a *App) envTurnDefaults() (rounds, output int, effort, model string) {
	rounds, output = a.cfg.Config.TurnMaxRounds, a.cfg.Config.MaxOutputTokens
	effort, effortSet := a.cfg.Config.ReasoningEffort, a.cfg.Config.ReasoningEffortSet
	if runner := a.newRunner(); runner != nil {
		model = runner.Model()
		if rounds == 0 {
			rounds = runner.MaxRounds()
		}
		if !effortSet {
			effort = runner.Effort()
		}
	}
	if output == 0 {
		output = webmaster.DefaultMaxOutputTokens()
	}
	return rounds, output, effort, model
}

// fillSettingsView reads the stored budget, turn and effort settings for the
// settings tab. A failed read is logged and the env value shows.
func (a *App) fillSettingsView(r *http.Request, view *pages.AppView) {
	ctx := r.Context()
	budgets := pages.AppBudgets{
		Identity:    a.cfg.Budget.Identity,
		IdentityEnv: a.cfg.Budget.Identity,
		Global:      a.cfg.Budget.Global,
		GlobalEnv:   a.cfg.Budget.Global,
		MaxTokens:   registry.MaxDailyTokens,
	}
	if v, ok, err := a.reg.DailyTokensIdentity(ctx); err != nil {
		a.logger.Error("Failed to read the per-identity budget", slog.Any("error", err))
	} else if ok {
		budgets.Identity, budgets.IdentityFromSetting = v, true
	}
	if v, ok, err := a.reg.DailyTokensGlobal(ctx); err != nil {
		a.logger.Error("Failed to read the global budget", slog.Any("error", err))
	} else if ok {
		budgets.Global, budgets.GlobalFromSetting = v, true
	}
	view.Budgets = budgets

	roundsEnv, outputEnv, effortEnv, modelName := a.envTurnDefaults()
	view.ModelName = modelName
	turn := pages.AppTurn{
		Rounds:          roundsEnv,
		RoundsEnv:       roundsEnv,
		OutputTokens:    outputEnv,
		OutputEnv:       outputEnv,
		MinRounds:       registry.MinTurnMaxRounds,
		MaxRounds:       registry.MaxTurnMaxRounds,
		MinOutputTokens: registry.MinLLMMaxOutputTokens,
		MaxOutputTokens: registry.MaxLLMMaxOutputTokens,
	}
	if v, ok, err := a.reg.TurnMaxRounds(ctx); err != nil {
		a.logger.Error("Failed to read rounds per turn", slog.Any("error", err))
	} else if ok {
		turn.Rounds, turn.RoundsFromSetting = v, true
	}
	if v, ok, err := a.reg.LLMMaxOutputTokens(ctx); err != nil {
		a.logger.Error("Failed to read max output tokens", slog.Any("error", err))
	} else if ok {
		turn.OutputTokens, turn.OutputFromSetting = v, true
	}
	view.Turn = turn

	effort := pages.AppEffort{Value: effortEnv, Env: effortEnv}
	if v, ok, err := a.reg.ReasoningEffort(ctx); err != nil {
		a.logger.Error("Failed to read reasoning effort", slog.Any("error", err))
	} else if ok {
		effort.Value, effort.FromSetting = v, true
	}
	for _, value := range registry.ReasoningEfforts {
		effort.Options = append(effort.Options, pages.AppEffortOption{
			Value:    value,
			Label:    pages.EffortWord(value),
			Selected: value == effort.Value,
		})
	}
	view.Effort = effort
}

// settingsAnswer answers a settings save. A Datastar request gets the
// settings body patched in place, with message as its error when set. A
// plain request keeps the redirect on success and the whole page on refusal.
func (a *App) settingsAnswer(w http.ResponseWriter, r *http.Request, message string) {
	if !isDatastar(r) {
		if message == "" {
			http.Redirect(w, r, "/admin/settings", http.StatusSeeOther)
			return
		}
		a.renderAdmin(w, r, pages.AdminSettings, message, "")
		return
	}
	view, ok := a.adminView(r, pages.AdminSettings, message, "", "")
	if !ok {
		http.NotFound(w, r)
		return
	}
	var b strings.Builder
	if err := pages.AppAdminBody(view).Render(r.Context(), &b); err != nil {
		a.logger.Error("Failed to render the settings page", slog.Any("error", err))
		http.Error(w, "Could not render the settings page", http.StatusInternalServerError)
		return
	}
	sse := datastar.NewSSE(w, r)
	if err := sse.PatchElements(
		b.String(),
		datastar.WithSelectorID("app-admin"),
		datastar.WithModeOuter(),
	); err != nil {
		// The SSE stream is already open with a 200, so this cannot change
		// the status. Log it at error level so the save is not silent.
		a.logger.Error(
			"Failed to patch the settings page",
			slog.Any("error", err),
			slog.String("path", r.URL.Path),
		)
	}
}

func wholeNumber(value string) (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	return n, err == nil
}

// SetBudgets applies each daily budget's override toggle: on stores the
// value, off clears the row so its env value applies again and ignores the
// submitted input. Only on-fields are validated, and an invalid on-field
// refuses the whole post before anything changes.
func (a *App) SetBudgets(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	p := principalFrom(r)
	identity, okIdentity := wholeNumber(r.PostFormValue("identity_tokens"))
	if !okIdentity {
		identity = -1
	}
	global, okGlobal := wholeNumber(r.PostFormValue("global_tokens"))
	if !okGlobal {
		global = -1
	}
	err := a.reg.SetDailyBudgets(
		r.Context(),
		p.IdentityID,
		identity,
		!overrideOn(r, "identity_tokens"),
		global,
		!overrideOn(r, "global_tokens"),
	)
	switch {
	case errors.Is(err, registry.ErrDailyTokensRange):
		a.settingsAnswer(w, r, fmt.Sprintf(
			"enter a whole number of tokens: 0 (unlimited) or 1 to %d.",
			registry.MaxDailyTokens,
		))
		return
	case err != nil:
		a.logger.Error("Failed to change the daily budgets", slog.Any("error", err))
		a.settingsAnswer(w, r, "could not change the budgets")
		return
	}
	a.logger.Info("Daily budgets changed", slog.String("identity_id", p.IdentityID))
	a.settingsAnswer(w, r, "")
}

// SetTurn applies the rounds and output toggles: on stores the value, off
// clears the row and ignores the submitted input. Only on-fields are
// validated, and an invalid on-field refuses the whole post.
func (a *App) SetTurn(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	p := principalFrom(r)
	rounds, okRounds := wholeNumber(r.PostFormValue("rounds"))
	if !okRounds {
		rounds = -1
	}
	output, okOutput := wholeNumber(r.PostFormValue("output_tokens"))
	if !okOutput {
		output = -1
	}
	err := a.reg.SetTurnSettings(
		r.Context(),
		p.IdentityID,
		int(rounds),
		!overrideOn(r, "rounds"),
		int(output),
		!overrideOn(r, "output_tokens"),
	)
	switch {
	case errors.Is(err, registry.ErrTurnMaxRoundsRange),
		errors.Is(err, registry.ErrLLMMaxOutputTokensRange):
		a.settingsAnswer(w, r, fmt.Sprintf(
			"enter whole rounds from %d to %d and whole output tokens from %d to %d.",
			registry.MinTurnMaxRounds, registry.MaxTurnMaxRounds,
			registry.MinLLMMaxOutputTokens, registry.MaxLLMMaxOutputTokens,
		))
		return
	case err != nil:
		a.logger.Error("Failed to change the turn settings", slog.Any("error", err))
		a.settingsAnswer(w, r, "could not change the turn settings")
		return
	}
	a.logger.Info("Turn settings changed", slog.String("identity_id", p.IdentityID))
	a.settingsAnswer(w, r, "")
}

// SetEffort applies the effort toggle: on stores the value ("" is the
// provider default, an explicit override), off clears the row so the env
// value applies and ignores the submitted input.
func (a *App) SetEffort(w http.ResponseWriter, r *http.Request) {
	if !a.requireCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	p := principalFrom(r)
	var err error
	if !overrideOn(r, "effort") {
		err = a.reg.ClearReasoningEffort(r.Context(), p.IdentityID)
	} else {
		err = a.reg.SetReasoningEffort(r.Context(), p.IdentityID, r.PostFormValue("effort"))
	}
	switch {
	case errors.Is(err, registry.ErrReasoningEffortRange):
		a.settingsAnswer(w, r, "pick a reasoning effort from the list.")
		return
	case err != nil:
		a.logger.Error("Failed to change the reasoning effort", slog.Any("error", err))
		a.settingsAnswer(w, r, "could not change the reasoning effort")
		return
	}
	a.logger.Info("Reasoning effort changed", slog.String("identity_id", p.IdentityID))
	a.settingsAnswer(w, r, "")
}

package handlers

import (
	"context"
	"log/slog"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// defaultCompactTokens is the budget used when no admin setting exists: the
// Config value, else the environment default.
func (c Config) defaultCompactTokens() int {
	if c.CompactAfterTokens > 0 {
		return c.CompactAfterTokens
	}
	return webmaster.CompactAfterTokens
}

// effectiveLimits reads the limits a turn runs under: the admin's setting if
// one exists, else the default. A failed read is logged and falls back to the
// default, because the setting must never stop a turn.
func effectiveLimits(
	ctx context.Context,
	reg *registry.Registry,
	cfg Config,
	logger *slog.Logger,
) (limits webmaster.Limits, fromSetting bool) {
	if reg != nil {
		tokens, ok, err := reg.CompactAfterTokens(ctx)
		switch {
		case err != nil:
			logger.Error("Failed to read the compaction budget", slog.Any("error", err))
		case ok:
			return webmaster.LimitsFor(tokens), true
		}
	}
	return webmaster.LimitsFor(cfg.defaultCompactTokens()), false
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

// effectiveTurnModel reads the model settings a turn runs under, once: a
// stored setting wins, else the Config env default, else the runner's own.
// A failed read is logged and falls back, because a setting must never stop
// a turn.
func effectiveTurnModel(
	ctx context.Context,
	reg *registry.Registry,
	cfg Config,
	runner *webmaster.ChangesetRunner,
	logger *slog.Logger,
) webmaster.TurnModel {
	model := webmaster.TurnModel{
		MaxRounds:       runner.MaxRounds(),
		MaxOutputTokens: webmaster.DefaultMaxOutputTokens(),
		ReasoningEffort: runner.Effort(),
	}
	if cfg.TurnMaxRounds > 0 {
		model.MaxRounds = cfg.TurnMaxRounds
	}
	if cfg.MaxOutputTokens > 0 {
		model.MaxOutputTokens = cfg.MaxOutputTokens
	}
	if cfg.ReasoningEffortSet {
		model.ReasoningEffort = cfg.ReasoningEffort
	}
	model.ReasoningEffortSet = true
	if reg == nil {
		return model
	}
	if v, ok, err := reg.TurnMaxRounds(ctx); err != nil {
		logger.Error("Failed to read rounds per turn", slog.Any("error", err))
	} else if ok {
		model.MaxRounds = v
	}
	if v, ok, err := reg.LLMMaxOutputTokens(ctx); err != nil {
		logger.Error("Failed to read max output tokens", slog.Any("error", err))
	} else if ok {
		model.MaxOutputTokens = v
	}
	if v, ok, err := reg.ReasoningEffort(ctx); err != nil {
		logger.Error("Failed to read reasoning effort", slog.Any("error", err))
	} else if ok {
		model.ReasoningEffort = v
	}
	return model
}

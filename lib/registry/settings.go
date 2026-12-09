package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
)

const (
	SettingWorldCreationOpen   = "world_creation_open"
	SettingCompactAfterTokens  = "compact_after_tokens"
	SettingDailyTokensIdentity = "daily_tokens_identity"
	SettingDailyTokensGlobal   = "daily_tokens_global"
	SettingTurnMaxRounds       = "turn_max_rounds"
	SettingLLMMaxOutputTokens  = "llm_max_output_tokens"
	SettingReasoningEffort     = "reasoning_effort"
)

// The compaction budget an admin may set, in estimated tokens. Below the
// minimum a page of ordinary size would fill the whole budget and the history
// could never be kept; above the maximum the page cap (two thirds of the
// budget in bytes) and the room log grow past what a model's context window
// can read.
const (
	MinCompactAfterTokens = 10_000
	MaxCompactAfterTokens = 2_000_000
)

// ErrCompactAfterTokensRange is a budget outside the allowed bounds.
var ErrCompactAfterTokensRange = fmt.Errorf(
	"registry: compaction budget must be between %d and %d tokens",
	MinCompactAfterTokens, MaxCompactAfterTokens,
)

// readSetting returns a stored setting and whether its row exists.
func (r *Registry) readSetting(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := r.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read setting %s: %w", key, err)
	}
	return value, true, nil
}

// intSetting reads a stored whole number inside [min, max]. ok is false when
// no row exists or the stored value is outside the bounds, and the caller
// uses its env default.
func (r *Registry) intSetting(
	ctx context.Context, key string, min, max int64,
) (int64, bool, error) {
	value, present, err := r.readSetting(ctx, key)
	if err != nil {
		return 0, false, err
	}
	if !present {
		return 0, false, err
	}
	n, ok := validIntSetting(value, min, max)
	return n, ok, nil
}

// validIntSetting parses a stored value, refusing one a hand edit left
// outside the bounds.
func validIntSetting(value string, min, max int64) (int64, bool) {
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < min || n > max {
		return 0, false
	}
	return n, true
}

func (r *Registry) setSetting(ctx context.Context, actorID, key, value string) error {
	return r.writeSetting(ctx, actorID, `INSERT INTO settings (key, value, updated_at)
		VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET
		value = excluded.value, updated_at = excluded.updated_at`,
		key, value, r.timestamp())
}

func (r *Registry) clearSetting(ctx context.Context, actorID, key string) error {
	return r.writeSetting(ctx, actorID, `DELETE FROM settings WHERE key = ?`, key)
}

// CompactAfterTokens returns the admin's compaction budget. ok is false when
// no row exists, and the caller uses its default.
func (r *Registry) CompactAfterTokens(ctx context.Context) (tokens int, ok bool, err error) {
	n, ok, err := r.intSetting(
		ctx,
		SettingCompactAfterTokens,
		MinCompactAfterTokens,
		MaxCompactAfterTokens,
	)
	return int(n), ok, err
}

// SetCompactAfterTokens stores the compaction budget. Only an active admin may
// write it, and a value outside the bounds is refused.
func (r *Registry) SetCompactAfterTokens(ctx context.Context, actorID string, tokens int) error {
	if tokens < MinCompactAfterTokens || tokens > MaxCompactAfterTokens {
		return ErrCompactAfterTokensRange
	}
	return r.setSetting(ctx, actorID, SettingCompactAfterTokens, strconv.Itoa(tokens))
}

// ClearCompactAfterTokens removes the admin's budget, so the default applies
// again.
func (r *Registry) ClearCompactAfterTokens(ctx context.Context, actorID string) error {
	return r.clearSetting(ctx, actorID, SettingCompactAfterTokens)
}

// Daily token budgets. A stored 0 means unlimited and wins over the env value.
const MaxDailyTokens = 1_000_000_000_000

var ErrDailyTokensRange = fmt.Errorf(
	"registry: daily token budget must be 0 (unlimited) or between 1 and %d", MaxDailyTokens,
)

func (r *Registry) DailyTokensIdentity(ctx context.Context) (int64, bool, error) {
	return r.intSetting(ctx, SettingDailyTokensIdentity, 0, MaxDailyTokens)
}

func (r *Registry) DailyTokensGlobal(ctx context.Context) (int64, bool, error) {
	return r.intSetting(ctx, SettingDailyTokensGlobal, 0, MaxDailyTokens)
}

func (r *Registry) SetDailyTokensIdentity(ctx context.Context, actorID string, tokens int64) error {
	if tokens < 0 || tokens > MaxDailyTokens {
		return ErrDailyTokensRange
	}
	return r.setSetting(ctx, actorID, SettingDailyTokensIdentity, strconv.FormatInt(tokens, 10))
}

func (r *Registry) SetDailyTokensGlobal(ctx context.Context, actorID string, tokens int64) error {
	if tokens < 0 || tokens > MaxDailyTokens {
		return ErrDailyTokensRange
	}
	return r.setSetting(ctx, actorID, SettingDailyTokensGlobal, strconv.FormatInt(tokens, 10))
}

func (r *Registry) ClearDailyTokensIdentity(ctx context.Context, actorID string) error {
	return r.clearSetting(ctx, actorID, SettingDailyTokensIdentity)
}

func (r *Registry) ClearDailyTokensGlobal(ctx context.Context, actorID string) error {
	return r.clearSetting(ctx, actorID, SettingDailyTokensGlobal)
}

// SetDailyBudgets stores or clears both daily budgets in one transaction: a
// clear flag removes that row instead of storing its value, and an
// out-of-range stored value refuses the whole save.
func (r *Registry) SetDailyBudgets(
	ctx context.Context,
	actorID string,
	identityTokens int64,
	identityClear bool,
	globalTokens int64,
	globalClear bool,
) error {
	return r.writeSettings(ctx, actorID, func() error {
		if !identityClear && (identityTokens < 0 || identityTokens > MaxDailyTokens) {
			return ErrDailyTokensRange
		}
		if !globalClear && (globalTokens < 0 || globalTokens > MaxDailyTokens) {
			return ErrDailyTokensRange
		}
		return nil
	}, []settingWrite{
		{
			key:   SettingDailyTokensIdentity,
			value: strconv.FormatInt(identityTokens, 10),
			clear: identityClear,
		},
		{
			key:   SettingDailyTokensGlobal,
			value: strconv.FormatInt(globalTokens, 10),
			clear: globalClear,
		},
	})
}

// Turn rounds and one completion's output cap.
const (
	MinTurnMaxRounds      = 1
	MaxTurnMaxRounds      = 100
	MinLLMMaxOutputTokens = 256
	MaxLLMMaxOutputTokens = 1_000_000
)

var (
	ErrTurnMaxRoundsRange = fmt.Errorf(
		"registry: rounds per turn must be between %d and %d", MinTurnMaxRounds, MaxTurnMaxRounds,
	)
	ErrLLMMaxOutputTokensRange = fmt.Errorf(
		"registry: max output tokens must be between %d and %d",
		MinLLMMaxOutputTokens, MaxLLMMaxOutputTokens,
	)
)

func (r *Registry) TurnMaxRounds(ctx context.Context) (int, bool, error) {
	n, ok, err := r.intSetting(ctx, SettingTurnMaxRounds, MinTurnMaxRounds, MaxTurnMaxRounds)
	return int(n), ok, err
}

func (r *Registry) LLMMaxOutputTokens(ctx context.Context) (int, bool, error) {
	n, ok, err := r.intSetting(
		ctx,
		SettingLLMMaxOutputTokens,
		MinLLMMaxOutputTokens,
		MaxLLMMaxOutputTokens,
	)
	return int(n), ok, err
}

func (r *Registry) SetTurnMaxRounds(ctx context.Context, actorID string, rounds int) error {
	if rounds < MinTurnMaxRounds || rounds > MaxTurnMaxRounds {
		return ErrTurnMaxRoundsRange
	}
	return r.setSetting(ctx, actorID, SettingTurnMaxRounds, strconv.Itoa(rounds))
}

func (r *Registry) SetLLMMaxOutputTokens(ctx context.Context, actorID string, tokens int) error {
	if tokens < MinLLMMaxOutputTokens || tokens > MaxLLMMaxOutputTokens {
		return ErrLLMMaxOutputTokensRange
	}
	return r.setSetting(ctx, actorID, SettingLLMMaxOutputTokens, strconv.Itoa(tokens))
}

func (r *Registry) ClearTurnMaxRounds(ctx context.Context, actorID string) error {
	return r.clearSetting(ctx, actorID, SettingTurnMaxRounds)
}

func (r *Registry) ClearLLMMaxOutputTokens(ctx context.Context, actorID string) error {
	return r.clearSetting(ctx, actorID, SettingLLMMaxOutputTokens)
}

// SetTurnSettings stores or clears the rounds and output caps in one
// transaction: a clear flag removes that row instead of storing its value,
// and an out-of-range stored value refuses the whole save.
func (r *Registry) SetTurnSettings(
	ctx context.Context,
	actorID string,
	rounds int,
	roundsClear bool,
	outputTokens int,
	outputClear bool,
) error {
	return r.writeSettings(ctx, actorID, func() error {
		if !roundsClear && (rounds < MinTurnMaxRounds || rounds > MaxTurnMaxRounds) {
			return ErrTurnMaxRoundsRange
		}
		if !outputClear &&
			(outputTokens < MinLLMMaxOutputTokens || outputTokens > MaxLLMMaxOutputTokens) {
			return ErrLLMMaxOutputTokensRange
		}
		return nil
	}, []settingWrite{
		{key: SettingTurnMaxRounds, value: strconv.Itoa(rounds), clear: roundsClear},
		{key: SettingLLMMaxOutputTokens, value: strconv.Itoa(outputTokens), clear: outputClear},
	})
}

// ReasoningEfforts lists every value the reasoning effort setting may hold,
// including "" for the provider default. A stored "" is an explicit override
// and wins over a nonempty env value; only clearing the row returns to env.
var ReasoningEfforts = []string{"", "none", "minimal", "low", "medium", "high", "xhigh", "max"}

var ErrReasoningEffortRange = fmt.Errorf("registry: reasoning effort is not a known value")

func ValidReasoningEffort(effort string) bool {
	for _, allowed := range ReasoningEfforts {
		if effort == allowed {
			return true
		}
	}
	return false
}

// ReasoningEffort returns the admin's reasoning effort. ok distinguishes a
// stored row (including a stored provider default, "") from no row.
func (r *Registry) ReasoningEffort(ctx context.Context) (string, bool, error) {
	value, present, err := r.readSetting(ctx, SettingReasoningEffort)
	if err != nil || !present || !ValidReasoningEffort(value) {
		return "", false, err
	}
	return value, true, nil
}

func (r *Registry) SetReasoningEffort(ctx context.Context, actorID, effort string) error {
	if !ValidReasoningEffort(effort) {
		return ErrReasoningEffortRange
	}
	return r.setSetting(ctx, actorID, SettingReasoningEffort, effort)
}

func (r *Registry) ClearReasoningEffort(ctx context.Context, actorID string) error {
	return r.clearSetting(ctx, actorID, SettingReasoningEffort)
}

type settingWrite struct {
	key   string
	value string
	clear bool
}

// writeSetting runs one settings statement for an active admin.
func (r *Registry) writeSetting(ctx context.Context, actorID, query string, args ...any) error {
	return r.withAdminTx(ctx, actorID, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("write setting: %w", err)
		}
		return nil
	})
}

// writeSettings checks the admin once, runs validate, then applies every
// write in the slice in one transaction, or none of them.
func (r *Registry) writeSettings(
	ctx context.Context,
	actorID string,
	validate func() error,
	writes []settingWrite,
) error {
	return r.withAdminTx(ctx, actorID, func(tx *sql.Tx) error {
		if validate != nil {
			if err := validate(); err != nil {
				return err
			}
		}
		for _, write := range writes {
			if write.clear {
				if _, err := tx.ExecContext(
					ctx,
					`DELETE FROM settings WHERE key = ?`,
					write.key,
				); err != nil {
					return fmt.Errorf("write setting: %w", err)
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at)
				VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET
				value = excluded.value, updated_at = excluded.updated_at`,
				write.key, write.value, r.timestamp()); err != nil {
				return fmt.Errorf("write setting: %w", err)
			}
		}
		return nil
	})
}

func (r *Registry) withAdminTx(
	ctx context.Context,
	actorID string,
	fn func(tx *sql.Tx) error,
) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin setting: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireAdminTx(ctx, tx, actorID); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit setting: %w", err)
	}
	return nil
}

// WorldCreationOpen reports whether members may create worlds. A missing row
// means open, matching the migration's default.
func (r *Registry) WorldCreationOpen(ctx context.Context) (bool, error) {
	var value string
	err := r.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, SettingWorldCreationOpen).
		Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read world creation setting: %w", err)
	}
	return value == "1", nil
}

// SetWorldCreationOpen changes the creation policy. Only an active admin may
// write it; existing worlds are unaffected.
func (r *Registry) SetWorldCreationOpen(ctx context.Context, actorID string, open bool) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin world creation setting: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireAdminTx(ctx, tx, actorID); err != nil {
		return err
	}
	value := "0"
	if open {
		value = "1"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at)
		VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET
		value = excluded.value, updated_at = excluded.updated_at
		WHERE settings.value <> excluded.value`, SettingWorldCreationOpen, value, r.timestamp()); err != nil {
		return fmt.Errorf("write world creation setting: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit world creation setting: %w", err)
	}
	return nil
}

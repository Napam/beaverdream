package registry_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/Napam/beaverdream"
	"github.com/Napam/beaverdream/lib/registry"
)

func TestWorldCreationSetting(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{t: time.Now().UTC()}
	reg := newRegistry(t, clock)
	admin := newAdmin(t, reg)
	member, err := reg.CreateIdentityWithPassword(ctx, "member", "member-password", "Member")
	if err != nil {
		t.Fatal(err)
	}
	assertOpen := func(want bool) {
		t.Helper()
		if got, err := reg.WorldCreationOpen(ctx); err != nil || got != want {
			t.Fatalf("open = %v, %v; want %v", got, err, want)
		}
	}
	assertOpen(true)
	for _, open := range []bool{false, false, true} {
		if err := reg.SetWorldCreationOpen(ctx, admin.IdentityID, open); err != nil {
			t.Fatal(err)
		}
		assertOpen(open)
	}
	if err := reg.SetWorldCreationOpen(
		ctx,
		member.ID,
		false,
	); !errors.Is(
		err,
		registry.ErrForbidden,
	) {
		t.Fatalf("member setting write = %v", err)
	}
	assertOpen(true)
	if err := reg.GrantAdmin(ctx, admin.IdentityID, member.ID); err != nil {
		t.Fatal(err)
	}
	if err := reg.DisableIdentity(ctx, admin.IdentityID, member.ID); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetWorldCreationOpen(
		ctx,
		member.ID,
		false,
	); !errors.Is(
		err,
		registry.ErrForbidden,
	) {
		t.Fatalf("disabled admin setting write = %v", err)
	}
	assertOpen(true)
	if _, err := reg.DB().
		ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, registry.SettingWorldCreationOpen); err != nil {
		t.Fatal(err)
	}
	assertOpen(true)
}

func TestWorldCreationSettingSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "registry.db")
	open := func() *registry.Registry {
		t.Helper()
		reg, err := registry.Open(
			ctx,
			path,
			beaverdream.RegistryMigrationsFS,
			slog.New(
				slog.NewTextHandler(io.Discard, nil),
			),
			registry.WithHasher(registry.NewArgon2id(1, 1024, 1)),
		)
		if err != nil {
			t.Fatal(err)
		}
		return reg
	}
	reg := open()
	admin := newAdmin(t, reg)
	if err := reg.SetWorldCreationOpen(ctx, admin.IdentityID, false); err != nil {
		t.Fatal(err)
	}
	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}
	reg = open()
	defer func() { _ = reg.Close() }()
	if got, err := reg.WorldCreationOpen(ctx); err != nil || got {
		t.Fatalf("open after restart = %v, %v", got, err)
	}
}

func TestCompactAfterTokensSetting(t *testing.T) {
	ctx := context.Background()
	reg := newRegistry(t, &fakeClock{t: time.Now().UTC()})
	admin := newAdmin(t, reg)
	member, err := reg.CreateIdentityWithPassword(ctx, "member", "member-password", "Member")
	if err != nil {
		t.Fatal(err)
	}
	assertStored := func(want int, wantOK bool) {
		t.Helper()
		if got, ok, err := reg.CompactAfterTokens(ctx); err != nil || got != want || ok != wantOK {
			t.Fatalf("stored = %d, %v, %v; want %d, %v", got, ok, err, want, wantOK)
		}
	}
	assertStored(0, false)

	if err := reg.SetCompactAfterTokens(ctx, admin.IdentityID, 120_000); err != nil {
		t.Fatal(err)
	}
	assertStored(120_000, true)

	for _, tokens := range []int{
		registry.MinCompactAfterTokens - 1, registry.MaxCompactAfterTokens + 1, 0, -1,
	} {
		if err := reg.SetCompactAfterTokens(
			ctx, admin.IdentityID, tokens,
		); !errors.Is(err, registry.ErrCompactAfterTokensRange) {
			t.Fatalf("set %d = %v, want a range error", tokens, err)
		}
	}
	for _, tokens := range []int{registry.MinCompactAfterTokens, registry.MaxCompactAfterTokens} {
		if err := reg.SetCompactAfterTokens(ctx, admin.IdentityID, tokens); err != nil {
			t.Fatalf("set the bound %d: %v", tokens, err)
		}
	}

	if err := reg.SetCompactAfterTokens(
		ctx,
		member.ID,
		50_000,
	); !errors.Is(
		err,
		registry.ErrForbidden,
	) {
		t.Fatalf("member set = %v", err)
	}
	if err := reg.ClearCompactAfterTokens(ctx, member.ID); !errors.Is(err, registry.ErrForbidden) {
		t.Fatalf("member clear = %v", err)
	}
	assertStored(registry.MaxCompactAfterTokens, true)

	if err := reg.ClearCompactAfterTokens(ctx, admin.IdentityID); err != nil {
		t.Fatal(err)
	}
	assertStored(0, false)
}

func TestBudgetTurnAndEffortSettings(t *testing.T) {
	ctx := context.Background()
	reg := newRegistry(t, &fakeClock{t: time.Now().UTC()})
	admin := newAdmin(t, reg)
	member, err := reg.CreateIdentityWithPassword(ctx, "member", "member-password", "Member")
	if err != nil {
		t.Fatal(err)
	}

	// Daily budgets: a stored 0 is unlimited and present, distinct from no row.
	if _, ok, err := reg.DailyTokensIdentity(ctx); err != nil || ok {
		t.Fatalf("no row read as %v, %v", ok, err)
	}
	if err := reg.SetDailyTokensIdentity(ctx, admin.IdentityID, 0); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := reg.DailyTokensIdentity(ctx); err != nil || !ok || got != 0 {
		t.Fatalf("stored 0 read as %d, %v, %v; want a present unlimited 0", got, ok, err)
	}
	if err := reg.SetDailyTokensGlobal(ctx, admin.IdentityID, 5000); err != nil {
		t.Fatal(err)
	}
	for _, tokens := range []int64{-1, registry.MaxDailyTokens + 1} {
		if err := reg.SetDailyTokensIdentity(
			ctx,
			admin.IdentityID,
			tokens,
		); !errors.Is(
			err,
			registry.ErrDailyTokensRange,
		) {
			t.Fatalf("identity %d = %v, want a range error", tokens, err)
		}
		if err := reg.SetDailyTokensGlobal(
			ctx,
			admin.IdentityID,
			tokens,
		); !errors.Is(
			err,
			registry.ErrDailyTokensRange,
		) {
			t.Fatalf("global %d = %v, want a range error", tokens, err)
		}
	}
	if err := reg.SetDailyTokensIdentity(
		ctx,
		member.ID,
		5,
	); !errors.Is(
		err,
		registry.ErrForbidden,
	) {
		t.Fatalf("member set = %v", err)
	}
	if err := reg.ClearDailyTokensGlobal(ctx, member.ID); !errors.Is(err, registry.ErrForbidden) {
		t.Fatalf("member clear = %v", err)
	}
	if err := reg.ClearDailyTokensIdentity(ctx, admin.IdentityID); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := reg.DailyTokensIdentity(ctx); err != nil || ok {
		t.Fatalf("cleared identity read as %v, %v", ok, err)
	}
	if got, ok, err := reg.DailyTokensGlobal(ctx); err != nil || !ok || got != 5000 {
		t.Fatalf("global read as %d, %v, %v; want 5000 left alone", got, ok, err)
	}

	// Rounds and output tokens.
	if err := reg.SetTurnMaxRounds(ctx, admin.IdentityID, 7); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetLLMMaxOutputTokens(ctx, admin.IdentityID, 9999); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetTurnMaxRounds(
		ctx,
		admin.IdentityID,
		registry.MaxTurnMaxRounds+1,
	); !errors.Is(
		err,
		registry.ErrTurnMaxRoundsRange,
	) {
		t.Fatalf("rounds over max = %v", err)
	}
	if err := reg.SetLLMMaxOutputTokens(
		ctx,
		admin.IdentityID,
		registry.MinLLMMaxOutputTokens-1,
	); !errors.Is(
		err,
		registry.ErrLLMMaxOutputTokensRange,
	) {
		t.Fatalf("output under min = %v", err)
	}
	if err := reg.SetTurnMaxRounds(ctx, member.ID, 7); !errors.Is(err, registry.ErrForbidden) {
		t.Fatalf("member rounds set = %v", err)
	}
	if got, ok, err := reg.TurnMaxRounds(ctx); err != nil || !ok || got != 7 {
		t.Fatalf("rounds read as %d, %v, %v", got, ok, err)
	}
	if got, ok, err := reg.LLMMaxOutputTokens(ctx); err != nil || !ok || got != 9999 {
		t.Fatalf("output read as %d, %v, %v", got, ok, err)
	}
	if err := reg.ClearTurnMaxRounds(ctx, admin.IdentityID); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := reg.TurnMaxRounds(ctx); err != nil || ok {
		t.Fatalf("cleared rounds read as %v, %v", ok, err)
	}

	// Reasoning effort: a stored "" is an explicit provider-default override.
	if _, ok, err := reg.ReasoningEffort(ctx); err != nil || ok {
		t.Fatalf("no row read as %v, %v", ok, err)
	}
	if err := reg.SetReasoningEffort(ctx, admin.IdentityID, ""); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := reg.ReasoningEffort(ctx); err != nil || !ok || got != "" {
		t.Fatalf("stored empty read as %q, %v, %v; want a present provider default", got, ok, err)
	}
	if err := reg.SetReasoningEffort(ctx, admin.IdentityID, "high"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetReasoningEffort(
		ctx,
		admin.IdentityID,
		"turbo",
	); !errors.Is(
		err,
		registry.ErrReasoningEffortRange,
	) {
		t.Fatalf("unknown effort = %v", err)
	}
	if err := reg.SetReasoningEffort(
		ctx,
		member.ID,
		"low",
	); !errors.Is(
		err,
		registry.ErrForbidden,
	) {
		t.Fatalf("member effort set = %v", err)
	}
	if got, ok, err := reg.ReasoningEffort(ctx); err != nil || !ok || got != "high" {
		t.Fatalf("effort read as %q, %v, %v; want high left alone", got, ok, err)
	}
	if err := reg.ClearReasoningEffort(ctx, admin.IdentityID); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := reg.ReasoningEffort(ctx); err != nil || ok {
		t.Fatalf("cleared effort read as %v, %v", ok, err)
	}
}

// A pair save with an out-of-range value stores and clears nothing, and a
// valid mixed pair applies both sides.
func TestPairSettingsAreAtomic(t *testing.T) {
	ctx := context.Background()
	reg := newRegistry(t, &fakeClock{t: time.Now().UTC()})
	admin := newAdmin(t, reg)

	if err := reg.SetDailyTokensIdentity(ctx, admin.IdentityID, 111); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetDailyTokensGlobal(ctx, admin.IdentityID, 222); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetDailyBudgets(
		ctx,
		admin.IdentityID,
		333,
		false,
		registry.MaxDailyTokens+1,
		false,
	); !errors.Is(
		err,
		registry.ErrDailyTokensRange,
	) {
		t.Fatalf("budgets with out-of-range global = %v, want a range error", err)
	}
	// Identity off (clear) with global out of range: nothing is cleared.
	if err := reg.SetDailyBudgets(
		ctx,
		admin.IdentityID,
		0,
		true,
		-1,
		false,
	); !errors.Is(
		err,
		registry.ErrDailyTokensRange,
	) {
		t.Fatalf("budgets clearing identity with bad global = %v, want a range error", err)
	}
	if got, ok, err := reg.DailyTokensIdentity(ctx); err != nil || !ok || got != 111 {
		t.Fatalf("identity after refused pair = %d, %v, %v; want 111", got, ok, err)
	}
	if got, ok, err := reg.DailyTokensGlobal(ctx); err != nil || !ok || got != 222 {
		t.Fatalf("global after refused pair = %d, %v, %v; want 222", got, ok, err)
	}
	if err := reg.SetDailyBudgets(ctx, admin.IdentityID, 0, true, 444, false); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := reg.DailyTokensIdentity(ctx); err != nil || ok {
		t.Fatalf("identity after mixed pair = %v, %v; want cleared", ok, err)
	}
	if got, ok, err := reg.DailyTokensGlobal(ctx); err != nil || !ok || got != 444 {
		t.Fatalf("global after mixed pair = %d, %v, %v; want 444", got, ok, err)
	}
	// A member pair stores nothing.
	member, err := reg.CreateIdentityWithPassword(ctx, "member", "member-password", "Member")
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetDailyBudgets(
		ctx,
		member.ID,
		1,
		false,
		1,
		false,
	); !errors.Is(
		err,
		registry.ErrForbidden,
	) {
		t.Fatalf("member pair = %v, want forbidden", err)
	}
	if got, ok, err := reg.DailyTokensGlobal(ctx); err != nil || !ok || got != 444 {
		t.Fatalf("global after member pair = %d, %v, %v; want 444", got, ok, err)
	}

	if err := reg.SetTurnMaxRounds(ctx, admin.IdentityID, 7); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetLLMMaxOutputTokens(ctx, admin.IdentityID, 9999); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetTurnSettings(
		ctx,
		admin.IdentityID,
		8,
		false,
		registry.MinLLMMaxOutputTokens-1,
		false,
	); !errors.Is(
		err,
		registry.ErrLLMMaxOutputTokensRange,
	) {
		t.Fatalf("turn with out-of-range output = %v, want a range error", err)
	}
	if err := reg.SetTurnSettings(
		ctx,
		admin.IdentityID,
		registry.MaxTurnMaxRounds+1,
		false,
		0,
		true,
	); !errors.Is(
		err,
		registry.ErrTurnMaxRoundsRange,
	) {
		t.Fatalf("turn with out-of-range rounds and output clear = %v, want a range error", err)
	}
	if got, ok, err := reg.TurnMaxRounds(ctx); err != nil || !ok || got != 7 {
		t.Fatalf("rounds after refused pair = %d, %v, %v; want 7", got, ok, err)
	}
	if got, ok, err := reg.LLMMaxOutputTokens(ctx); err != nil || !ok || got != 9999 {
		t.Fatalf("output after refused pair = %d, %v, %v; want 9999", got, ok, err)
	}
	if err := reg.SetTurnSettings(ctx, admin.IdentityID, 0, true, 8888, false); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := reg.TurnMaxRounds(ctx); err != nil || ok {
		t.Fatalf("rounds after mixed pair = %v, %v; want cleared", ok, err)
	}
	if got, ok, err := reg.LLMMaxOutputTokens(ctx); err != nil || !ok || got != 8888 {
		t.Fatalf("output after mixed pair = %d, %v, %v; want 8888", got, ok, err)
	}
}

// A stored value outside the bounds, from a hand edit, never reaches a turn.
func TestNewSettingsIgnoreStoredValuesOutOfRange(t *testing.T) {
	ctx := context.Background()
	reg := newRegistry(t, &fakeClock{t: time.Now().UTC()})
	rows := []struct {
		key   string
		value string
	}{
		{registry.SettingDailyTokensIdentity, "-5"},
		{registry.SettingDailyTokensGlobal, "lots"},
		{registry.SettingTurnMaxRounds, "0"},
		{registry.SettingLLMMaxOutputTokens, "999999999"},
		{registry.SettingReasoningEffort, "turbo"},
	}
	for _, row := range rows {
		if _, err := reg.DB().ExecContext(ctx, `INSERT INTO settings (key, value, updated_at)
			VALUES (?, ?, '2026-01-01T00:00:00.000Z')
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			row.key, row.value); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, err := reg.DailyTokensIdentity(ctx); err != nil || ok {
		t.Fatalf("identity out of range read as %v, %v", ok, err)
	}
	if _, ok, err := reg.DailyTokensGlobal(ctx); err != nil || ok {
		t.Fatalf("global unparseable read as %v, %v", ok, err)
	}
	if _, ok, err := reg.TurnMaxRounds(ctx); err != nil || ok {
		t.Fatalf("rounds out of range read as %v, %v", ok, err)
	}
	if _, ok, err := reg.LLMMaxOutputTokens(ctx); err != nil || ok {
		t.Fatalf("output out of range read as %v, %v", ok, err)
	}
	if _, ok, err := reg.ReasoningEffort(ctx); err != nil || ok {
		t.Fatalf("unknown effort read as %v, %v", ok, err)
	}
}

// A stored value outside the bounds, from a hand edit, never reaches a turn.
func TestCompactAfterTokensIgnoresAStoredValueOutOfRange(t *testing.T) {
	ctx := context.Background()
	reg := newRegistry(t, &fakeClock{t: time.Now().UTC()})
	for _, value := range []string{"12", "lots", "99999999999"} {
		if _, err := reg.DB().ExecContext(ctx, `INSERT INTO settings (key, value, updated_at)
			VALUES (?, ?, '2026-01-01T00:00:00.000Z')
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			registry.SettingCompactAfterTokens, value); err != nil {
			t.Fatal(err)
		}
		if got, ok, err := reg.CompactAfterTokens(ctx); err != nil || ok {
			t.Fatalf("value %q read as %d, %v, %v; want the default", value, got, ok, err)
		}
	}
}

package handlers

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Napam/beaverdream/lib/webmaster"
)

// Compaction keeps its own deadline while following reset and shutdown
// cancellation from the turn context.
func TestCompactionContextCancellation(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cause        error
		wantCanceled bool
	}{
		{"reset", errWorldReset, true},
		{"shutdown", errWorldClosed, true},
		{"admin stop", errAdminStop, false},
		{"changeset timeout", context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turnCtx, cancelTurn := context.WithCancelCause(context.Background())
			defer cancelTurn(nil)
			compactCtx, cancelCompact := compactionContext(turnCtx)
			defer cancelCompact(nil)
			if _, ok := compactCtx.Deadline(); !ok {
				t.Fatal("compaction context has no independent deadline")
			}

			cancelTurn(tc.cause)
			if tc.wantCanceled {
				select {
				case <-compactCtx.Done():
				case <-time.After(time.Second):
					t.Fatal("compaction context did not follow cancellation")
				}
				if cause := context.Cause(compactCtx); !errors.Is(cause, tc.cause) {
					t.Errorf("compaction cause = %v, want %v", cause, tc.cause)
				}
			} else {
				time.Sleep(20 * time.Millisecond)
				select {
				case <-compactCtx.Done():
					t.Errorf("compaction was canceled by %v", tc.cause)
				default:
				}
			}
		})
	}
}

func TestCompactionContextIgnoresAnExpiredTurnDeadline(t *testing.T) {
	turnCtx, cancelTurn := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancelTurn()
	<-turnCtx.Done()
	compactCtx, cancelCompact := compactionContext(turnCtx)
	defer cancelCompact(nil)
	select {
	case <-compactCtx.Done():
		t.Fatalf("compaction inherited the expired turn deadline: %v", compactCtx.Err())
	default:
	}
	deadline, ok := compactCtx.Deadline()
	if !ok || time.Until(deadline) < time.Minute {
		t.Errorf("compaction deadline = %v, %v; want its own long deadline", deadline, ok)
	}
}

func TestPromptChargeUsesOnlyTheInitialRound(t *testing.T) {
	laterOnly := []webmaster.RoundStats{
		{Round: 1, PromptTokens: 0, Trace: &webmaster.RoundTrace{PromptRunes: 1000}},
		{Round: 2, PromptTokens: 5000, Trace: &webmaster.RoundTrace{PromptRunes: 4000}},
	}
	if charge := promptChargeFromRounds(laterOnly); charge.measured() {
		t.Errorf("later round was used as the initial charge: %+v", charge)
	}
	first := []webmaster.RoundStats{
		{Round: 1, PromptTokens: 1000, Trace: &webmaster.RoundTrace{PromptRunes: 5000}},
		{Round: 2, PromptTokens: 9000, Trace: &webmaster.RoundTrace{PromptRunes: 9000}},
	}
	charge := promptChargeFromRounds(first)
	if charge.tokens != 1000 || charge.runes != 5000 {
		t.Errorf("initial charge = %+v, want tokens 1000 and runes 5000", charge)
	}
}

func TestEstimatePromptTokensTracksPageGrowthAndOverhead(t *testing.T) {
	charge := promptCharge{tokens: 1000, runes: 10_000}
	got, unit := estimatePromptTokens(charge, 0, 100, 2000, 100, 1000)
	if got != 1100 || unit != "reported prompt tokens" {
		t.Errorf("measured estimate = %d, %q; want 1100 tokens", got, unit)
	}
	fallback, unit := estimatePromptTokens(promptCharge{}, 2000, 300, 100, 0, 0)
	if fallback != 600 || unit != "rune estimate" {
		t.Errorf("fallback estimate = %d, %q; want 600 from all 2400 runes", fallback, unit)
	}
}

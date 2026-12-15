package handlers

import (
	"context"
	"errors"
	"testing"
)

// Stop acceptance and the transition to finishing are one decision under
// liveMu: whichever wins decides whether the turn can still commit.
func TestStopAndFinishingAreAtomic(t *testing.T) {
	t.Run("stop wins before finishing", func(t *testing.T) {
		h := testProgressHandlers()
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		h.startRun(cancel)
		h.beginRun("post", []string{"dave"})
		h.setRunningTurn(1)

		if !h.stopTurn(1) {
			t.Fatal("stop was refused while the turn was running")
		}
		if !errors.Is(context.Cause(ctx), errAdminStop) {
			t.Errorf("turn cause = %v, want errAdminStop", context.Cause(ctx))
		}
		if !h.setFinishing(1) {
			t.Error("setFinishing did not see the accepted stop")
		}
	})

	t.Run("finishing wins before stop", func(t *testing.T) {
		h := testProgressHandlers()
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		h.startRun(cancel)
		h.beginRun("post", []string{"dave"})
		h.setRunningTurn(2)

		if h.setFinishing(2) {
			t.Fatal("setFinishing reported a stop that was not accepted")
		}
		if h.stopTurn(2) {
			t.Error("a stop was accepted after the turn entered finishing")
		}
		if context.Cause(ctx) != nil {
			t.Errorf("turn was canceled after finishing: %v", context.Cause(ctx))
		}
	})
}

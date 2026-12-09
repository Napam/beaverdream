package webmaster

import (
	"os"
	"testing"
)

// The default prompt budget is 500k tokens; the page cap and room log budget
// follow from it through LimitsFor.
func TestDefaultLimits(t *testing.T) {
	want := Limits{CompactTokens: 500_000, PageBytes: 1_333_333, LogRunes: 2_000_000}
	if got := LimitsFor(500_000); got != want {
		t.Errorf("LimitsFor(500000) = %+v, want %+v", got, want)
	}
	if os.Getenv("COMPACT_AT_PROMPT_TOKENS") != "" {
		t.Skip("COMPACT_AT_PROMPT_TOKENS is set, so the compiled default does not apply")
	}
	if CompactAfterTokens != 500_000 {
		t.Errorf("CompactAfterTokens = %d, want 500000", CompactAfterTokens)
	}
	if got := DefaultLimits(); got != want {
		t.Errorf("DefaultLimits() = %+v, want %+v", got, want)
	}
}

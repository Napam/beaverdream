package webmaster

import (
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Napam/beaverdream/lib/env"
)

// Model loop: how much one completion may write, and how the loop answers a
// provider that misbehaves.

// maxOutputTokens caps a single completion. Reasoning models count their
// thinking against this cap, so a small one can leave no room for the tool
// call and the turn ends silent with finish_reason "length". The page can be
// larger than one completion, so edits, not set_site, are how a big page
// grows. An unused cap costs nothing. Providers differ, so LLM_MAX_OUTPUT_TOKENS
// overrides it.
var maxOutputTokens = env.GetEnvPositiveInt("LLM_MAX_OUTPUT_TOKENS", 250_000)

// DefaultMaxOutputTokens is the env-configured output cap when no admin
// setting overrides it for a turn.
func DefaultMaxOutputTokens() int { return maxOutputTokens }

// The provider context window is the real ceiling on one request: prompt,
// tool definitions and the output cap together. LLM_CONTEXT_TOKENS sets it to
// the deployed model's window.
var contextWindowTokens = env.GetEnvPositiveInt("LLM_CONTEXT_TOKENS", 1_000_000)

// contextRepairHeadroomTokens reserves room for the next round's tool result
// and framing after one completion, so a turn can still repair its call.
const contextRepairHeadroomTokens = 4_096

// The output token parameter varies by provider. Legacy max_tokens stays the
// default; max_completion_tokens is for models that reject it, such as
// o-series. LLM_OUTPUT_TOKEN_PARAM picks one.
const (
	outputTokenParamMaxTokens           = "max_tokens"
	outputTokenParamMaxCompletionTokens = "max_completion_tokens"
)

var configuredOutputTokenParam = outputTokenParamFromEnv()

func outputTokenParamFromEnv() string {
	value := strings.ToLower(strings.TrimSpace(
		env.GetEnv("LLM_OUTPUT_TOKEN_PARAM", outputTokenParamMaxTokens),
	))
	switch value {
	case outputTokenParamMaxCompletionTokens, "max_completion":
		return outputTokenParamMaxCompletionTokens
	default:
		return outputTokenParamMaxTokens
	}
}

// Sampling defaults. LLM_TEMPERATURE sets the temperature (none or off omits
// it for models that reject sampling controls); LLM_TOP_P and LLM_SEED are
// optional and left out of the request when unset.
var (
	configuredTemperature = temperatureFromEnv()
	configuredTopP        = optionalFloatFromEnv("LLM_TOP_P")
	configuredSeed        = optionalInt64FromEnv("LLM_SEED")
)

func temperatureFromEnv() *float64 {
	fallback := 0.8
	raw, ok := os.LookupEnv("LLM_TEMPERATURE")
	if !ok || strings.TrimSpace(raw) == "" {
		return &fallback
	}
	trimmed := strings.TrimSpace(raw)
	if strings.EqualFold(trimmed, "none") || strings.EqualFold(trimmed, "off") {
		return nil
	}
	value, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		return &fallback
	}
	return &value
}

func optionalFloatFromEnv(name string) *float64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" || strings.EqualFold(raw, "none") || strings.EqualFold(raw, "off") {
		return nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil
	}
	return &value
}

func optionalInt64FromEnv(name string) *int64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil
	}
	return &value
}

// maxBrokenArgumentRounds stops a provider that answers round after round
// with tool calls whose arguments are not JSON. Such a round is not a wrong
// edit the model can see and fix: the call arrived as raw tool markup.
const maxBrokenArgumentRounds = 5

// maxStallStreak ends a turn whose rounds keep stalling or ending without a
// finish reason, one after another. A stall is the provider's fault, so the
// turn stops with an error and the page stays as it was.
const maxStallStreak = 3

// defaultStallPause is the wait before a stalled round is sent again, plus up
// to as much again in jitter, so a retry is not a hammer.
const defaultStallPause = 2 * time.Second

// Prompt, page and state limits.

// CompactAfterTokens is the default prompt budget in estimated tokens at four
// runes per token. It covers the whole prompt, transcript plus page, so the
// server compacts the history once the two together reach it. It depends on
// the model's context window, so COMPACT_AT_PROMPT_TOKENS overrides it, and an
// admin can override both at runtime.
var CompactAfterTokens = env.GetEnvPositiveInt("COMPACT_AT_PROMPT_TOKENS", 500_000)

// compactPageShare is the page's share of the prompt budget, in thirds. The
// page is part of the same prompt as the transcript, so its cap is a slice of
// that budget, not a separate number. Two thirds leaves the rest for history.
const compactPageShare = 2

// Limits are the sizes that follow from one compaction budget. A turn reads
// the budget once and passes its Limits to everything that measures.
type Limits struct {
	// CompactTokens is the prompt budget in estimated tokens.
	CompactTokens int
	// PageBytes caps css plus html together. It exists to stop a runaway
	// write, not to keep the page small: four bytes per token times the
	// page's share of the budget.
	PageBytes int
	// LogRunes is the backstop above the compaction threshold: the whole
	// budget at four runes per token, so the log never drops a turn before
	// compaction folds it in. The oldest lines are dropped first, because
	// the newest conversation is what the next turn has to continue.
	LogRunes int
}

// LimitsFor derives every size from a compaction budget in tokens.
func LimitsFor(compactTokens int) Limits {
	return Limits{
		CompactTokens: compactTokens,
		PageBytes:     int(int64(compactTokens) * 4 * compactPageShare / 3),
		LogRunes:      4 * compactTokens,
	}
}

// DefaultLimits are the limits of the configured default budget.
func DefaultLimits() Limits { return LimitsFor(CompactAfterTokens) }

// orDefault makes a zero Limits mean the default, so a caller that never set
// one still measures.
func (l Limits) orDefault() Limits {
	if l == (Limits{}) {
		return DefaultLimits()
	}
	return l
}

// Visitor counters are whole numbers. One op moves at most MaxVisitorAmount,
// one visitor gains at most MaxVisitorPerHour of a key in a rolling hour, and
// holds at most MaxVisitorHolding, which stays inside a JS safe integer.
const (
	MaxVisitorAmount  = 1_000_000_000_000
	MaxVisitorPerHour = 1_000_000_000_000
	MaxVisitorHolding = 1_000_000_000_000
)

// Passive income on a visitor counter: at most MaxEarnProducers producers,
// each paying 1..MaxEarnRate units a second per unit held, credited to an
// absent visitor for DefaultEarnHours (at most MaxEarnHours).
const (
	MaxEarnProducers = 8
	MaxEarnRate      = 1_000_000_000
	DefaultEarnHours = 8
	MaxEarnHours     = 24
	MaxRecipeGrowth  = 2.0
)

// MaxBodyLen caps a post body and an admin instruction in runes. The prompt's
// form example uses the same number. The seed form in the frozen world
// migration still says 2000, and the server accepts up to this.
const MaxBodyLen = 8000

const (
	// State is low-frequency: a key changes when a visitor does something,
	// not every frame, so a big economy can declare one per currency, upgrade
	// and shop tier. Every key costs one value in $shared (or one holdings
	// row) and is listed on the admin data page.
	maxStateKeys  = 64
	maxStateLabel = 40
	maxRecipeSide = 4
	maxStateName  = 32
	maxStateList  = 100
	maxStateOpts  = 10
	maxStateValue = 200
	// maxReasonLen is the longest done reason kept. The done tool says so, so
	// the model fits its sentence instead of being cut off.
	maxReasonLen = 200
	// MaxReplyLen is the longest reply kept. A real answer to a
	// question needs a paragraph or two; a post may be MaxBodyLen.
	MaxReplyLen = 1500
	// MaxSayLen is the longest say kept: a quick word before the work, not
	// an answer.
	MaxSayLen = 300
	// MaxThinkingLen is how much of the live round's reasoning the progress
	// popup shows: the newest words, not the whole train of thought.
	MaxThinkingLen = 300
	// MaxReasonLen is how much of a finished turn's reason the progress
	// popup shows when a recent turn is opened.
	MaxReasonLen   = 300
	minStateOpts   = 2
	defaultListMax = 20
	// MaxNotesLen is the longest notes kept. Notes are the model's own
	// memory of the world, copied forward every turn, so a big world needs
	// room for its systems without hitting the cap.
	MaxNotesLen = 4000
)

// providerToolMarkup is DeepSeek's native tool-call delimiter, U+FF5C on each
// side of DSML. A provider can leak it into the arguments; no call has a
// reason to carry it, and applying it would put the markup in the page.
const providerToolMarkup = "\uff5cDSML\uff5c"

// The two fields the model writes, as edit targets.
const (
	targetCSS  = "css"
	targetHTML = "html"
)

// Room and memory.

// Turn kinds. Posts and changesets alternate; the rest are events the server
// writes so the webmaster's memory matches the page.
const (
	TurnPost      = "post"
	TurnChangeset = "changeset"
	// TurnReply is the webmaster's answer in the room, written by the
	// finish transaction of the turn that said it.
	TurnReply   = "reply"
	TurnHeal    = "heal"
	TurnUndo    = "undo"
	TurnRestore = "restore"
	// TurnPublish is a hand-written page shipped through the admin API. It is
	// an ordinary version, so undo and restore treat it like any other.
	TurnPublish = "publish"
	// TurnJournal is the admin clearing one journal key, or the server saying
	// it stored another journal schema than a new version asked for. The page's data
	// changed under the webmaster, so the room log says so.
	TurnJournal = "journal"
	// TurnState is the admin clearing what visitors hold of one key.
	TurnState = "state"
	// TurnAlert is a browser error the page reported about itself, so the
	// webmaster can see that its own script broke.
	TurnAlert = "alert"
)

// The summarizer's caps. A summary folds one chunk of turns, and one
// compaction can follow a transcript as large as the prompt budget.
// summaryMaxLen is 6000 characters (about 1500 tokens), room for the
// promises, grudges and running jokes of that much conversation, and still
// small next to the page and the log that follow it. The cap applies to the
// text stored per row, and each chained summary starts from the previous one,
// so the memory never grows past it: older detail fades by design.
// summaryMaxTokens leaves headroom over the character cap.
const (
	summaryMaxLen    = 6000
	summaryMaxTokens = summaryMaxLen / 3
)

// MaxIdentityLen caps a display name in runes.
const MaxIdentityLen = 32

package webmaster

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PlayCounter is one line of a version's play report: which kind of event,
// which key, how many times.
type PlayCounter struct {
	Kind string
	Key  string
	N    int64
}

// PlayReport is what happened to the version the model shipped. The model
// cannot see a browser console or a click, so the next prompt tells it how the
// page was used: loads, visitors, journal writes and refusals, state ops, and
// the alerts the page reported.
type PlayReport struct {
	Version  int64
	Age      time.Duration
	Visitors int64
	Counters []PlayCounter
	// Economy has one entry per visitor counter with earn, computed from the
	// schema and the holdings when the report is built.
	Economy []PlayEconomy
}

// PlayEconomy is how one earn counter is doing: who holds it and what they
// make, what its recipes cost in time, and whether the page earns twice.
type PlayEconomy struct {
	Key        string
	Holders    int
	TopRate    int64 // units per second of the fastest holder
	MedianRate int64
	// AddsPerMin is the page's own adds on this key per minute of the
	// version's age. Past EconomyAddsPerMinFlag the page ticks a timer too.
	AddsPerMin float64
	DoubleEarn bool
	Recipes    []PlayRecipe
}

// PlayRecipe is one recipe that costs an earn counter.
type PlayRecipe struct {
	Key   string
	Price int64
	// TopSecs and MedianSecs are seconds to earn Price at that holder's rate,
	// or SecsNever when the rate is 0.
	TopSecs    int64
	MedianSecs int64
	Bought     int64
	// NeverBought: nobody bought it on this version although holders exist.
	NeverBought bool
	// OutOfWindow: the median holder cannot earn the price within the
	// counter's income window.
	OutOfWindow bool
}

// SecsNever is the time to afford at a rate of 0.
const SecsNever int64 = -1

// EconomyAddsPerMinFlag is the adds per minute on an earn key above which the
// report flags a page that also adds on a timer.
const EconomyAddsPerMinFlag = 6.0

// playLineCap is the most lines the play report writes.
const playLineCap = 10

// RenderPlay writes the play report as plain text, at most ten lines. It says
// what happened, never what it means: the model draws its own conclusion.
func RenderPlay(play *PlayReport) string {
	if play == nil {
		return ""
	}
	var lines []string
	lines = append(lines, fmt.Sprintf(
		"PLAY ON THIS VERSION (v%d, shipped %s)",
		play.Version,
		playAge(play.Age),
	))
	if loads := playKindTotal(play.Counters, statKindLoad); loads > 0 || play.Visitors > 0 {
		lines = append(lines, fmt.Sprintf(
			"%s, %s",
			countWord(loads, "load"),
			countWord(play.Visitors, "visitor"),
		))
	}
	if line := playKindLine(play.Counters, statKindJournal); line != "" {
		lines = append(lines, "journal "+line)
	}
	if line := playKindLine(play.Counters, statKindState); line != "" {
		lines = append(lines, "state "+line)
	}
	if line := playAlertLine(play.Counters); line != "" {
		lines = append(lines, line)
	}

	// The economy lines are the last to go: the cap drops the lines before
	// them first, and never the header.
	var economy []string
	for _, item := range play.Economy {
		economy = append(economy, economyLine(item))
	}
	economy = economy[:min(len(economy), playLineCap-1)]
	for len(lines)+len(economy) > playLineCap && len(lines) > 1 {
		lines = lines[:len(lines)-1]
	}
	lines = append(lines, economy...)
	return strings.Join(lines, "\n")
}

// economyLine is one earn counter: holders and rates, then each recipe that
// costs it with its time to afford, then the flags.
func economyLine(e PlayEconomy) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s, %s/s top, %s/s median",
		e.Key, countWord(int64(e.Holders), "holder"), commas(e.TopRate), commas(e.MedianRate))
	recipes := e.Recipes
	if len(recipes) > 4 {
		recipes = recipes[:4]
	}
	for _, r := range recipes {
		fmt.Fprintf(&b, "; %s %s = %s top, %s median, %d bought",
			r.Key, commas(r.Price), humanSecs(r.TopSecs), humanSecs(r.MedianSecs), r.Bought)
		if r.NeverBought {
			b.WriteString(" (nobody has bought it)")
		}
		if r.OutOfWindow {
			b.WriteString(" (median holder cannot reach it within the income window)")
		}
	}
	if e.DoubleEarn {
		fmt.Fprintf(&b, "; page adds %.0f/min on it besides the passive income", e.AddsPerMin)
	}
	return b.String()
}

// humanSecs writes a duration as 40s, 49m, 23h or 5d; SecsNever is "never".
func humanSecs(secs int64) string {
	switch {
	case secs < 0:
		return "never"
	case secs < 60:
		return fmt.Sprintf("%ds", secs)
	case secs < 3600:
		return fmt.Sprintf("%dm", secs/60)
	case secs < 48*3600:
		return fmt.Sprintf("%dh", secs/3600)
	}
	return fmt.Sprintf("%dd", secs/86400)
}

// commas writes 1000000 as 1,000,000.
func commas(n int64) string { return groupDigits(n, ",") }

// SpacedInt writes 1000000 as 1 000 000 with no-break spaces, the grouping the
// admin shows and its integer input types.
func SpacedInt(n int64) string { return groupDigits(n, " ") }

func groupDigits(n int64, sep string) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + sep + s[i:]
	}
	return s
}

// The counter kinds the prompt reads. The handlers write these words into
// version_stats; a kind the prompt does not know is simply not shown.
const (
	statKindLoad    = "load"
	statKindJournal = "journal"
	statKindState   = "state"
	statKindAlert   = "alert"
)

// playBase groups one journal or state key: how many ops landed and why the
// rest were refused.
type playBase struct {
	key     string
	ok      int64
	refused map[string]int64
}

// playKindLine is one line for journal or state: the busiest keys with their
// refusals, keyed by the reason the handler already gave the page.
func playKindLine(counters []PlayCounter, kind string) string {
	bases := make(map[string]*playBase)
	base := func(key string) *playBase {
		if bases[key] == nil {
			bases[key] = &playBase{key: key, refused: make(map[string]int64)}
		}
		return bases[key]
	}
	for _, counter := range counters {
		switch counter.Kind {
		case kind:
			base(counter.Key).ok += counter.N
		case kind + "_refused":
			key, reason, ok := strings.Cut(counter.Key, ":")
			if !ok {
				key, reason = counter.Key, "refused"
			}
			base(key).refused[reason] += counter.N
		}
	}
	if len(bases) == 0 {
		return ""
	}

	list := make([]*playBase, 0, len(bases))
	for _, item := range bases {
		list = append(list, item)
	}
	sort.Slice(list, func(i, j int) bool {
		left, right := list[i], list[j]
		if left.total() != right.total() {
			return left.total() > right.total()
		}
		return left.key < right.key
	})
	if len(list) > 3 {
		list = list[:3]
	}

	segments := make([]string, 0, len(list))
	for _, item := range list {
		var parts []string
		if item.ok > 0 {
			parts = append(parts, fmt.Sprintf("%d ok", item.ok))
		}
		if refusals := item.refusedTotal(); refusals > 0 {
			parts = append(parts, fmt.Sprintf(
				"%d refused (%s)",
				refusals,
				topReasons(item.refused, 3),
			))
		}
		if len(parts) == 0 {
			continue
		}
		segments = append(segments, item.key+" "+strings.Join(parts, ", "))
	}
	return strings.Join(segments, "; ")
}

func (b *playBase) total() int64 { return b.ok + b.refusedTotal() }

func (b *playBase) refusedTotal() int64 {
	total := int64(0)
	for _, n := range b.refused {
		total += n
	}
	return total
}

// topReasons writes the busiest refusal reasons as "slow 12, cap 3".
func topReasons(reasons map[string]int64, limit int) string {
	type reasonCount struct {
		reason string
		n      int64
	}
	list := make([]reasonCount, 0, len(reasons))
	for reason, n := range reasons {
		list = append(list, reasonCount{reason, n})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].n != list[j].n {
			return list[i].n > list[j].n
		}
		return list[i].reason < list[j].reason
	})
	if len(list) > limit {
		list = list[:limit]
	}
	parts := make([]string, 0, len(list))
	for _, item := range list {
		parts = append(parts, fmt.Sprintf("%s %d", item.reason, item.n))
	}
	return strings.Join(parts, ", ")
}

// playAlertLine is the browser errors the current page reported, busiest
// first. The total counts every alert, not just the three shown.
func playAlertLine(counters []PlayCounter) string {
	total := int64(0)
	alerts := make([]PlayCounter, 0)
	for _, counter := range counters {
		if counter.Kind != statKindAlert {
			continue
		}
		total += counter.N
		alerts = append(alerts, counter)
	}
	if total == 0 {
		return ""
	}
	sort.Slice(alerts, func(i, j int) bool {
		if alerts[i].N != alerts[j].N {
			return alerts[i].N > alerts[j].N
		}
		return alerts[i].Key < alerts[j].Key
	})
	if len(alerts) > 3 {
		alerts = alerts[:3]
	}
	parts := make([]string, 0, len(alerts))
	for _, alert := range alerts {
		parts = append(parts, fmt.Sprintf("%s (%d)", alert.Key, alert.N))
	}
	word := "alerts"
	if total == 1 {
		word = "alert"
	}
	return fmt.Sprintf("%s %d: %s", word, total, strings.Join(parts, ", "))
}

func playKindTotal(counters []PlayCounter, kind string) int64 {
	total := int64(0)
	for _, counter := range counters {
		if counter.Kind == kind {
			total += counter.N
		}
	}
	return total
}

// countWord writes one event or many: "1 load", "42 loads".
func countWord(n int64, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// playAge keeps the report's timestamp short and relative.
func playAge(age time.Duration) string {
	switch {
	case age < time.Minute:
		return "just now"
	case age < time.Hour:
		return fmt.Sprintf("%dm ago", int(age.Minutes()))
	case age < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(age.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(age.Hours()/24))
	}
}

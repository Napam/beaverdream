package webmaster

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// StateKey is one model-declared entry in the state schema. Op decides how a
// visitor may change it; the handler owns the actual application.
//
// A counter with Scope "visitor" is a count each visitor owns. Max is then
// the most one visitor can hold and PerHour the most one visitor can gain in
// a rolling hour; 0 means the ceiling. A "recipe" is not a value at all: it
// trades the Cost counts for the Gain counts in one step.
type StateKey struct {
	Op      string           `json:"op"`
	Scope   string           `json:"scope,omitempty"`
	Label   string           `json:"label,omitempty"`
	Max     int64            `json:"max,omitempty"`
	PerHour int64            `json:"per_hour,omitempty"`
	Options []string         `json:"options,omitempty"`
	Cost    map[string]int64 `json:"cost,omitempty"`
	Gain    map[string]int64 `json:"gain,omitempty"`
	// Earn is passive income on a visitor counter: producer counter name to
	// whole units per second for each unit of that producer held.
	Earn map[string]int64 `json:"earn,omitempty"`
	// EarnHours is how many hours of income an absent visitor is credited.
	// 0 with Earn set means DefaultEarnHours.
	EarnHours int `json:"earn_hours,omitempty"`
	// Growth is a recipe's price multiplier per unit held of its gain; 0 or
	// 1 is a flat price.
	Growth float64 `json:"growth,omitempty"`
}

// EarnWindowHours is the offline accrual window of a counter with Earn.
func (k StateKey) EarnWindowHours() int {
	if k.EarnHours <= 0 {
		return DefaultEarnHours
	}
	return k.EarnHours
}

// RecipePrice is ceil(base * growth^held), clamped to MaxVisitorHolding. A
// growth of 1 or less is a flat price. The math is float64 (math.Pow and
// math.Ceil), exact for results under 2^53, which MaxVisitorHolding is.
func RecipePrice(base int64, growth float64, held int64) int64 {
	if base <= 0 {
		return 0
	}
	if growth <= 1 || held <= 0 {
		return min(base, MaxVisitorHolding)
	}
	price := math.Ceil(float64(base) * math.Pow(growth, float64(held)))
	if math.IsNaN(price) || price >= float64(MaxVisitorHolding) {
		return MaxVisitorHolding
	}
	return int64(price)
}

// RecipeTotal sums the n successive prices from held, each clamped like
// RecipePrice, and clamps the sum to MaxVisitorHolding.
func RecipeTotal(base int64, growth float64, held, n int64) int64 {
	var total int64
	for i := range n {
		total += RecipePrice(base, growth, held+i)
		if total >= MaxVisitorHolding {
			return MaxVisitorHolding
		}
	}
	return total
}

// ScopeVisitor marks a counter that every visitor holds on their own.
const ScopeVisitor = "visitor"

// Visitor reports a per-visitor counter.
func (k StateKey) Visitor() bool { return k.Op == "counter" && k.Scope == ScopeVisitor }

// Global reports a value everyone shares: a counter, list or choice.
func (k StateKey) Global() bool { return !k.Visitor() && k.Op != "recipe" }

// HoldingCap is the most one visitor can hold of a visitor counter.
func (k StateKey) HoldingCap() int64 {
	if k.Max <= 0 || k.Max > MaxVisitorHolding {
		return MaxVisitorHolding
	}
	return k.Max
}

// HourCap is the most one visitor can gain of a visitor counter in an hour.
// A counter without per_hour carries no cap, so it reads as the ceiling.
func (k StateKey) HourCap() int64 {
	if k.PerHour <= 0 || k.PerHour > MaxVisitorPerHour {
		return MaxVisitorPerHour
	}
	return k.PerHour
}

// ParseStateSchema reads a stored state schema. A broken one reads as
// empty, so a bad row cannot open writes to undeclared keys.
func ParseStateSchema(raw string) map[string]StateKey {
	schema := make(map[string]StateKey)
	if strings.TrimSpace(raw) == "" {
		return schema
	}
	if err := json.Unmarshal([]byte(raw), &schema); err != nil {
		return make(map[string]StateKey)
	}
	return schema
}

// StateKeyInput is one declared state key or recipe.
type StateKeyInput struct {
	Name    string           `json:"name"`
	Op      string           `json:"op"`
	Scope   string           `json:"scope"`
	Label   string           `json:"label"`
	Max     int64            `json:"max"`
	PerHour int64            `json:"per_hour"`
	Options []string         `json:"options"`
	Cost    map[string]int64 `json:"cost"`
	Gain    map[string]int64 `json:"gain"`

	Earn      map[string]int64 `json:"earn"`
	EarnHours int              `json:"earn_hours"`
	Growth    float64          `json:"growth"`
}

// CleanStateSchema validates the model's state keys and recipes and stores
// them as one compact JSON object. Only declared keys can be written, so a
// visitor cannot invent state the model did not ask for.
func CleanStateSchema(keys []StateKeyInput) (string, error) {
	if len(keys) > maxStateKeys {
		return "", fmt.Errorf("at most %d state keys and recipes together", maxStateKeys)
	}

	schema := make(map[string]StateKey, len(keys))
	for _, input := range keys {
		name := strings.TrimSpace(input.Name)
		if !validStateName(name) {
			return "", fmt.Errorf("bad state key %q: use lowercase letters, digits, _ or -", name)
		}
		if _, exists := schema[name]; exists {
			return "", fmt.Errorf("duplicate state key %q", name)
		}
		scope := strings.TrimSpace(input.Scope)
		if scope != "" && scope != "global" && scope != ScopeVisitor {
			return "", fmt.Errorf("state key %q: scope is global or visitor", name)
		}
		if scope == ScopeVisitor && input.Op != "counter" {
			return "", fmt.Errorf("state key %q: only a counter can have scope visitor", name)
		}

		if input.Growth != 0 && input.Op != "recipe" {
			return "", fmt.Errorf("state key %q: growth belongs on a recipe", name)
		}
		if input.EarnHours < 0 || input.EarnHours > MaxEarnHours {
			return "", fmt.Errorf("state key %q: earn_hours must be 1 to %d", name, MaxEarnHours)
		}

		key := StateKey{Op: input.Op}
		switch input.Op {
		case "counter":
			if scope == ScopeVisitor {
				key.Scope = ScopeVisitor
				key.Label = truncateRunes(CleanStateValue(input.Label), maxStateLabel)
				key.Max = clampPositive(input.Max, MaxVisitorHolding)
				key.PerHour = clampPositive(input.PerHour, MaxVisitorPerHour)
				if len(input.Earn) > 0 {
					key.Earn = input.Earn
					key.EarnHours = input.EarnHours
				} else if input.EarnHours != 0 {
					return "", fmt.Errorf("state key %q: earn_hours needs earn", name)
				}
			} else if len(input.Earn) > 0 || input.EarnHours != 0 {
				return "", fmt.Errorf(
					"state key %q: earn and earn_hours belong on a counter with scope visitor",
					name,
				)
			}
		case "list":
			key.Max = input.Max
			if key.Max <= 0 {
				key.Max = defaultListMax
			}
			if key.Max > maxStateList {
				key.Max = maxStateList
			}
		case "choice":
			if len(input.Options) < minStateOpts || len(input.Options) > maxStateOpts {
				return "", fmt.Errorf("choice %q needs 2 to %d options", name, maxStateOpts)
			}
			for _, option := range input.Options {
				option = CleanStateValue(option)
				if option == "" {
					return "", fmt.Errorf("choice %q has an empty option", name)
				}
				key.Options = append(key.Options, option)
			}
		case "recipe":
			key.Cost = input.Cost
			key.Gain = input.Gain
			if input.Growth != 0 {
				if math.IsNaN(input.Growth) || input.Growth < 1 || input.Growth > MaxRecipeGrowth {
					return "", fmt.Errorf(
						"recipe %q: growth must be 1.0 to %.1f, or left out for a flat price",
						name,
						MaxRecipeGrowth,
					)
				}
				if input.Growth > 1 {
					key.Growth = input.Growth
				}
			}
		default:
			return "", fmt.Errorf(
				"unknown state op %q, use counter, list, choice or recipe", input.Op)
		}
		schema[name] = key
	}

	// Recipes name visitor counters, which may be declared after them.
	for name, key := range schema {
		if len(key.Earn) > 0 {
			if len(key.Earn) > MaxEarnProducers {
				return "", fmt.Errorf(
					"state key %q: earn takes at most %d producers",
					name,
					MaxEarnProducers,
				)
			}
			for producer, rate := range key.Earn {
				if producer == name || !schema[producer].Visitor() {
					return "", fmt.Errorf(
						"state key %q: earn names %q, which must be another counter with scope visitor",
						name,
						producer,
					)
				}
				if rate < 1 || rate > MaxEarnRate {
					return "", fmt.Errorf(
						"state key %q: earn rate for %q must be 1 to %d a second",
						name,
						producer,
						MaxEarnRate,
					)
				}
			}
		}
		if key.Op != "recipe" {
			continue
		}
		if err := checkRecipeSide(schema, name, "cost", key.Cost); err != nil {
			return "", err
		}
		if err := checkRecipeSide(schema, name, "gain", key.Gain); err != nil {
			return "", err
		}
		for item := range key.Cost {
			if _, ok := key.Gain[item]; ok {
				return "", fmt.Errorf("recipe %q has %q in both cost and gain", name, item)
			}
		}
		if key.Growth > 1 && len(key.Gain) != 1 {
			return "", fmt.Errorf(
				"recipe %q: growth needs exactly one gain key, the thing the price rises with",
				name,
			)
		}
		if key.Growth > 1 {
			for item, amount := range key.Gain {
				if amount != 1 {
					return "", fmt.Errorf(
						"recipe %q: growth needs a gain of exactly 1 of %q",
						name, item,
					)
				}
				if len(schema[item].Earn) > 0 {
					return "", fmt.Errorf(
						"recipe %q: growth cannot price against %q, "+
							"which earns on its own; its price would move between pushes",
						name, item,
					)
				}
			}
		}
		for item, amount := range key.Cost {
			target := schema[item]
			if amount > target.HoldingCap() {
				return "", fmt.Errorf(
					"recipe %q is unreachable: costs %d %q, which holds at most %d",
					name, amount, item, target.HoldingCap())
			}
			if target.PerHour > 0 && len(target.Earn) == 0 && amount > target.PerHour {
				return "", fmt.Errorf(
					"recipe %q is unreachable: costs %d %q, a visitor can gain at most %d an hour",
					name, amount, item, target.PerHour)
			}
		}
	}

	data, err := json.Marshal(schema)
	if err != nil {
		return "", fmt.Errorf("encode state schema: %w", err)
	}
	return string(data), nil
}

func checkRecipeSide(
	schema map[string]StateKey,
	recipe, side string,
	items map[string]int64,
) error {
	if len(items) < 1 || len(items) > maxRecipeSide {
		return fmt.Errorf("recipe %q needs 1 to %d entries in %s", recipe, maxRecipeSide, side)
	}
	for item, amount := range items {
		if !schema[item].Visitor() {
			return fmt.Errorf(
				"recipe %q %s names %q, which is not a counter with scope visitor",
				recipe, side, item)
		}
		if amount < 1 || amount > MaxVisitorAmount {
			return fmt.Errorf(
				"recipe %q %s for %q must be 1 to %d", recipe, side, item, MaxVisitorAmount)
		}
	}
	return nil
}

// clampPositive keeps 0 for "no cap, the ceiling" and clamps anything else
// into 1..ceiling.
func clampPositive(value, ceiling int64) int64 {
	if value <= 0 {
		return 0
	}
	return min(value, ceiling)
}

func validStateName(name string) bool {
	if name == "" || len([]rune(name)) > maxStateName {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case (r == '_' || r == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

// CleanStateValue keeps visitor state to safe text. The page is trusted to
// display it as text, but stripping angle brackets keeps a careless script
// from turning state into stored HTML.
func CleanStateValue(value string) string {
	value = strings.Map(func(r rune) rune {
		switch r {
		case '<', '>', '"', '\'', '`', 0:
			return -1
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	return truncateRunes(value, maxStateValue)
}

package webmaster

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	// A feed is read once per page load and pushed on its own, so a key with
	// a fixed cadence (motion, cops) belongs apart from a rare one (seats,
	// chat). The cap is high enough that a big game can keep them separate.
	maxJournalKeys    = 32
	maxJournalName    = 32
	maxJournalRows    = 1000
	defaultJournalMax = 300
	// A row is pushed to every open page and kept up to the key's max, so
	// this stays a size bound, not a budget: room for a chat line or a game
	// row with many fields, not for a document.
	maxJournalPayload = 2048

	// maxSaveLen is the longest JSON text bd.save keeps for one name. The
	// browser gives an origin a few megabytes, shared by every name.
	maxSaveLen = 8192

	// JournalBurst and JournalRate are one visitor's write allowance for one
	// key: a burst of tokens, then a refill at JournalRate per second. The
	// prompt quotes both, so they live here with the rest of the contract.
	JournalBurst = 30
	JournalRate  = 20
)

// JournalKey is one model-declared append-only log. Max bounds how many rows
// are kept; Rules is the model's own counter, bumped when it changes the
// reducer so old rows do not replay through new code. Latest keeps only each
// visitor's newest row, for a presence feed that says where everyone is now.
// Items keeps one row per item and never trims, for things players make; Max
// is then how many items fit.
type JournalKey struct {
	Max    int  `json:"max,omitempty"`
	Rules  int  `json:"rules,omitempty"`
	Latest bool `json:"latest,omitempty"`
	Items  bool `json:"items,omitempty"`
}

// JournalStored is what the stored rows of one key say: the highest rules
// number on them, how many there are and whether they are items.
type JournalStored struct {
	Rules int
	Rows  int
	Items bool
}

// JournalState is one key as the prompt sees it right now: the newest match,
// its rules number, how many rows are stored, and the newest rows of the match
// being played.
type JournalState struct {
	Match int
	Rules int
	Max   int
	Rows  int
	Last  []JournalTailRow
}

// JournalTailRow is one recent row as the prompt shows it, in the shape the
// reducer gets, minus the stamps that are the same for every row of a match.
type JournalTailRow struct {
	ID      int64           `json:"id"`
	Visitor string          `json:"visitor"`
	Match   int             `json:"match"`
	Item    string          `json:"item,omitempty"`
	Payload json.RawMessage `json:"payload"`
}

// JournalKeyInput is one declared journal key as a caller writes it.
type JournalKeyInput struct {
	Name   string `json:"name"`
	Max    int    `json:"max"`
	Rules  int    `json:"rules"`
	Latest *bool  `json:"latest"`
	Items  *bool  `json:"items"`
}

// journalItem is what an item name can be.
var journalItem = regexp.MustCompile(`^[A-Za-z0-9_./:-]{1,64}$`)

// ValidJournalItem reports whether an append to an items key names a good item.
func ValidJournalItem(item string) bool {
	return journalItem.MatchString(item)
}

// ParseJournalSchema reads the stored schema. A broken schema declares no
// keys, so nothing is writable. Keys are normalized on the way out, so a
// hand-edited zero cannot reach the trim or the rules stamp.
func ParseJournalSchema(raw string) map[string]JournalKey {
	schema := make(map[string]JournalKey)
	if strings.TrimSpace(raw) == "" {
		return schema
	}
	_ = json.Unmarshal([]byte(raw), &schema)
	for name, key := range schema {
		schema[name] = normalizeJournalKey(key)
	}
	return schema
}

// normalizeJournalKey fills the defaults the writer and the reader share: a
// key with no max or rules gets the default, and the row cap applies. Latest
// has no default to fill, so it is carried through as declared.
func normalizeJournalKey(key JournalKey) JournalKey {
	if key.Max <= 0 {
		key.Max = defaultJournalMax
	}
	if key.Max > maxJournalRows {
		key.Max = maxJournalRows
	}
	if key.Rules <= 0 {
		key.Rules = 1
	}
	return key
}

// cleanJournalSchema validates the model's journal keys and stores them as a
// compact JSON object.
func cleanJournalSchema(keys []JournalKeyInput) (string, error) {
	if len(keys) > maxJournalKeys {
		return "", fmt.Errorf("at most %d journal keys", maxJournalKeys)
	}

	schema := make(map[string]JournalKey, len(keys))
	for _, input := range keys {
		name := strings.TrimSpace(input.Name)
		if !validStateName(name) || len([]rune(name)) < 3 ||
			len([]rune(name)) > maxJournalName {
			return "", fmt.Errorf(
				"bad journal key %q: 3 or more of lowercase letters, digits, _ or -",
				name,
			)
		}
		if _, exists := schema[name]; exists {
			return "", fmt.Errorf("duplicate journal key %q", name)
		}

		key := JournalKey{Max: input.Max, Rules: input.Rules}
		if input.Latest != nil {
			key.Latest = *input.Latest
		}
		if input.Items != nil {
			key.Items = *input.Items
		}
		if key.Items && key.Latest {
			return "", fmt.Errorf(
				"journal key %q cannot be both items and latest; send one of them as false",
				name,
			)
		}
		schema[name] = normalizeJournalKey(key)
	}

	data, err := json.Marshal(schema)
	if err != nil {
		return "", fmt.Errorf("encode journal schema: %w", err)
	}
	return string(data), nil
}

// journalRules picks the stored rules number for one key in a schema write.
// declared is the key in the current schema, if it is there, and used is the
// highest rules number already stamped on stored rows of that key. A rules
// number that rows already carry belongs to the reducer that wrote them, so a
// bump, a new key or a key declared again after it was dropped skips past
// used. Keeping the declared number is the one way to keep the old rows.
// raised reports that the number moved past what was asked.
func journalRules(
	requested int,
	declared JournalKey,
	isDeclared bool,
	used int,
) (rules int, raised bool, err error) {
	if isDeclared {
		switch {
		case requested <= 0 || requested == declared.Rules:
			return declared.Rules, false, nil
		case requested < declared.Rules:
			return 0, false, fmt.Errorf(
				"cannot go down from %d; old rows would replay through new code",
				declared.Rules,
			)
		}
	}
	if used > 0 && requested <= used {
		return used + 1, true, nil
	}
	return requested, false, nil
}

// CleanJournalSchema validates declared journal keys against the schema they
// replace and what stored rows carry, so a key declared again never reuses a
// rules number older rows hold, and items rows are never hidden or trimmed. It
// returns the stored schema and notes for the caller about what it changed.
func CleanJournalSchema(
	keys []JournalKeyInput,
	current map[string]JournalKey,
	stored map[string]JournalStored,
) (string, []string, error) {
	var notes []string
	for i := range keys {
		name := strings.TrimSpace(keys[i].Name)
		old, ok := current[name]
		have := stored[name]
		if keys[i].Items == nil {
			kept := old.Items
			if have.Rows > 0 {
				kept = have.Items
			}
			keys[i].Items = &kept
		}
		if have.Rows > 0 && *keys[i].Items != have.Items {
			return "", nil, fmt.Errorf(
				"items for %q cannot change, because it has %d stored rows. Keep it as it is, "+
					"or declare a new key name and keep reading the old one",
				name, have.Rows,
			)
		}
		if have.Rows > 0 && have.Items {
			if keys[i].Rules > have.Rules {
				return "", nil, fmt.Errorf(
					"rules for %q cannot be raised, because it holds %d stored items players made. "+
						"Keep the rules, put a format version in the payload and read both formats, "+
						"or declare a new key name and keep reading the old one",
					name,
					have.Rows,
				)
			}
			if ok && keys[i].Rules > 0 && keys[i].Rules < have.Rules {
				return "", nil, fmt.Errorf("rules for %q cannot go down from %d", name, have.Rules)
			}
			keys[i].Rules = have.Rules
		} else {
			rules, bumped, err := journalRules(keys[i].Rules, old, ok, have.Rules)
			if err != nil {
				return "", nil, fmt.Errorf("rules for %q %s", name, err.Error())
			}
			if bumped {
				notes = append(notes, fmt.Sprintf(
					"rules for %q raised to %d, because stored rows already carry %d",
					name, rules, have.Rules,
				))
			}
			if have.Rows > 0 && rules > have.Rules {
				notes = append(notes, fmt.Sprintf(
					"the page will no longer see %d stored rows of %q",
					have.Rows, name,
				))
			}
			keys[i].Rules = rules
		}
		if ok && keys[i].Max <= 0 {
			keys[i].Max = old.Max
		}
		if have.Items &&
			normalizeJournalKey(JournalKey{Max: keys[i].Max}).Max < have.Rows {
			keys[i].Max = have.Rows
			notes = append(notes, fmt.Sprintf(
				"max for %q is %d, because it holds that many stored items", name, have.Rows,
			))
		}
		// latest is opt-in per key and a plain bool cannot tell an omitted
		// flag from false, so an omitted one keeps what the key declared.
		if ok && keys[i].Latest == nil {
			kept := old.Latest
			keys[i].Latest = &kept
		}
	}
	schema, err := cleanJournalSchema(keys)
	if err != nil {
		return "", nil, err
	}
	return schema, notes, nil
}

// FitJournalSchema makes a schema about to become current agree with the
// stored rows about which keys hold items. A restored version, or a turn that
// ran while rows arrived, can disagree, and its page would then trim or hide
// what players made. A key the schema leaves out stays out.
func FitJournalSchema(raw string, stored map[string]JournalStored) string {
	schema := ParseJournalSchema(raw)
	changed := false
	for name, key := range schema {
		have := stored[name]
		if have.Rows == 0 {
			continue
		}
		fit := key
		fit.Items = have.Items
		if have.Items {
			fit.Latest = false
			fit.Rules = have.Rules
			fit.Max = max(fit.Max, min(have.Rows, maxJournalRows))
		}
		if fit != key {
			schema[name] = fit
			changed = true
		}
	}
	if !changed {
		return raw
	}
	data, err := json.Marshal(schema)
	if err != nil {
		return raw
	}
	return string(data)
}

// RefitJournalNote tells the webmaster how the schema its turn stored differs
// from the one it asked for, after FitJournalSchema. It is empty when they
// agree.
func RefitJournalNote(asked, stored string) string {
	want, got := ParseJournalSchema(asked), ParseJournalSchema(stored)
	var notes []string
	for name, key := range want {
		kept := got[name]
		switch {
		case key == kept:
		case key.Items && !kept.Items:
			notes = append(notes, fmt.Sprintf(
				"journal %q stayed an ordinary key, so the page's item appends are refused: "+
					"declare a new key name with items and keep reading this one", name,
			))
		case !key.Items && kept.Items:
			notes = append(notes, fmt.Sprintf(
				"journal %q stayed an items key, so appends without an item are refused: "+
					"keep items on and pass an item", name,
			))
		case key.Rules != kept.Rules:
			notes = append(notes, fmt.Sprintf(
				"journal %q kept rules %d, so a page built for rules %d is refused: "+
					"declare rules %d and version the payload instead",
				name, kept.Rules, key.Rules, kept.Rules,
			))
		default:
			notes = append(notes, fmt.Sprintf(
				"journal %q has max %d to hold its stored items", name, kept.Max,
			))
		}
	}
	if len(notes) == 0 {
		return ""
	}
	sort.Strings(notes)
	return "rows written during your turn changed the schema you shipped. " +
		strings.Join(notes, "; ")
}

// journalCall matches the runtime call that opens one feed. The guard asks for
// the call, not the bare key: a key like chat appears in ordinary prose long
// after the script that used it is gone.
func journalCall(key string) *regexp.Regexp {
	return regexp.MustCompile(`bd\.journal\(\s*["']` + regexp.QuoteMeta(key) + `["']\s*\)`)
}

// journalText is the markup the model wrote, where its scripts live.
func journalText(site Site) string {
	return site.HTML
}

// MissingJournalKeys names declared keys the page no longer opens with
// bd.journal("key"). A key no script opens cannot be used, and its rows
// become unreachable.
func MissingJournalKeys(site Site) []string {
	schema := ParseJournalSchema(site.JournalSchema)
	if len(schema) == 0 {
		return nil
	}
	text := journalText(site)
	missing := make([]string, 0, len(schema))
	for key := range schema {
		if !journalCall(key).MatchString(text) {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	return missing
}

// DroppedJournalWarning names removed keys the revised page still opens.
func DroppedJournalWarning(current, next Site) string {
	declared := ParseJournalSchema(next.JournalSchema)
	var dropped []string
	for key := range ParseJournalSchema(current.JournalSchema) {
		if _, ok := declared[key]; !ok && journalCall(key).MatchString(next.HTML) {
			dropped = append(dropped, key)
		}
	}
	if len(dropped) == 0 {
		return ""
	}
	sort.Strings(dropped)
	return fmt.Sprintf(
		"the page still opens %s, which this schema omits; its writes will be refused",
		strings.Join(dropped, ", "),
	)
}

// CleanJournalPayload keeps a journal write small and valid. The server never
// reads the payload, so this only bounds size and requires a JSON object:
// a scalar or null would make a page's reducer throw for everyone.
func CleanJournalPayload(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "{}", nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return "", fmt.Errorf("payload is not valid JSON")
	}
	data := buf.Bytes()
	if len(data) == 0 || data[0] != '{' {
		return "", fmt.Errorf("payload must be a JSON object")
	}
	if len(data) > maxJournalPayload {
		return "", fmt.Errorf("payload is longer than %d bytes", maxJournalPayload)
	}
	return string(data), nil
}

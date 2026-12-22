package webmaster

import (
	"encoding/json"
	"fmt"

	"github.com/Napam/beaverdream/lib/webmaster/skills"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/shared"
)

// toolParams advertises the changeset tools. Every extra knob is another way a
// small model can produce broken output.
func toolParams() []openai.ChatCompletionToolUnionParam {
	return []openai.ChatCompletionToolUnionParam{
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "edit",
			Description: openai.String(
				"Change part of the stylesheet or the html without resending it. " +
					"Replaces the exact text old with new. Empty old appends new at the end.",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"target": map[string]any{
						"type": "string",
						"enum": []string{targetCSS, targetHTML},
					},
					"old": map[string]any{
						"type": "string",
						"description": "Text copied exactly from the field after any earlier edits, unique in it. " +
							"Keep it short: just enough to be unique. Empty to append.",
					},
					"new": map[string]any{
						"type":        "string",
						"description": "Replacement text. Empty deletes old.",
					},
				},
				"required": []string{"target", "old", "new"},
			},
		}),
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "set_site",
			Description: openai.String(
				"Replace the stylesheet, the html, or both: a restyle, a new layout, or a " +
					"different kind of page. Only the fields you send change.",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"css": map[string]any{
						"type":        "string",
						"description": "CSS rules without a style tag.",
					},
					"html": map[string]any{
						"type":        "string",
						"description": "Everything inside body. Must contain {{posts}}.",
					},
				},
			},
		}),
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "set_state_schema",
			Description: openai.String(
				"Declare the state the page can read and write. " +
					"counter increments, list appends a short string, choice tallies an option. " +
					"A counter with scope visitor is a whole-number count each visitor owns; " +
					"a recipe trades cost counts for gain counts. Send every key you keep.",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"keys": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"name": map[string]any{
									"type":        "string",
									"description": "Lowercase letters, digits, _ or -.",
								},
								"op": map[string]any{
									"type": "string",
									"enum": []string{"counter", "list", "choice", "recipe"},
								},
								"scope": map[string]any{
									"type": "string",
									"enum": []string{"global", "visitor"},
									"description": "For counter: global (one shared count, the default) " +
										"or visitor (each visitor holds their own).",
								},
								"label": map[string]any{
									"type":        "string",
									"description": "For a visitor counter: a name for the admin and the prompt. The page never sees it.",
								},
								"max": map[string]any{
									"type": "integer",
									"description": "For list: how many entries to keep. " +
										"For a visitor counter: the most one visitor can hold.",
								},
								"per_hour": map[string]any{
									"type":        "integer",
									"description": "For a visitor counter: the most one visitor can gain in any rolling hour. Spending does not give it back. Leave out for no cap.",
								},
								"earn": map[string]any{
									"type":                 "object",
									"additionalProperties": map[string]any{"type": "integer"},
									"description": "For a visitor counter: passive income, producer counter name to whole units " +
										"per second for each unit of that producer held. At most 8 producers, each another visitor counter.",
								},
								"earn_hours": map[string]any{
									"type":        "integer",
									"description": "With earn: hours of income an absent visitor is credited, 1 to 24. Default 8.",
								},
								"growth": map[string]any{
									"type": "number",
									"description": "For recipe: price multiplier for each unit already held of the recipe's single gain key, " +
										"1.0 to 2.0. Needs exactly one gain key, with a gain of 1, and that key has no earn. Leave out for a flat price.",
								},
								"cost": map[string]any{
									"type":                 "object",
									"additionalProperties": map[string]any{"type": "integer"},
									"description":          "For recipe: visitor counters paid, name to amount.",
								},
								"gain": map[string]any{
									"type":                 "object",
									"additionalProperties": map[string]any{"type": "integer"},
									"description":          "For recipe: visitor counters received, name to amount.",
								},
								"options": map[string]any{
									"type":        "array",
									"items":       map[string]any{"type": "string"},
									"description": "For choice: the allowed values.",
								},
							},
							"required": []string{"name", "op"},
						},
					},
				},
				"required": []string{"keys"},
			},
		}),
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "set_journal_schema",
			Description: openai.String(
				"Declare the append-only event logs the page writes and folds. " +
					"Anything players make and expect to find again goes in an items key. " +
					"One key is one feed: a game's moves, a chat, votes, a guestbook. " +
					"Send every key you keep. Omitted keys become unavailable to the page; " +
					"their rows remain stored. Omitted rules keep the key's current number.",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"keys": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"name": map[string]any{
									"type":        "string",
									"description": "Lowercase letters, digits, _ or -. Open it in a page script with bd.journal(\"KEY\"), using the actual name as a single- or double-quoted literal.",
								},
								"max": map[string]any{
									"type": "integer",
									"description": fmt.Sprintf(
										"Rows this key keeps across all matches; older rows "+
											"are deleted for everyone. On an items key it is how many "+
											"items fit: nothing is deleted and a new item past it is "+
											"refused. Omit to keep the current value; a "+
											"new key starts at %d, max %d. At 16 updates a second "+
											"from 5 players, %d rows is a few seconds of history.",
										defaultJournalMax,
										maxJournalRows,
										defaultJournalMax,
									),
								},
								"rules": map[string]any{
									"type": "integer",
									"description": "Omit to keep the current number. Raise it only " +
										"when old rows would mean something different to the new " +
										"reduce(); a style or render change keeps it. Rows under " +
										"older rules are ignored. An items key with stored rows " +
										"refuses a raise: version the payload and read old formats.",
								},
								"latest": map[string]any{
									"type": "boolean",
									"description": "Keep only each visitor's newest row for this " +
										"key, replacing their earlier row of the same match. For " +
										"presence and positions, not history. Leaving it out " +
										"keeps the value the key already has; send false to " +
										"turn it off.",
								},
								"items": map[string]any{
									"type": "boolean",
									"description": "Keep one row per item, never trimmed, for " +
										"drawings, buildings, levels and placed objects. Every " +
										"append names its item: feed.append(payload, {item: " +
										"'canvas3/7'}), 1 to 64 letters, digits or _ . / : -, " +
										"and replaces the earlier row of that item, whoever " +
										"wrote it. No matches, not with latest, and it cannot " +
										"change once the key has rows. Leaving it out keeps " +
										"the value the key already has.",
								},
							},
							"required": []string{"name"},
						},
					},
				},
				"required": []string{"keys"},
			},
		}),
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "load_skill",
			Description: openai.String(
				"Read a how-to for one kind of build before you make it. Its result is " +
					"the reference to build from and names the built-in modules it uses, " +
					"served by this page as beaverdream/<name>; import them instead of " +
					"pasting code. The page is not changed by this call. " +
					"Skills: " + skills.Summaries() + ".",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{
						"type": "string",
						"enum": skills.Names(),
					},
				},
				"required": []string{"name"},
			},
		}),
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "say",
			Description: openai.String(
				"Post a short message in the room right now, signed Naps. " +
					"Use it once, before you start work; your final answer goes in done's reply.",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"text": map[string]any{
						"type": "string",
						"description": fmt.Sprintf(
							"A short casual line, like \"sure, adding a sun\". Plain text. "+
								"Max %d characters.",
							MaxSayLen,
						),
					},
				},
				"required": []string{"text"},
			},
		}),
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "done",
			Description: openai.String(
				"End your turn. reason is your one-line log entry; reply, when " +
					"you give one, is posted in the room for everyone. Call it even " +
					"when you keep the page as it is.",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"reason": map[string]any{
						"type": "string",
						"description": fmt.Sprintf(
							"One short sentence for your own log: what this turn did or why. "+
								"Players can read it in the progress popup, so write it for them. Max %d characters.",
							maxReasonLen,
						),
					},
					"reply": map[string]any{
						"type": "string",
						"description": fmt.Sprintf(
							"Your answer, posted in the room as a post signed Naps. "+
								"Answer questions here in plain text, short and casual, like "+
								"talking to a friend you play with. Omit it when "+
								"you have nothing to tell the visitors. >>12 links to post 12. Max %d characters.",
							MaxReplyLen,
						),
					},
					"notes": map[string]any{
						"type": "string",
						"description": fmt.Sprintf(
							"Private notes to your future self: positions, promises, "+
								"grudges, running jokes. Replaces your notes. Omit to keep them. "+
								"Max %d characters.",
							MaxNotesLen,
						),
					},
				},
				"required": []string{"reason"},
			},
		}),
	}
}

// ToolInfo is one tool the webmaster can call, as the model sees it. The admin
// panel reads this list, so it comes from the same definitions the requests use.
type ToolInfo struct {
	Name        string
	Description string
	// Parameters is the request schema as indented JSON, for reading.
	Parameters string
}

// Tools lists the changeset tools in the order a request advertises them.
func Tools() []ToolInfo {
	var out []ToolInfo
	for _, tool := range toolParams() {
		fn := tool.OfFunction
		if fn == nil {
			continue
		}
		parameters, err := json.MarshalIndent(fn.Function.Parameters, "", "  ")
		if err != nil {
			parameters = nil
		}
		out = append(out, ToolInfo{
			Name:        fn.Function.Name,
			Description: fn.Function.Description.Or(""),
			Parameters:  string(parameters),
		})
	}
	return out
}

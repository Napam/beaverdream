// Package skills holds the how-tos the model reads on demand with
// load_skill. A body comes back as a tool result, so it stays out of the room
// log, the page and the system prompt. A body names the built-in module it
// uses and one short call site, except economy, which teaches the bd.state
// calls.
package skills

import "strings"

// Skill is one how-to: its name, the specifier of the built-in module it
// uses, the one-line summary in the tool description, and the body load_skill
// returns.
type Skill struct {
	Name    string
	Import  string
	Summary string
	Body    string
}

// All lists the skills in the order the tool describes them.
var All = []Skill{
	{
		Name:    "controls",
		Import:  "beaverdream/controls",
		Summary: "load when the post asks to move, jump, drive, fly, steer or change the camera or controls",
		Body:    controlsReference,
	},
	{
		Name:    "multiplayer",
		Import:  "beaverdream/net",
		Summary: "load when the post asks for anything players share or see of each other: poses, actions, shared state, hits, turns or one host",
		Body:    multiplayerReference,
	},
	{
		Name:    "feel",
		Import:  "beaverdream/feel",
		Summary: "load when the post asks for hits, impacts, shake, particles, sound effects or a punchier feel",
		Body:    feelReference,
	},
	{
		Name:    "audio",
		Import:  "beaverdream/audio",
		Summary: "load when the post asks for music, a song, a beat or a soundscape on the page",
		Body:    audioReference,
	},
	{
		Name:    "space",
		Import:  "beaverdream/space",
		Summary: "load when the post asks for walls, digging, destruction, line of sight, area damage or a grid",
		Body:    spaceReference,
	},
	{
		Name:    "entities",
		Import:  "beaverdream/entities",
		Summary: "load when the post asks for enemies, shots, cooldowns, charges, transforms or things that fight",
		Body:    entitiesReference,
	},
	{
		Name:    "paths",
		Import:  "beaverdream/paths",
		Summary: "load when the post asks how things get around walls: chasing, crowds, pathfinding or spacing",
		Body:    pathsReference,
	},
	{
		Name:    "random",
		Import:  "beaverdream/random",
		Summary: "load when the post asks for generated maps, dungeons, mazes, caves, decks, patterns or seeded art",
		Body:    randomReference,
	},
	{
		Name:    "canvas",
		Import:  "beaverdream/canvas",
		Summary: "load when the post asks to draw in 2D: sprites, tiles, camera, parallax, layering or light",
		Body:    canvasReference,
	},
	{
		Name:    "characters",
		Import:  "beaverdream/characters",
		Summary: "load when the post asks for a 3D figure, creature or vehicle, or a drawn walk cycle",
		Body:    charactersReference,
	},
	{
		Name:    "economy",
		Summary: "load when the post asks for coins, prices, upgrades, earning or big numbers; uses bd.state, no import",
		Body:    economyReference,
	},
}

// Body returns the body of the named skill.
func Body(name string) (string, bool) {
	for _, s := range All {
		if s.Name == name {
			return s.Body, true
		}
	}
	return "", false
}

// Names lists the skill names in registry order, for the tool's enum.
func Names() []string {
	names := make([]string, len(All))
	for i, s := range All {
		names[i] = s.Name
	}
	return names
}

// Summaries lists each skill for the load_skill description, with the module
// to import beside the words that trigger it.
func Summaries() string {
	lines := make([]string, len(All))
	for i, s := range All {
		lines[i] = s.Name + " ("
		if s.Import != "" {
			lines[i] += "import " + s.Import + "; "
		}
		lines[i] += s.Summary + ")"
	}
	return strings.Join(lines, "; ")
}

package skills

// randomReference is the random skill: a seeded generator, seeded noise and
// generators for mazes, dungeons, caves and scattered points. The model reads
// it with load_skill. The module at web/assets/bd/random.mjs is run by
// random_test.go, which checks that the same seed gives the same world, the
// draws stay in range, forks are independent, every maze, dungeon and cave is
// one connected region, and scattered points keep their gap; change both
// together.
const randomReference = `RANDOM REFERENCE:
Import from beaverdream/random when a page generates anything each visitor
must reproduce: terrain, a maze, a dungeon, a cave, loot, a deck, stars, art
from a post's text.

<script type="module">
import { rng, day, noise, maze, rooms, cave, scatter, hash } from 'beaverdream/random'

// Seed from what every page sees. Never Date.now() or Math.random.
const seed = day(bd.now())
const r = rng(seed), wallR = r.fork('walls'), lootR = r.fork('loot')

// A fork depends only on the seed and its name, so more loot draws never
// move the walls. r() is in [0, 1), r.int(lo, hi) includes both ends, and
// r.range, r.chance, r.pick, r.weighted({ common: 70, rare: 25, epic: 5 })
// and r.shuffle(list) (in place, returns the list) are also there.
</script>

Seeds: hash(text) turns text or a number into a stable 32-bit seed, and
day(ms, offsetDays) is the UTC date of a server time, with -1 for yesterday.
A feed's match or row seeds a new round, a post's id or body seeds art made
from it, and a value in shared state seeds a world a vote or the admin can
reroll.

Generators:
- noise(seed) returns n(x, y, octaves), smooth values in -1..1. A bigger
  scale makes wider hills; more octaves add finer detail.
- maze(w, h, r, loops), rooms(w, h, r, count, min, max) and
  cave(w, h, r, fill, steps) return { w, h, cells, wall(x, y) }. A cell is 1
  for wall and 0 for open, and wall is also true outside the area. rooms also
  sets rooms, each with x, y, w, h, cx, cy. Every room and every open cave
  cell is reachable; loops (0..1) adds maze shortcuts.
- scatter(w, h, gap, r, ok) places points at least gap apart and refuses a
  spot where ok(x, y) is false: trees, rocks, stars, pickups.

Passability feeds the same cells into other helpers:

<script type="module">
import { cave, rng } from 'beaverdream/random'
import * as paths from 'beaverdream/paths'

const cv = cave(80, 50, rng('cave:1'))
const open = (x, y) => !cv.wall(x, y)
const m = paths.map(cv.w, cv.h, 1, open)
</script>

THE RULE: use a seeded generator for anything each page rebuilds and must
agree on, including after a reload. Math.random is fine for local sparks and
shake, or for a sole simulator that publishes its results and restores them.

- Daily: seed with day(bd.now()), show the date and store that day in each
  result's payload so scores compare. A tab left open does not regenerate at
  midnight; rotate the puzzle on the next load, or when the page checks the
  date and rebuilds on purpose. A fresh timestamp would give each visitor a
  different world.
- Determinism: use only + - * / and Math.floor in generation; Math.sqrt is
  correctly rounded everywhere. Math.sin, Math.cos, Math.pow, Math.exp and
  Math.hypot can differ in the last digit between browsers, and one digit can
  grow into a different world.
- Generate once at load, in one place. Journal rows (a carve, a door) apply
  on top. Changing how the world is generated makes old rows describe a
  different world: bump the journal rules.
- Decks and bags: shuffle once per round, then deal in order. Refill a bag
  when it runs out instead of picking each item at random.
- Keep areas under 500 by 500 cells and scatter under 5000 points;
  generation runs on every visitor's page.
- A generator's output for a seed is a contract. Changing the algorithm
  changes every opted-in world on its next load, even when the API stays.
`

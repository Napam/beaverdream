package skills

// pathsReference is the paths skill: A* and a flow field over a grid of open
// cells, path following and spreading apart. The model reads it with
// load_skill. The module at web/assets/bd/paths.mjs is run by paths_test.go,
// which checks through the public find and flow results that A* finds the
// shortest way and agrees with the flow field on a random maze, the closest
// cell when the goal is shut in or off the map, corner cutting, the node
// budget, walkers arriving without entering a wall, and spreading; change
// both together.
const pathsReference = `PATHS REFERENCE:
Import from beaverdream/paths when enemies, units, pets or anything else must
find a way around walls instead of walking into the nearest one.

<script type="module">
import * as paths from 'beaverdream/paths'

// One map must read the same cells the walls use, such as the space grid:
const m = paths.map(g.w, g.h, g.size, (x, y) => !g.get(x, y))

// A few seekers with their own goals (a pet, a guard, a clicked spot):
const route = m.find(e.x, e.y, goal.x, goal.y)
const next = paths.follow(route, e.x, e.y, 0.3 * m.size)

// A crowd after the same targets (enemies after players, a wave after the
// exit): one flow for all of them.
const f = m.flow()
f.build(players)
const alsoNext = f.toward(e.x, e.y)
</script>

find returns the cell centers from the start to the goal, start excluded,
with path.reached. It returns null only when the start is inside a wall; a
goal that is shut in, off the map or past the cell budget gives the closest
route it found, with reached false. flow.dist is the walking distance in cells
to the nearest target, Infinity when none is reachable; flow.toward is null
then.

THE RULE: steer from a route or a flow built on the cells the walls use. A
walker that heads straight at a target grinds into the first wall.

- open is read live on every find and flow build, so a broken wall opens the
  way on the next call. Cached routes and fields are not updated by
  themselves: find again about every 0.5 s, spread over walkers by index, and
  rebuild a flow when a target enters a new cell or a cell changes, at most
  every 0.25 s.
- On a null route, stop or replan. Walk straight at the target only when the
  way is confirmed clear, such as space's g.sees. Otherwise it is a wall.
- Steering: take next, compute d to it, guard d > 0 before dividing, and add
  paths.apart(e, crowd, gap). Fill crowd from the space hash's near(), not
  every thing. e.face follows the movement.
- apart returns a push away from overlapping things. A zero distance still
  gets a unit push, so guard your own division.
- A walker wider than a cell needs open to test every cell it covers, or it
  scrapes corners. Diagonal steps already need both side cells open.
- 3D: x and y here are the ground, x and z in three.js. open tests the floor
  layer's cells. Flying things need no map.
- Size: a flow build visits every open cell once. Keep maps under 250 by 250
  cells, or path on a coarser map than the walls.
- Multiplayer: run shared enemy paths in the host step hook and send
  positions, not paths. Guests draw the actors they receive.
`

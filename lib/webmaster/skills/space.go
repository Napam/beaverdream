package skills

// spaceReference is the space skill: a grid world that rays, collision,
// damage and drawing all read, plus a spatial hash. The model reads it with
// load_skill. The module at web/assets/bd/space.mjs is run by space_test.go,
// which checks the rays in 2D and 3D, the carve and one far bigger than the
// grid, line of sight, hit points, restore and the hash at any reach; change
// both together.
const spaceReference = `SPACE REFERENCE:
Import from beaverdream/space for a world whose walls, buildings or ground
can be hit, broken, dug, seen through or collided with, and for many things
that must find each other.

<script type="module">
import * as space from 'beaverdream/space'

// 2D: d = 1 and z = 0. 3D: size 1 meter and y up.
const g = space.grid(w, h, d, size)
g.fill(x0, y0, z0, x1, y1, z1, hp) // boxes, inclusive
g.save()

// Each frame reads the same cells for bodies, shots and drawing:
const hit = g.ray(px, py, pz, vx, vy, vz, step)
if (hit) g.carve(hit.px, hit.py, hit.pz, radius, power)
</script>

A cell holds hit points: 0 empty, 1 to 255 solid. Collision, rays, damage and
drawing read those same cells, so a hole you see is a hole you can walk and
shoot through.

- g.get / g.set, g.solidAt(px, py, pz) and g.boxHits(box) answer what is
  solid. g.ray(ox, oy, oz, dx, dy, dz, max) returns the first solid cell with
  its distance t, the hit point and the face normal, or null. g.sees(a, b) is
  line of sight. g.carve(px, py, pz, r, power) returns how many cells broke.
- g.takeDirty() lists the changed chunks as "cx,cy,cz" keys, using the grid's
  floor(cell / 8) convention, so drawing rebuilds only those.
- g.save() keeps the current cells as an in-memory baseline; g.restore()
  returns to it. Neither persists. If the world must survive a reload or a
  trimmed journal, publish a snapshot or bound the carve history; an
  append-only carve log grows without limit.
- Bodies: test g.boxHits on each axis before moving along it, and stand when
  the box one unit lower hits.
- Fast things: move by g.ray from the old point along this step's velocity,
  cap max at the step distance, and stop at hit.t. hit.n is the face, for
  bounces and sparks.
- Hitscan and lasers: one g.ray per shot to max range, and draw the beam to
  the hit point. A repeat rate belongs to the page's input or frame loop.
- Damage: g.carve where it lands and scale the effect by the count it
  returns. Without power cells break at once; with power tough cells take
  several hits. Never fake damage by hiding a mesh or changing a shared
  material: that changes every cell or none.
- Draw: fillRect each solid cell in view for a small 2D grid, or use the
  canvas module's cached layer. In 3D, one InstancedMesh per chunk of 8 by 8
  by 8 cells, keyed by g.takeDirty(). Skip cells with all six neighbors
  solid, and shade by depth or hp so a hole's inside shows.
- Many things: rebuild a space.hash(size) every step by clearing it and
  adding each thing, with size about twice the usual r. Ask near(x, y, z, r,
  fn) for hits, pickups and crowding instead of every pair. near() includes
  the asker, so skip it.
- Size: keep the grid under 2 million cells. Make cells bigger before the
  world bigger.
- Multiplayer: a carve is a row { x, y, z, r, power }. Every page applies
  accepted rows in order to the saved world, so everyone sees the same holes.
  A new match restores.
`

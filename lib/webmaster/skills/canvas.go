package skills

// canvasReference is the canvas skill: sharp 2D drawing with a camera, a
// cached tile layer, autotiling, sprites from palettes, parallax, y sorting
// and a light layer. The model reads it with load_skill. It imports the
// served canvas module, which canvas_test.go runs against fake canvas
// services; change both together.
const canvasReference = `CANVAS REFERENCE:
Import the helpers from 'beaverdream/canvas' for anything drawn on a 2D
canvas: platformers, top-down games, roguelikes, sims, pixel art. Other skills
decide where things are; this one draws them sharp.

<script type="module">
import { view, camera, layer, autotile, sprite, solid, parallax, ysort, light } from 'beaverdream/canvas'

const v = view(canvas, true)        // true keeps pixel art crisp
const cam = camera(v, true)         // snap the world to device pixels
const sky = [ /* { depth, width, draw(ctx, x, y) } */ ]
const ground = layer(64, 64, 16, drawTile, 2)
const night = light(v)

function frame() {
  v.begin()                         // CSS px, backing store at the pixel ratio
  parallax(v, cam, sky)
  cam.begin()                       // world units from here to cam.end()
  ground.draw(v.ctx, cam)
  for (const thing of ysort(things)) drawThing(thing)
  cam.end()
  night.draw()
  drawHud(v.ctx)                    // screen px, after cam.end()
  requestAnimationFrame(frame)
}
</script>

THE RULE: the world is drawn in world units between cam.begin() and
cam.end(); the HUD is drawn in screen px after it. Mixing the two is most 2D
bugs: aim that misses, a HUD that scrolls away, sprites that drift on zoom.

- Setup: give the canvas its size in CSS (width:100%; height:100%), never
  with width="" alone. view follows the box times devicePixelRatio on resize;
  begin() draws in CSS px and clears. Pass true to view and camera for pixel
  art, false for smooth shapes. Layer res is cache px per world unit.
- Frame order: v.begin(), the sky, parallax, cam.begin(), the layer, things
  in ysort order, effects, cam.end(), the light, the HUD. Never create
  canvases, gradients, sprites or big arrays inside the frame.
- Camera: ease cam.x, cam.y toward the controls skill's camera goal and clamp
  there. Whole zoom numbers for pixel art. Put the feel skill's fx.shake.x, y
  into cam.shakeX, shakeY.
- Pointer: cam.toWorld(e.offsetX, e.offsetY); Math.floor(p.x / size) is the
  tile under the cursor. cam.toScreen(x, y) places screen-space things, and a
  world radius r is r * cam.zoom on screen.
- Tiles: one layer per map. drawTile reads the map and may use
  autotile(same, x, y) to learn which sides are edges (1 up, 2 right, 4 down,
  8 left). Vary tiles of one kind with a hash of x and y so a wall is not a
  stamp.
- Invalidation: after the map changes, call layer.mark(x0, y0, x1, y1); it
  also redraws neighbors whose edges may change. With the space skill,
  translate each dirty grid chunk into the layer's own chunk and tile
  conventions before marking; the modules share no chunk size or origin. A
  small map with no layer can loop over just cam.visible(size).
- Sprites: rows of text plus a palette, made once at load; unknown characters
  stay clear. Make the mirrored copy and pick by facing. Animation is a list
  of sprites switched by time. A hit flash is the same rows through
  solid(palette, '#fff') for a few frames.
- Readability: what the player can touch has the most contrast, the
  background the least. Enemies share one hue, pickups another, and neither
  matches the ground. Check the scene in gray.
- Depth: top-down worlds ysort everything that stands. A side view gets two
  or three parallax layers that fit the place, the far ones at a lower depth
  (about 0.2) and paler.
- Light: night, caves and torches. A day cycle sets dark from 0 to about 0.85
  for light(v). begin(dark), glow(x, y, r) in screen px for lamps, then draw()
  after the world.
`

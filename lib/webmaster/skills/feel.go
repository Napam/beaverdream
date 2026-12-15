package skills

// feelReference is the feel skill: shake, local hit stop, particles, squash,
// sound and rumble from one impact call. The page provides the event and sound
// tables, draws, and calls the module from web/assets/bd/feel.mjs, which
// feel_test.go imports and checks for the shake curve and its decay, distance
// falloff, an impact without a place, hum, hit stop, the particle pool, the
// spring and its cap, the sound gates, rumble, separate instances and the
// ZzFX-only path leaving the fallback context closed. Change both together.
const feelReference = `FEEL REFERENCE:
Use this when a page has actions: hits, shots, jumps, things breaking, a
score. Make every action answer the player, without being asked. The effects
live in a tested module; import it and keep the page's own event table. Do not
copy the code.

<script type="module">
  import { createEffects } from 'beaverdream/feel'
  import { zzfx, setVolume } from 'zzfx'

  const EVENTS = {
    shot: { trauma: 0.04, stop: 0,    burst: 3,  speed: 90,  life: 0.15, size: 2, tone: 880, buzz: 0 },
    hit:  { trauma: 0.35, stop: 0.06, burst: 12, speed: 220, life: 0.35, size: 3, sound: 'thud', buzz: 40 },
    kill: { trauma: 0.6,  stop: 0.12, burst: 32, speed: 320, life: 0.7,  size: 4, sound: 'boom', buzz: 120 }
  }
  const fx = createEffects(EVENTS)
  setVolume(0.3)
  fx.sounds({ thud: [, , 129, 0.01, , 0.15, , , , , , , , 5] }, zzfx)  // optional

  function frame(dt) {
    const g = fx.update(dt)           // step this page's own game with g
    fx.at.x = cam.x; fx.at.y = cam.y  // the listener, every frame
    // draw the world with g, then the particles and the shake
  }

  // On the frame something happens, never every frame:
  fx.impact('hit', { x, y }, 0.8, true)
</script>

A row means: trauma 0..1 adds shake, stop freezes this page for that many
seconds, burst is the particle count, speed (px/s) and life (s) shape them,
size is px, tone is a fallback blip pitch in Hz (0 is silent), buzz is rumble
in ms for the visitor it happened to. sound names a row of the table given to
fx.sounds and plays instead of the tone.

WIRING:
- One requestAnimationFrame for the page. fx.update(dt) returns the dt to step
  this page's own game with: capped at 1/30, and 0 during a hit stop. Particles
  and shake keep moving during the freeze. Pass the same dt to fx.settle.
- fx.at is the listener: set x and y (and z in 3D) to the camera or the
  visitor's avatar. Far events shake less and sound quieter. Left at the
  origin, every event on a large map plays as if it were in the corner.
- Call fx.impact on the frame something happens: a shot leaves, a hit lands, a
  body lands hard, a block breaks, something dies. strength 0..2 says how big:
  raw value over its range, damage over max hp, landing speed over jump speed.
  mine is true when this visitor did it or took it. Only those freeze this page
  and rumble.
- A held beam, an engine, a drill: fx.hum(0.1 to 0.3) every frame while it
  runs. It stops the frame it stops.
- A body that is hit: fx.pop(body, 0.2 to 0.4), then fx.settle(body, dt) each
  frame. Untouched bodies settle at zero. Draw scaled (1 + pop, 1 - pop), white
  while body.flash > 0.
- Draw with the shake. Canvas: ctx.save(), translate(fx.shake.x, fx.shake.y),
  rotate(fx.shake.roll), draw the world, restore(), then the HUD unshaken.
  3D: keep the follow position apart, then each frame set camera.position to
  it plus the shake / 100, call camera.lookAt(target), then apply the roll with
  camera.rotateZ(fx.shake.roll) around the camera's local axis. Never feed the
  shake back into the follow, or the camera drifts.
- Particles: fx.each(function (p, f) {...}) visits the live pool with fade 1 at
  birth and 0 at death. Canvas: fill at p.x, p.y, p.size * f wide, globalAlpha
  f. 3D: write a Points position buffer from fx.each each frame and move dead
  slots far away. Speeds and gravity are px, so divide them by about 40 for
  meters and flip the y axis. Keep a color or event on the page's own particle
  record if the layers need it.
- A mute: the M key and a small button toggle fx.muted, kept with
  bd.save('muted', fx.muted) and restored on load with bd.load('muted', false).
  Skip the key while the visitor types in the post form or any other field.
- Shared play: the feel stays local. Step shared actors with the shared frame
  dt, not with fx.update's return, because a hit stop is this page's screen and
  must never change authoritative simulation time. Apply each accepted action
  once, from the ordered row. An effect callback draws and sounds; it never
  replays collision, hit judgment or damage, or a replay would hurt twice.
  Replaying old rows rebuilds shared state without replaying their effects.

SOUND: a sound row is a ZzFX parameter array. Register rows once with
fx.sounds(rows, zzfx) and name a row on an event, or call
fx.sound(name, at, strength, mine). Never call zzfx at the call site: the
module is what applies the gesture gate, mute, distance volume, the 50 ms
repeat gap and the voice cap. Make a row from the shape, pitch and envelope
you want (volume, frequency, length, noise or shape, slide) and tune it by
ear. Keep volume under 1 and call setVolume(0.2 to 0.4) once. A sound over half
a second belongs to a moment, never to a shot. Changing one number changes the
sound a lot, so tune one at a time. Music is not in ZzFX: load the audio skill.

TUNING: a post that asks for more or less of something changes that event's
row in EVENTS and nothing else. A new kind of event is a new row. Keep the
order: a kill reads bigger than a hit, a hit bigger than a shot. Trauma 0.1 is
barely felt, 0.3 is clear, 0.6 is big. A burst of events caps at 1.

IN 3D:
- Animate the real thing. When armor comes off, move the armor's own meshes,
  not stand-in boxes. Aim at where a target is this frame, not where it was
  when the effect started, since bodies move and animate.
- When a visitor says they see nothing, check before touching color or glow:
  how big it is, how far from the camera, whether it is behind the camera or
  hidden, and how long it lasts. Most invisible effects are too small, too far
  away or too short.
- The same local feel applies in 3D: fx.at is the listener (set z too), and
  particles are written to a Points position buffer each frame.

MORE, where the action wants it: knockback and recoil from the hit direction;
a 0.08 to 0.15s windup and glow before a heavy move; a fading trail behind a
fast body; damage text rising and fading; speed lines or a wider FOV at speed;
a charge glow that scales the impact.
`

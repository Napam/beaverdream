package skills

// charactersReference is the characters skill: three.js figures from body
// plans, animated from how they move, plus the same motion for 2D. The model
// reads it with load_skill. The served module is web/assets/bd/characters.mjs;
// characters_test.go imports it with the vendored three.js and checks every
// plan, the gait and pose math, the look, actions and customization, and a
// kit made without three.js. Change the prose, the module and the tests
// together.
const charactersReference = `CHARACTERS:

Use this for anyone someone plays or meets: people, animals, pets, monsters,
robots and vehicles. The kit builds a body, a skeleton and a walk; the look
is yours. Import the module once and keep one kit per page:

<script type="module">
  import * as THREE from 'three'
  import { characterKit } from 'beaverdream/characters'

  const kit = characterKit(THREE)
  const r = kit.rig({
    plan: 'quadruped', height: 0.7, build: 1, head: 0.27, eyes: 0.26,
    leg: 0.32, snout: 0.55, extras: ['floppy', 'tail'],
    colors: { main: '#c98b55', second: '#8a5a33', muzzle: '#f7e6cc' },
    shade: 'toon', outline: true
  })
  scene.add(r.root)

  // Move the root, then pose. root.position is the feet, rotation.y the yaw.
  function frame(dt) {
    r.root.position.set(me.x, 0, me.z)
    r.root.rotation.y = me.yaw
    r.pose(dt)
  }
</script>

The kit has no house style. Every plan is a skeleton: the spec picks the
colors, proportions, material and extras, and r.add adds what makes the
character itself. A stock body is a starting point, not a finished look. Two
worlds on the same plan should still be told apart by silhouette, palette and
details. Design each character to fit the world, so heroes look like heroes
and animals like animals. A capsule with a ball on top is not a character,
and more glow does not make it one.

Plans, by how they move:
- Walkers: biped (two legs and arms), quadruped (four legs), bug (many
  splayed legs; legs 6 or 8, sideways true steps like a crab).
- Flyers and floaters: flyer (bird with wings and a beak; legs 0 hovers),
  blob (a ball with a face that hops), serpent (legless body that slithers),
  fish (tail, fins, swims), ghost (floats, rippling hem, no feet).
- Machines: vehicle (car; the cabin is the head joint), train, plane,
  helicopter, boat, rocket, balloon. They animate themselves from the root:
  wheels roll the distance, propellers and rotors spin up aloft, a plane
  banks and lifts its nose, a boat bobs, a rocket lights its flame, a balloon
  sways. Raise the root to fly; at y 0 they rest on wheels, skids, fins or the
  basket. A boat's root is the waterline; the hull sits r.draft below it.

Spec:
- height: ground to top. build: 0 slim to 1 chunky. head: head radius as a
  share of height. eyes: eye radius as a share of the head's. leg: hip to sole
  as a share of height (quadruped and bug). snout: a quadruped's face length
  in head radii; 0 round, 0.4 to 0.7 a muzzle, 0.8 to 1.4 a long face. hoof:
  a quadruped on hooves with slim lower legs and a hanging tail. sideways: a
  bug that walks sideways. length: body length for quadruped, serpent and the
  long machines. face false leaves eyes off. legs: a bug's count, 0 for a
  hovering flyer. shapes: { part: 'box', 'ball', 'cyl' or 'cone' } swaps a
  part's shape at the same size.
- colors: { main, second, skin, hair, muzzle, eye, outline, horn, glass }.
  main is the body, second the trim and limbs, muzzle the snout and beak,
  hair the biped's hair cap (null for bald), glass the windows. Choose all of
  them for the world; the fallbacks are gray placeholders.
- shade: 'toon', 'smooth' or 'flat'; outline true adds a dark edge. Toon and
  smooth need a HemisphereLight and a DirectionalLight. Keep one style across
  a world.
- extras: cape, hat, ears, floppy, horns, tail, wings, mane, spots, antennae.
  An extra appears only where its plan can use it.

Customize the body. r.parts[name] lists that part's meshes: torso, head, hair,
neck, snout, nose, beak, mane, upperArm, forearm, hand, thigh, calf, shin,
foot, wing, tail, fin, mouth, cheek, skirt, spot, antenna, wheel, hub, cabin,
roof, light, boiler, chimney, propeller, rotor, deck, window, flame, stripe,
basket, axle. Hide one with visible false, stretch it with r.scale(mesh, x, y,
z), which keeps its outline thin, or give it a new material. Never scale
r.eyes: blink owns their scale; set the size with eyes.

Add your own parts with r.add({ on, kind, size, color, at, scale, turn, name,
spin }). on is a joint name (default chest) or a pivot such as r.tailTip.
kind is ball, cap, box, cone or cyl. size is [radius], [radius, length] or
[width, height, depth]. at is [x, y, z] in the joint's frame, +z forward.
turn is [x, y, z] radians. name is its r.parts name (default extra). spin is
[axis, rate]: the part turns about its own x, y or z like a propeller, slowly
at rest and faster on the move. Joints: body, chest, head, armL, armR, handL,
handR, legL, legR, wingL, wingR, tail, cape. Check r.joints for this plan:
only biped has hand joints. Use r.legs[i].sole as a foot pivot on legged rigs.
r.tailTip is the end of the tail and
r.headR the head radius, for sizing what you add.

Two ways to make it yours:
- A robot: kit.rig({ plan: 'biped', build: 0.7, colors: { main: '#6b7280',
  second: '#374151', skin: '#d1d5db', hair: null }, shapes: { head: 'box',
  torso: 'box', hand: 'ball' }, shade: 'flat', outline: true }), then add an
  antenna and a lamp on r.joints.head and a panel on r.joints.chest.
- An animal keeps the skeleton and changes what shows: a horse is a
  quadruped with height 2, leg 0.38, head 0.15, eyes 0.2, snout 1.3, hoof
  true and extras ['ears', 'tail', 'mane']. For a bird, start from flyer and
  recolor it. For a made-up creature, pick the plan that moves right, then
  use extras and r.add for the ears, horns, wings or tail that identify it.

Points on the body: r.pose sets angles, not world matrices. After it, call
r.root.updateMatrixWorld(), then read the point each frame, never cached:
r.joints.handR.localToWorld(v.set(0, 0, 0.1)) is a point in front of the
palm. Start shots, sparks and held things there so they leave the hand as it
moves.

Every frame: set r.root.position (the feet) and r.root.rotation.y (the yaw;
never lookAt), then r.pose(dt). pose reads how the root moved, so a remote
figure eased toward its rows walks, runs, jumps and lands without extra
input. It is grounded when the root is at y 0; pass { floor } for another
ground or { grounded } when you know. Pass { aim: { yaw, pitch } } for the
head, relative to the body. r.remove() takes the whole figure out of its
parent.

Moves: r.act(joint, seconds, fn) plays a punch, a wave or a nod. fn(k) gets 0
to 1 and returns [x, y, z] radians added to the joint. Game actions belong to
the page; the rig only shows them. Blink, breath, glance and tail sway are
built in.

Variety: kit.look(seed, { palette, skins, hairs, extras }) gives each visitor
or entity its own colors and extras from your lists; the same seed gives the
same look on every screen, so pass the world's palette and detail lists
rather than leaning on the kit's fallbacks.

Materials are shared by every rig with the same color and shade. Do not
mutate a shared material to flash or recolor one character: clone the
material for that mesh, or show and hide a child mesh.

2D or a drawn style: skip rig and draw the characters yourself. Import the
same module and make a kit without three.js:

<script type="module">
  import { characterKit } from 'beaverdream/characters'

  const kit = characterKit()
  const m = kit.motion({ legs: [{ L: 16, phase: 0 }, { L: 16, phase: 0.5 }],
    arms: 2, H: 48 })
  // Each frame:
  // m.update(dt, { speed: vx * facing, vy: -vy, grounded })
  // Hip at x, (m.hip + m.bodyY) above the ground. Per leg rotate -leg.thigh,
  // draw the thigh down L/2, rotate leg.knee, draw the shin. Arms hang from
  // shoulders you place: rotate -arm.swing, draw the upper arm, rotate
  // -arm.elbow, draw the forearm. Squash with m.squash, tilt with m.lean,
  // blink with m.blink.
</script>

The helpers cannot fix these for you: a rig posed before its root moved lags
a frame, eye scale belongs to blink, shared materials affect every rig of
that color, and a height too small for the extras you add can put parts
through the floor. A crowd of 40 or more rigs costs about 30 meshes each; use
simple shapes far away.
`

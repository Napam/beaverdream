package skills

// threeReference is the three skill: the served three.js build, its addon
// list and 3D setup rules. The page imports the served 'three' and
// 'three/addons' specifiers; there is no beaverdream module to import here.
const threeReference = `THREE.JS REFERENCE:
The page serves three.js 0.187. Import it in a module script:

  import * as THREE from 'three'

Never load three.js or another 3D library from a CDN. Keep setup and the
frame loop together in that module script; its names are private, so wire
buttons with addEventListener instead of inline onclick.

ADDONS
These extras come from 'three/addons' and nothing else does. Import them by
name, as in import { UnrealBloomPass } from 'three/addons':
- Post-processing glow: EffectComposer, RenderPass, ShaderPass,
  UnrealBloomPass, OutputPass.
- Merging meshes: mergeGeometries, mergeVertices, BufferGeometryUtils.
- Terrain noise: ImprovedNoise, SimplexNoise.
- Sky: Sky.
- Shapes: RoundedBoxGeometry, ConvexGeometry.
- Thick lines: Line2, LineGeometry, LineMaterial.
- Labels over things: CSS2DRenderer, CSS2DObject.
- Controls: PointerLockControls, OrbitControls.

SETUP
- One renderer and one requestAnimationFrame loop per page. Size the canvas
  from its container and handle resize instead of assuming a fixed viewport.
- Toon and smooth materials need a HemisphereLight and a DirectionalLight.
  Keep one style across a world; materials are shared by color and shade, so
  clone before changing one mesh.
- Put movement and camera controls in the controls skill; figures, creatures
  and vehicles in characters; hits, shake, particles and sound effects in
  feel; walls and destructible grids in space; music in audio.
`

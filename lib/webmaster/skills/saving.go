package skills

// savingReference is the saving skill: what bd.save keeps in this browser and
// how a page restores it across reloads and rewrites. save_runtime_test.go
// runs the runtime, so keep this in step with it.
const savingReference = `SAVING REFERENCE:
Keep this browser's own state across a markup reload, rewrite or later visit.
bd.save(name, value) stores a JSON value in this browser; bd.load(name,
fallback) returns it, or fallback when there is none. Saves belong to the
world: the runtime keeps a separate store for each world, so the same name
elsewhere is a different value. They never throw and are cheap enough to call
every frame. bd.save(name, null) forgets the value.

WHAT TO SAVE
- After a markup reload, whatever lived only in a variable is lost: where the
  visitor stood, the camera, the open tab or panel, the tool or hero they
  picked, a half-built thing, a level reached, settings like mute. Save it as
  it changes and restore it when the script starts, even when the post did not
  ask for it.
- A save name belongs to the shape of the value, not the page version. Keep
  the name when you rewrite the page so the new page picks the value up. When
  the meaning or shape changes, use a new name (spot2), and the old value is
  ignored.
- Write the names you save in your notes, so the next turn keeps them.

RESTORE SAFELY
- A saved value may come from an older page. Check its type and range before
  you use it, as you would a journal payload. Fill a default object, then
  validate each field before drawing with it.
- A save is this browser's own copy. Other visitors never see it, and another
  browser starts fresh. Shared things go in state or the journal, and counts
  that matter (coins, items) in visitor state. Things players make for others
  to find (drawings, buildings, levels) go in an items: true journal key, one
  item per piece, appending only pieces that changed; a new format must still
  read old work. Load the journal skill.

    var view = bd.load('view', { tab: 'map', zoom: 1 })
    if (typeof view.zoom !== 'number' || view.zoom < 0.5 || view.zoom > 4) view.zoom = 1
    function setZoom(z) { view.zoom = z; bd.save('view', view); draw() }
`

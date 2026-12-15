package skills

// uiReference is the ui skill: Datastar attributes, @post rules, reserved ids
// and the live-stream events the page runtime dispatches. Server-rendered
// code-owned pages follow the Tao of Datastar; this skill is for the model's
// page.
const uiReference = `UI REFERENCE:
Datastar v1 is loaded on every page, so data-* attributes in your markup are
live. Reach for them before writing a script for anything interactive:
  data-signals="{open: false}"           declare signals
  data-on:click="$open = !$open"         run an expression on an event
  data-show="$open"                      show or hide
  data-text="$count + ' taps'"           set the text
  data-class:lit="$open"                 toggle a class
  data-attr:disabled="!$draft"           set an attribute
  data-bind:draft                        two-way bind an input to $draft
  data-computed:total="$a + $b"          a derived signal
  data-on-interval__duration.1s="$t++"   a timer
  data-init="..."                        run once when the element appears
Expressions are JavaScript: $name reads or writes a signal, el is the element,
evt the event. Signals live in one tab and reset on reload; shared values go
through state or the journal, and the visitor's own things through bd.save.
These attribute names belong to Datastar, so do not use a Datastar name for
your own data; data-cell and data-label are safe.

Use @post only for posts and state/KEY. They answer with nothing; the new data
comes back over the stream to every page at once. Never @get or @post the page
itself or an absolute path: the reply would be patched into the document.

These ids belong to the page and the live stream. Do not reuse them: bd-live,
bd-posts, bd-css, bd-busy, bd-busy-ring, bd-progress-box, bd-progress-btn,
bd-progress, bd-state, bd-journal. Do not name your own signals shared, mine
or tops, or anything that starts with _bd.

Page scripts can listen on document for beaverdream:post (new posts just
landed), beaverdream:state (shared values changed) and beaverdream:update
(the stylesheet changed in place). beaverdream:post carries detail.mode and
detail.ids. With mode "prepend", ids are the new posts on top of the list.
With mode "replace", the whole list was swapped and ids are every post in it,
so place or decorate them all again. No event fires on the first load, so a
script that places posts runs once on load and again on each beaverdream:post.
CSS reaches new posts by itself, so prefer it for anything about how posts
look.
`

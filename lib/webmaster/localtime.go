package webmaster

// localTimeScript rewrites the timestamps the server renders in UTC into the
// viewer's own timezone and locale. The server writes readable UTC text as a
// fallback, so a page without JavaScript still reads. A MutationObserver picks
// up the times Datastar patches and the live stream prepends.
const localTimeScript = `<script>
(function () {
  var options = {
    datetime: { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit', timeZoneName: 'short' },
    date: { year: 'numeric', month: 'short', day: 'numeric' },
    time: { hour: '2-digit', minute: '2-digit', second: '2-digit', timeZoneName: 'short' },
    short: { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }
  }
  var formatters = {}
  function formatter(kind) {
    if (!formatters[kind]) {
      formatters[kind] = new Intl.DateTimeFormat(undefined, options[kind] || options.datetime)
    }
    return formatters[kind]
  }
  function localize(el) {
    var iso = el.getAttribute('datetime')
    if (!iso) return
    var when = new Date(iso)
    if (isNaN(when.getTime())) return
    try {
      var next = formatter(el.getAttribute('data-bd-time') || 'datetime').format(when)
      // A morph can put the server's UTC text back. Only writing when the
      // text differs also keeps this script from retriggering itself.
      if (el.textContent !== next) el.textContent = next
    } catch (e) {}
  }
  function scan(root) {
    if (!root) return
    if (root.nodeType === 3) {
      var parent = root.parentElement
      if (parent && parent.hasAttribute('data-bd-time')) localize(parent)
      return
    }
    if (root.nodeType !== 1) return
    if (root.hasAttribute('data-bd-time') && root.hasAttribute('datetime')) localize(root)
    var found = root.querySelectorAll('[data-bd-time][datetime]')
    for (var i = 0; i < found.length; i++) localize(found[i])
  }
  function ready() {
    scan(document.documentElement)
    if (!window.MutationObserver) return
    new MutationObserver(function (records) {
      for (var i = 0; i < records.length; i++) {
        var record = records[i]
        if (record.type === 'characterData') {
          scan(record.target)
          continue
        }
        var added = record.addedNodes
        for (var j = 0; j < added.length; j++) scan(added[j])
      }
    }).observe(document.documentElement, { childList: true, characterData: true, subtree: true })
  }
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', ready)
  } else {
    ready()
  }
})()
</script>`

// LocalTimeScript is the page script that rewrites data-bd-time elements into
// the viewer's timezone.
func LocalTimeScript() string { return localTimeScript }

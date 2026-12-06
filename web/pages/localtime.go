package pages

import (
	"html"
	"time"

	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/a-h/templ"
)

// localTimeScript rewrites the UTC timestamps the server renders into the
// viewer's own timezone. Every shell includes it once.
func localTimeScript() templ.Component {
	return templ.Raw(webmaster.LocalTimeScript())
}

// localTime marks a timestamp for that script to rewrite. The fallback is the
// UTC text the server already renders, so the page reads without JavaScript.
func localTime(at time.Time, kind, fallback string) templ.Component {
	return localStamp(at.UTC().Format("2006-01-02T15:04:05.000Z"), kind, fallback)
}

// localStamp is localTime for a timestamp already stored as RFC3339 text.
func localStamp(stamp, kind, fallback string) templ.Component {
	return templ.Raw(
		`<time data-bd-time="` + html.EscapeString(kind) + `" datetime="` +
			html.EscapeString(stamp) + `">` + html.EscapeString(fallback) + `</time>`,
	)
}

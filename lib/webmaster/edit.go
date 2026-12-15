package webmaster

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// edit changes part of one field of the shared page. The result goes through
// the same cleaning as a whole-field write, so an edit cannot produce a page
// that set_site would refuse. A rejected edit leaves the field as it was.
func (e *editor) edit(target, old, replacement string) string {
	var field *string
	var section string
	switch target {
	case targetCSS:
		field, section = &e.site.CSS, "CURRENT STYLESHEET"
	case targetHTML:
		field, section = &e.site.HTML, "CURRENT HTML"
	default:
		return fmt.Sprintf("rejected: unknown target %q, use css or html", target)
	}

	before := len(*field)
	next, spans := applyEditSpans(*field, old, replacement)
	switch {
	case len(spans) == 0:
		return fmt.Sprintf(
			"rejected: old text not found in %s. Copy it exactly from %s, "+
				`use a shorter piece, or use old="" to append.`,
			target, section,
		) + editMissHint(*field, old, target)
	case len(spans) > 1:
		return fmt.Sprintf(
			"rejected: old text matches %d places in %s. "+
				"Include more surrounding text so it matches once.",
			len(spans), target,
		) + editMatchHint(*field, spans)
	}

	var err error
	if target == targetCSS {
		next, err = cleanCSS(next)
	} else {
		next, err = CleanHTML(next)
	}
	if err != nil {
		return "rejected: " + err.Error() + "; the edit was not applied"
	}
	// An edit that brings an over-cap page back toward the cap is progress:
	// refusing it would leave the page stuck over the cap. Only an edit that
	// grows or holds the size is rejected.
	sizeErr := e.checkPageSizeFor(target, next)
	shrink := 0
	if sizeErr != nil {
		if len(next) >= before {
			return "rejected: " + sizeErr.Error() + "; the edit was not applied"
		}
		shrink = before - len(next)
	}
	if next == *field {
		return "ok (no change)"
	}
	*field = next
	e.dirty = true
	if sizeErr != nil {
		return fmt.Sprintf(
			"ok (shrunk %d bytes; still %d over the cap)",
			shrink, len(e.site.CSS)+len(e.site.HTML)-e.limits.PageBytes,
		)
	}
	return "ok"
}

// checkPageSizeFor measures the page with one field replaced by next, so an
// edit can tell whether it grew or shrank the page.
func (e *editor) checkPageSizeFor(target, next string) error {
	if target == targetCSS {
		return CheckPageSize(next, e.site.HTML, e.limits.PageBytes)
	}
	return CheckPageSize(e.site.CSS, next, e.limits.PageBytes)
}

// editMissHint describes what the field holds near where old should have
// been. A model that copied a section from memory is usually a few characters
// off, so showing the current lines around the longest line of old is more
// useful than repeating the section label.
func editMissHint(field, old, target string) string {
	lines := strings.Split(field, "\n")
	anchor := longestLine(old)
	var anchors []string
	if head := truncateRunes(strings.TrimSpace(anchor), 24); head != "" {
		anchors = append(anchors, head)
		words := strings.Fields(anchor)
		if len(words) > 6 {
			words = words[:6]
		}
		if joined := strings.Join(words, " "); joined != "" && joined != head {
			anchors = append(anchors, joined)
		}
	}
	for _, anchor := range anchors {
		if len([]rune(anchor)) < 4 {
			continue
		}
		at := strings.Index(field, anchor)
		if at < 0 {
			continue
		}
		line := 1 + strings.Count(field[:at], "\n")
		first, last := max(1, line-2), min(len(lines), line+2)
		var b strings.Builder
		for n := first; n <= last; n++ {
			fmt.Fprintf(&b, "\n%d: %s", n, clip(strings.TrimSpace(lines[n-1]), 120))
		}
		return fmt.Sprintf("\nThe %s now reads:%s", target, clip(b.String(), 600))
	}
	return fmt.Sprintf(
		"\nThe %s has %d lines; copy a shorter piece that appears once, "+
			`or use old="" to append.`,
		target, len(lines),
	)
}

// editMatchHint lists where an ambiguous old matched, so the model can add
// the text that tells the places apart.
func editMatchHint(field string, spans []editSpan) string {
	lines := strings.Split(field, "\n")
	var b strings.Builder
	const shown = 5
	for i, span := range spans {
		if i == shown {
			fmt.Fprintf(&b, "\n... and %d more", len(spans)-shown)
			break
		}
		line := 1 + strings.Count(field[:span.start], "\n")
		fmt.Fprintf(&b, "\nline %d: %s", line, clip(strings.TrimSpace(lines[line-1]), 120))
	}
	return b.String()
}

// longestLine is the line of old with the most runes, which is the most
// likely piece to still appear in the field.
func longestLine(text string) string {
	longest := ""
	for _, line := range strings.Split(text, "\n") {
		if len([]rune(line)) > len([]rune(longest)) {
			longest = line
		}
	}
	return longest
}

// editSpan is one place old matched field, as a byte range. The replacement
// goes where the span is, so a hint can name the line without re-searching.
type editSpan struct{ start, end int }

// applyEdit replaces the one place old appears in field and reports how many
// places matched; the returned text is only meaningful when that is 1. An
// empty old appends replacement on a new line.
func applyEdit(field, old, replacement string) (string, int) {
	next, spans := applyEditSpans(field, old, replacement)
	return next, len(spans)
}

// applyEditSpans is applyEdit, with every match's range so the caller can
// show an ambiguous or missing anchor's surroundings.
//
// Models often copy a section with different indentation, line breaks or
// spacing, so matching tries three steps and stops at the first that finds
// anything: the exact text, then any whitespace between words, then optional
// whitespace around { } : ; , and >. Each step matches a superset of the one
// before, so stopping early never turns an ambiguous match into a unique one.
func applyEditSpans(field, old, replacement string) (string, []editSpan) {
	if strings.TrimSpace(old) == "" {
		if strings.TrimSpace(field) == "" {
			return replacement, []editSpan{{0, 0}}
		}
		return field + "\n" + replacement, []editSpan{{len(field), len(field)}}
	}

	var spans []editSpan
	for rest := 0; rest <= len(field); {
		at := strings.Index(field[rest:], old)
		if at < 0 {
			break
		}
		start := rest + at
		spans = append(spans, editSpan{start, start + len(old)})
		rest = start + len(old)
	}
	switch len(spans) {
	case 1:
		span := spans[0]
		return field[:span.start] + replacement + field[span.end:], spans
	case 0:
	default:
		return field, spans
	}

	for _, pattern := range []string{wordPattern(old), punctuationPattern(old)} {
		found := regexp.MustCompile(pattern).FindAllStringIndex(field, -1)
		switch len(found) {
		case 0:
			continue
		case 1:
			span := found[0]
			return field[:span[0]] + replacement + field[span[1]:], []editSpan{{span[0], span[1]}}
		default:
			spans := make([]editSpan, len(found))
			for i, match := range found {
				spans[i] = editSpan{match[0], match[1]}
			}
			return field, spans
		}
	}
	return field, nil
}

// wordPattern matches old with any run of whitespace between its words.
func wordPattern(old string) string {
	words := strings.Fields(old)
	for i, word := range words {
		words[i] = regexp.QuoteMeta(word)
	}
	return strings.Join(words, `\s+`)
}

// editPunctuation is where CSS and markup spacing is a matter of taste.
const editPunctuation = "{}:;,>"

// punctuationPattern is wordPattern that also lets whitespace appear or vanish
// around editPunctuation, so `a { color: red }` matches `a{color:red}`.
func punctuationPattern(old string) string {
	var b strings.Builder
	space := false
	afterPunct := true
	for _, r := range strings.TrimSpace(old) {
		switch {
		case unicode.IsSpace(r):
			space = true
		case strings.ContainsRune(editPunctuation, r):
			b.WriteString(`\s*`)
			b.WriteString(regexp.QuoteMeta(string(r)))
			b.WriteString(`\s*`)
			space, afterPunct = false, true
		default:
			if space && !afterPunct {
				b.WriteString(`\s+`)
			}
			b.WriteString(regexp.QuoteMeta(string(r)))
			space, afterPunct = false, false
		}
	}
	// Whitespace at the ends belongs to the neighbors, not to the match, or a
	// replaced rule would swallow the line break after it.
	pattern := strings.TrimPrefix(b.String(), `\s*`)
	return strings.TrimSuffix(pattern, `\s*`)
}

// CleanHTML checks the page body. The posts placeholder is the one structural
// rule: everything around it is the model's. It must appear exactly once: a
// second copy would make a second post list with the same ids, and the live
// stream only patches the first.
func CleanHTML(html string) (string, error) {
	html = strings.TrimSpace(html)
	switch strings.Count(html, PostsPlaceholder) {
	case 0:
		return "", fmt.Errorf("html must contain %s, where the posts go", PostsPlaceholder)
	case 1:
	default:
		return "", fmt.Errorf(
			"html must contain %s exactly once, not in a comment or a script string too",
			PostsPlaceholder,
		)
	}
	return html, nil
}

func cleanCSS(css string) (string, error) {
	return strings.TrimSpace(css), nil
}

// CheckPageSize enforces the one cap that covers both fields. The error names
// the overage so the model knows how much to remove instead of guessing.
func CheckPageSize(css, html string, limit int) error {
	total := len(css) + len(html)
	if total <= limit {
		return nil
	}
	return fmt.Errorf(
		"page is %d bytes, over the %d cap; remove at least %d bytes",
		total, limit, total-limit,
	)
}

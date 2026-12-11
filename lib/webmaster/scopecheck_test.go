package webmaster

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func checkScopeForTest(t *testing.T, page, schema string) []ScopeFinding {
	t.Helper()
	return CheckScope(context.Background(), page, schema)
}

func hasScopeFinding(findings []ScopeFinding, rule, name string) bool {
	for _, finding := range findings {
		if finding.Rule == rule && finding.Name == name {
			return true
		}
	}
	return false
}

func wantScopeFinding(t *testing.T, findings []ScopeFinding, rule, name string) {
	t.Helper()
	if !hasScopeFinding(findings, rule, name) {
		t.Fatalf("findings %+v have no %s %s", findings, rule, name)
	}
}

func TestCheckScopeFindsStartupTDZThroughAHoistedCall(t *testing.T) {
	page := `<script type="module">
function fenceLine() { return fencePosts.length; }
console.log(fenceLine());
const fencePosts = [];
</script>`
	findings := checkScopeForTest(t, page, "")
	wantScopeFinding(t, findings, scopeStartupTDZ, "fencePosts")
	for _, finding := range findings {
		if finding.Rule == scopeStartupTDZ && finding.Name == "fencePosts" && finding.Line != 3 {
			t.Fatalf("line = %d, want the call at 3", finding.Line)
		}
	}
}

// A local with the same name is a different binding, so the outer lexical is
// not read early.
func TestCheckScopeIgnoresAShadowedLocal(t *testing.T) {
	page := `<script>
function bankAt() { const keys = ["a"]; return keys.length; }
bankAt();
const keys = 1;
</script>`
	if findings := checkScopeForTest(t, page, ""); len(findings) != 0 {
		t.Fatalf("findings = %+v, want none", findings)
	}
}

// typeof on a missing name never throws.
func TestCheckScopeIgnoresTypeof(t *testing.T) {
	page := `<script>
console.log(typeof neverDeclared);
</script>`
	if findings := checkScopeForTest(t, page, ""); len(findings) != 0 {
		t.Fatalf("findings = %+v, want none", findings)
	}
}

func TestCheckScopeFindsAnUndeclaredRead(t *testing.T) {
	page := `<script>
console.log(neverDeclared);
</script>`
	findings := checkScopeForTest(t, page, "")
	wantScopeFinding(t, findings, scopeNoUndef, "neverDeclared")
}

// A function declaration is hoisted, so calling it before its statement is
// valid.
func TestCheckScopeAcceptsAHoistedFunction(t *testing.T) {
	page := `<script>
later();
function later() { return 1; }
</script>`
	if findings := checkScopeForTest(t, page, ""); len(findings) != 0 {
		t.Fatalf("findings = %+v, want none", findings)
	}
}

func TestCheckScopeAcceptsCleanModernSyntax(t *testing.T) {
	page := `<script type="importmap">{"imports":{"three":"/static/three.js"}}</script>
<script type="module">
import * as THREE from "three";
class Scene {
  #count = 0;
  static #tag = "x";
  static { Scene.#tag = "y"; }
  bump() { this.#count++; return this.#count; }
}
const scene = new Scene();
const value = scene?.bump?.() ?? 0;
async function load() { return await fetch("/x"); }
load();
console.log(THREE, value);
</script>`
	if findings := checkScopeForTest(t, page, ""); len(findings) != 0 {
		t.Fatalf("findings = %+v, want none", findings)
	}
}

// A classic script's top-level names are globals, so a module may read them.
func TestCheckScopeAcceptsAClassicGlobalInAModule(t *testing.T) {
	page := `<script>const characterKit = 1;</script>
<script type="module">console.log(characterKit);</script>`
	if findings := checkScopeForTest(t, page, ""); len(findings) != 0 {
		t.Fatalf("findings = %+v, want none", findings)
	}
}

func TestCheckScopeAcceptsWindowAssignmentsElementIDsAndImplicitGlobals(t *testing.T) {
	page := `<div id="stage"></div>
<script>
window.sharedThing = 1;
implicitThing = 2;
stage.getContext("2d");
console.log(sharedThing, implicitThing);
</script>`
	if findings := checkScopeForTest(t, page, ""); len(findings) != 0 {
		t.Fatalf("findings = %+v, want none", findings)
	}
}

// An external script can declare anything, so the page's own reads cannot be
// called undefined. A startup TDZ still depends only on the page.
func TestCheckScopeSkipsNoUndefForAnExternalScript(t *testing.T) {
	page := `<script src="/app.js"></script>
<script>
console.log(missing);
early();
function early() { return lateConst; }
const lateConst = 1;
</script>`
	findings := checkScopeForTest(t, page, "")
	if hasScopeFinding(findings, scopeNoUndef, "missing") {
		t.Fatalf("findings = %+v, want no no-undef", findings)
	}
	wantScopeFinding(t, findings, scopeStartupTDZ, "lateConst")
}

func TestCheckScopeSkipsNoUndefForWithAndEval(t *testing.T) {
	for _, page := range []string{
		`<script>with (obj) { missing; }</script>`,
		`<script>eval("missing");</script>`,
	} {
		if findings := checkScopeForTest(t, page, ""); len(findings) != 0 {
			t.Fatalf("%q: findings = %+v, want none", page, findings)
		}
	}
}

func TestCheckScopeSkipsSyntaxTheParserDoesNotKnow(t *testing.T) {
	pages := []string{
		`<script>
@sealed
class A {}
console.log(neverDeclared);
</script>`,
		`<script>
class A { accessor x = 1 }
console.log(neverDeclared);
</script>`,
	}
	for _, page := range pages {
		if findings := checkScopeForTest(t, page, ""); len(findings) != 0 {
			t.Fatalf("%q: findings = %+v, want none", page, findings)
		}
	}
}

func TestCheckScopeFindsAnUndeclaredJournalKey(t *testing.T) {
	schema := `{"chat":{"max":10}}`
	page := `<script>
bd.journal("chat");
bd.journal("nope");
</script>`
	findings := checkScopeForTest(t, page, schema)
	wantScopeFinding(t, findings, scopeJournalKey, "nope")
	if hasScopeFinding(findings, scopeJournalKey, "chat") {
		t.Fatalf("findings = %+v, want chat accepted", findings)
	}
}

func TestCheckScopeStopsAfterThreeCallEdges(t *testing.T) {
	page := `<script>
f1();
function f1() { f2(); }
function f2() { f3(); }
function f3() { f4(); }
function f4() { return late; }
const late = 1;
</script>`
	findings := checkScopeForTest(t, page, "")
	if hasScopeFinding(findings, scopeStartupTDZ, "late") {
		t.Fatalf("findings = %+v, want the fourth edge ignored", findings)
	}
}

func TestCheckScopeReportsOneFindingPerName(t *testing.T) {
	page := `<script>
f();
f();
function f() { return late; }
const late = 1;
</script>`
	findings := checkScopeForTest(t, page, "")
	count := 0
	for _, finding := range findings {
		if finding.Rule == scopeStartupTDZ && finding.Name == "late" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("findings = %+v, want one late", findings)
	}
}

func TestNewScopeFindingsReturnsOnlyWhatTheTurnAdded(t *testing.T) {
	current := Site{HTML: "<script>a();</script>"}
	next := Site{HTML: "<script>a(); b();</script>"}
	findings := NewScopeFindings(context.Background(), current, next)
	if len(findings) != 1 || findings[0].Rule != scopeNoUndef || findings[0].Name != "b" {
		t.Fatalf("findings = %+v, want only b", findings)
	}
}

// A page the rules cannot read has no baseline. An old read is not something
// the turn introduced just because the text that skipped the page is gone.
func TestNewScopeFindingsIgnoresASkippedBaseline(t *testing.T) {
	current := Site{HTML: "<script>\n// accessor\nneverDeclared;\n</script>"}
	next := Site{HTML: "<script>\nneverDeclared;\n</script>"}
	if findings := NewScopeFindings(context.Background(), current, next); len(findings) != 0 {
		t.Fatalf("findings = %+v, want none from a skipped baseline", findings)
	}
}

// A page whose no-undef rule did not run has no no-undef baseline: a read the
// old page already had is not new just because the skip condition is gone.
func TestNewScopeFindingsComparesPerRule(t *testing.T) {
	current := Site{HTML: `<script src="/app.js"></script>` +
		`<script>console.log(alreadyRead);</script>`}
	next := Site{HTML: `<script>console.log(alreadyRead);</script>`}
	if findings := NewScopeFindings(context.Background(), current, next); len(findings) != 0 {
		t.Fatalf("findings = %+v, want none from a baseline that skipped no-undef", findings)
	}
}

// A rule the baseline did run still compares, even when another rule was
// skipped: the external script hides no-undef only.
func TestNewScopeFindingsStillComparesTheRulesTheBaselineRan(t *testing.T) {
	current := Site{HTML: `<script src="/app.js"></script><script>
call();
function call() { return late; }
</script>`}
	next := Site{HTML: `<script src="/app.js"></script><script>
call();
function call() { return late; }
const late = 1;
</script>`}
	findings := NewScopeFindings(context.Background(), current, next)
	if len(findings) != 1 || findings[0].Rule != scopeStartupTDZ ||
		findings[0].Name != "late" {
		t.Fatalf("findings = %+v, want only the startup TDZ", findings)
	}
}

// A script holds far more distinct reads than the page is bytes, on many lines
// or on one. Placing every finding must not rescan the text for every name,
// and a run the deadline cut short reports nothing.
func TestCheckScopeBoundsTheLinePass(t *testing.T) {
	const reads = 120_000
	script := func(separator string) string {
		var page strings.Builder
		page.WriteString("<script>")
		for i := 0; i < reads; i++ {
			fmt.Fprintf(&page, "v%d;%s", i, separator)
		}
		page.WriteString("</script>")
		return page.String()
	}
	pages := []struct {
		name string
		page string
	}{
		{"many lines", script("\n")},
		{"one line", script("")},
	}
	for _, c := range pages {
		t.Run(c.name, func(t *testing.T) {
			done := make(chan []ScopeFinding, 1)
			go func() {
				done <- CheckScope(context.Background(), c.page, "")
			}()
			select {
			case findings := <-done:
				if len(findings) > 0 && len(findings) != reads {
					t.Fatalf("partial run reported %d of %d findings", len(findings), reads)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the line pass did not finish")
			}
		})
	}

	// A run that is already past its deadline reports nothing and caches
	// nothing, so the next check still reads the page.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	expired := "<script>expiredRunRead;</script>"
	if findings := CheckScope(ctx, expired, ""); len(findings) != 0 {
		t.Errorf("expired run reported %+v", findings)
	}
	if findings := CheckScope(context.Background(), expired, ""); len(findings) != 1 {
		t.Errorf("findings after an expired run = %+v, want the read", findings)
	}
}

// Every read on one long line gets its finding: the pass is linear enough to
// finish inside the deadline instead of losing the whole run to it.
func TestCheckScopePlacesEveryReadOnOneLongLine(t *testing.T) {
	const reads = 40_000
	var page strings.Builder
	page.WriteString("<script>")
	for i := 0; i < reads; i++ {
		fmt.Fprintf(&page, "v%d;", i)
	}
	page.WriteString("</script>")

	done := make(chan []ScopeFinding, 1)
	go func() {
		done <- CheckScope(context.Background(), page.String(), "")
	}()
	select {
	case findings := <-done:
		if len(findings) != reads {
			t.Fatalf("findings = %d, want %d", len(findings), reads)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the line pass did not finish on one line with 40000 reads")
	}
}

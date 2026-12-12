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

func TestCheckScopeSkipsConditionalStartupOperands(t *testing.T) {
	page := `<script type="module">
function slab(mat) { return mat || roofMat; }
function trim(mat) { return mat ?? trimMat; }
slab({});
trim({});
false && panelMat;
true ? null : wallMat;
false ? floorMat : null;
earlyMat || null;
const roofMat = {}, trimMat = {}, panelMat = {}, wallMat = {}, floorMat = {}, earlyMat = {};
</script>`
	findings := checkScopeForTest(t, page, "")
	wantScopeFinding(t, findings, scopeStartupTDZ, "earlyMat")
	for _, name := range []string{"roofMat", "trimMat", "panelMat", "wallMat", "floorMat"} {
		if hasScopeFinding(findings, scopeStartupTDZ, name) {
			t.Errorf("unexpected startup TDZ for %s: %+v", name, findings)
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

// An imported name is a binding of its own module, so a page can call a
// built-in export without a no-undef finding.
func TestCheckScopeAcceptsABuiltinModuleImport(t *testing.T) {
	page := `<script type="module">
import { createNet } from "beaverdream/net";
const net = createNet(
  { moves: bd.journal("moves") },
  { me: { x: 50, y: 50, look: "scout" } }
);
net.frame(0.016);
</script>`
	if findings := checkScopeForTest(t, page, `{"moves":{"rules":1}}`); len(findings) != 0 {
		t.Fatalf("findings = %+v, want none", findings)
	}
}

// An alias binds only the local name it names. The original export stays out
// of this module, and a read of it is an unknown global.
func TestCheckScopeAcceptsAnImportAlias(t *testing.T) {
	page := `<script type="module">
import { createNet as net } from "beaverdream/net";
const game = net({ moves: bd.journal("moves") });
game.frame(0.016);
</script>`
	if findings := checkScopeForTest(t, page, `{"moves":{"rules":1}}`); len(findings) != 0 {
		t.Fatalf("findings = %+v, want none", findings)
	}

	original := `<script type="module">
import { createNet as net } from "beaverdream/net";
const game = net({});
console.log(createNet);
</script>`
	wantScopeFinding(t, checkScopeForTest(t, original, ""), scopeNoUndef, "createNet")
}

// Importing a library does not declare its exports as globals. Only the
// importing module sees the name.
func TestCheckScopeReadsAModuleBindingOnlyInItsModule(t *testing.T) {
	page := `<script type="module">
import { createNet } from "beaverdream/net";
const net = createNet({});
</script>
<script>
console.log(createNet, net);
</script>`
	findings := checkScopeForTest(t, page, "")
	wantScopeFinding(t, findings, scopeNoUndef, "createNet")
	wantScopeFinding(t, findings, scopeNoUndef, "net")
}

// A namespace import binds its local name the same way a named import does.
func TestCheckScopeAcceptsANamespaceImport(t *testing.T) {
	page := `<script type="module">
import * as paths from "beaverdream/paths";
function open(x, y) { return true; }
const route = paths.map(8, 8, 16, open);
console.log(paths.follow(route, 0, 0, 1));
</script>`
	if findings := checkScopeForTest(t, page, ""); len(findings) != 0 {
		t.Fatalf("findings = %+v, want none", findings)
	}
}

// Calling a library without importing it is the copy the module replaced, and
// it fails at the first line that runs.
func TestCheckScopeFindsAnUnimportedBuiltinName(t *testing.T) {
	page := `<script type="module">
const net = createNet({});
net.frame(0.016);
</script>`
	wantScopeFinding(t, checkScopeForTest(t, page, ""), scopeNoUndef, "createNet")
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

// Counting a time string, subtracting it or comparing it to a number treats a
// journal row's ISO text as a timestamp. Any .at member counts; the check is
// syntactic and does not know the object's type.
func TestCheckScopeFindsTimeTextArithmetic(t *testing.T) {
	pages := map[string]string{
		"Number":      `console.log(Number(r.at));`,
		"parseInt":    `console.log(parseInt(r.at));`,
		"parseFloat":  `console.log(parseFloat(r.at));`,
		"unary plus":  `console.log(+r.at);`,
		"anchored":    `console.log(r.at - 1);`,
		"reverse":     `console.log(1 - r.at);`,
		"less":        `console.log(r.at < 5);`,
		"greater":     `console.log(r.at > 5);`,
		"less equal":  `console.log(r.at <= 5);`,
		"greater eq":  `console.log(r.at >= 5);`,
		"typeof":      `console.log(typeof r.at === "number");`,
		"typeof not":  `console.log(typeof r.at !== "number");`,
		"nested":      `const last = feed.rows; console.log(last.at - 1);`,
		"local value": `const box = { at: 3 }; console.log(box.at - 1);`,
	}
	for name, body := range pages {
		t.Run(name, func(t *testing.T) {
			page := "<script>\nconst r = {}; const feed = { rows: {} };\n" +
				body + "\n</script>"
			findings := checkScopeForTest(t, page, "")
			wantScopeFinding(t, findings, scopeTimeText, "at")
		})
	}
}

// performance.now() is a page-relative number; Date.now(), bd.now() and row.ms
// are wall-clock numbers. One operation that mixes them is the live bug.
func TestCheckScopeFindsMixedClocks(t *testing.T) {
	for name, body := range map[string]string{
		"date":        `console.log(performance.now() - Date.now());`,
		"bd":          `console.log(bd.now() - performance.now());`,
		"row ms":      `console.log(performance.now() + row.ms);`,
		"comparison":  `console.log(performance.now() > row.ms);`,
		"row reverse": `console.log(row.ms + performance.now());`,
	} {
		t.Run(name, func(t *testing.T) {
			page := "<script>\nconst row = { ms: 1 };\n" + body + "\n</script>"
			findings := checkScopeForTest(t, page, "")
			wantScopeFinding(t, findings, scopeTimeText, "now")
		})
	}
}

// The patterns that keep the ISO strings are not bugs: parsing into a Date,
// comparing two at members as strings, and calling an array's at method.
func TestCheckScopeIgnoresSafeTimeText(t *testing.T) {
	pages := map[string]string{
		"Date.parse":  `console.log(Date.parse(r.at));`,
		"new Date":    `console.log(new Date(r.at));`,
		"two at":      `console.log(a.at < b.at);`,
		"at method":   `console.log(a.at(0));`,
		"number ms":   `console.log(Number(r.ms));`,
		"string type": `console.log(typeof r.at === "string");`,
		"plain equal": `console.log(r.at === "2026-01-01");`,
	}
	for name, body := range pages {
		t.Run(name, func(t *testing.T) {
			page := "<script>\nconst r = { ms: 1 }; const a = []; const b = [];\n" +
				body + "\n</script>"
			findings := checkScopeForTest(t, page, "")
			if hasScopeFinding(findings, scopeTimeText, "at") ||
				hasScopeFinding(findings, scopeTimeText, "now") {
				t.Fatalf("findings = %+v, want no time-text", findings)
			}
		})
	}
}

// A var is hoisted as undefined. Reading a member before the top-level
// statement that assigns it throws.
func TestCheckScopeFindsAStartupVarRead(t *testing.T) {
	page := `<script>
world.spawn();
var world = createWorld();
</script>`
	findings := checkScopeForTest(t, page, "")
	wantScopeFinding(t, findings, scopeStartupVar, "world")
	for _, finding := range findings {
		if finding.Rule == scopeStartupVar && finding.Name == "world" &&
			finding.Line != 2 {
			t.Fatalf("line = %d, want the read at 2", finding.Line)
		}
	}
}

// The minecraft shape: a top-level call reaches a hoisted function that reads
// the var before its initializer runs.
func TestCheckScopeFindsAStartupVarThroughAHoistedCall(t *testing.T) {
	page := `<script>
advance();
function advance() { return world.chunks.length; }
var world = { chunks: [] };
</script>`
	findings := checkScopeForTest(t, page, "")
	wantScopeFinding(t, findings, scopeStartupVar, "world")
	for _, finding := range findings {
		if finding.Rule == scopeStartupVar && finding.Name == "world" &&
			finding.Line != 2 {
			t.Fatalf("line = %d, want the call at 2", finding.Line)
		}
	}
}

// Reading the binding itself before assignment is allowed to be undefined; only
// a member access or call on it crashes.
func TestCheckScopeIgnoresAPlainStartupVarRead(t *testing.T) {
	page := `<script>
console.log(world);
var world = {};
</script>`
	findings := checkScopeForTest(t, page, "")
	if hasScopeFinding(findings, scopeStartupVar, "world") {
		t.Fatalf("findings = %+v, want no startup-var", findings)
	}
}

// A read after the assigning statement is fine.
func TestCheckScopeAcceptsAStartupVarReadAfterAssignment(t *testing.T) {
	page := `<script>
var world = { chunks: [] };
world.chunks.forEach(console.log);
</script>`
	findings := checkScopeForTest(t, page, "")
	if hasScopeFinding(findings, scopeStartupVar, "world") {
		t.Fatalf("findings = %+v, want no startup-var", findings)
	}
}

// A parameter or local of the same name is a different binding.
func TestCheckScopeIgnoresAShadowedStartupVar(t *testing.T) {
	page := `<script>
function init(world) { return world.chunks.length; }
init();
var world = { chunks: [] };
</script>`
	findings := checkScopeForTest(t, page, "")
	if hasScopeFinding(findings, scopeStartupVar, "world") {
		t.Fatalf("findings = %+v, want the parameter, not the var", findings)
	}
}

// The startup-var call edge follows the resolved binding too, so a callback
// parameter does not open the top-level function of the same name.
func TestCheckScopeResolvesStartupVarCallEdgesByBinding(t *testing.T) {
	page := `<script>
run(function () { return holder.x });
function run(cb) { cb() }
function cb() { return holder.x }
var holder = {};
</script>`
	findings := checkScopeForTest(t, page, "")
	if hasScopeFinding(findings, scopeStartupVar, "holder") {
		t.Fatalf("findings = %+v, want the parameter, not the top-level cb", findings)
	}
}

// A handler that runs later sees the finished page, so its var read is not a
// startup read.
func TestCheckScopeIgnoresAStartupVarReadInALaterHandler(t *testing.T) {
	page := `<script>
var layer;
addEventListener("load", function () { layer.clear(); });
function onKey() { layer.move(); }
addEventListener("keydown", onKey);
layer = makeLayer();
</script>`
	findings := checkScopeForTest(t, page, "")
	if hasScopeFinding(findings, scopeStartupVar, "layer") {
		t.Fatalf("findings = %+v, want no startup-var", findings)
	}
}

func TestNewScopeFindingsReportsTheNewRules(t *testing.T) {
	current := Site{HTML: `<script>
var world = {};
advance();
function advance() { return world.chunks.length; }
</script>`}
	next := Site{HTML: `<script>
advance();
function advance() { return world.chunks.length; }
var world = { chunks: [] };
const row = {};
console.log(Number(row.at));
</script>`}
	findings := NewScopeFindings(context.Background(), current, next)
	wantScopeFinding(t, findings, scopeStartupVar, "world")
	wantScopeFinding(t, findings, scopeTimeText, "at")
}

// The same page keeps its findings: only what the turn added is new.
func TestNewScopeFindingsKeepsTheOldTimeTextQuiet(t *testing.T) {
	page := `<script>
const row = {};
console.log(Number(row.at));
</script>`
	findings := NewScopeFindings(
		context.Background(),
		Site{HTML: page},
		Site{HTML: page + `<script>console.log("later");</script>`},
	)
	if hasScopeFinding(findings, scopeTimeText, "at") {
		t.Fatalf("findings = %+v, want the old time-text quiet", findings)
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

// The call edge follows the binding the parser resolved, not the name. The
// draw inside canvasTex is its parameter, so it does not open the top-level
// draw (the counter-strike false warning).
func TestCheckScopeResolvesTDZCallEdgesByBinding(t *testing.T) {
	page := `<script>
const tex = canvasTex(512, function (ctx, size) { return size });
function canvasTex(size, draw) {
  draw(size);
}
function draw() {
  return knifeAlt;
}
const knifeAlt = 1;
</script>`
	findings := checkScopeForTest(t, page, "")
	if hasScopeFinding(findings, scopeStartupTDZ, "knifeAlt") {
		t.Fatalf("findings = %+v, want the parameter, not the top-level draw", findings)
	}
}

// A handler body runs on the event, not at startup.
func TestCheckScopeIgnoresAFunctionExpressionHandler(t *testing.T) {
	page := `<script>
addEventListener("click", function () { setLoadout(false) });
obj.onclick = function () { return BINDS.forward };
setTimeout(function () { return BINDS.forward }, 10);
function setLoadout(on) { return BINDS.forward }
const BINDS = {};
</script>`
	findings := checkScopeForTest(t, page, "")
	if hasScopeFinding(findings, scopeStartupTDZ, "BINDS") {
		t.Fatalf("findings = %+v, want no startup read from a handler", findings)
	}
}

// A call after a conditional return is reachable: the return only leaves that
// branch, so the startup path still reaches the function it calls.
func TestCheckScopeKeepsCallsAfterAConditionalReturn(t *testing.T) {
	page := `<script>
start(true);
function start(go) { if (!go) return; useLate(); }
function useLate() { return late.x; }
const late = {};
</script>`
	findings := checkScopeForTest(t, page, "")
	wantScopeFinding(t, findings, scopeStartupTDZ, "late")
}

// A direct return does end its own block, so nothing after it runs at startup.
func TestCheckScopeIgnoresCallsAfterADirectReturn(t *testing.T) {
	page := `<script>
start();
function start() {
  return;
  useLate();
}
function useLate() { return late.x; }
const late = {};
</script>`
	findings := checkScopeForTest(t, page, "")
	if hasScopeFinding(findings, scopeStartupTDZ, "late") {
		t.Fatalf("findings = %+v, want the call after the return ignored", findings)
	}
}

// The startup-var edge uses the same cutoff: a conditional return does not
// hide the call that follows the if.
func TestCheckScopeKeepsAStartupVarAfterAConditionalReturn(t *testing.T) {
	page := `<script>
start(true);
function start(go) { if (!go) return; useWorld(); }
function useWorld() { return world.x; }
var world = {};
</script>`
	findings := checkScopeForTest(t, page, "")
	wantScopeFinding(t, findings, scopeStartupVar, "world")
}

// An optional access or call is safe while the binding is undefined, so it is
// not the crash the startup-var rule looks for.
func TestCheckScopeIgnoresOptionalStartupVarReads(t *testing.T) {
	for _, read := range []string{
		"world?.spawn()",
		"world?.[key]()",
		"world?.()",
	} {
		t.Run(read, func(t *testing.T) {
			page := `<script>
` + read + `;
var world = {};
</script>`
			findings := checkScopeForTest(t, page, "")
			if hasScopeFinding(findings, scopeStartupVar, "world") {
				t.Fatalf("findings = %+v, want the optional access accepted", findings)
			}
		})
	}
}

// A direct use after a return still counts: the caller can get past it.
func TestCheckScopeKeepsADirectUseAfterAReturn(t *testing.T) {
	page := `<script>
setHome(true);
function setHome(on) {
  if (!on) return;
  firing = false;
}
const firing = false;
</script>`
	findings := checkScopeForTest(t, page, "")
	wantScopeFinding(t, findings, scopeStartupTDZ, "firing")
}

// A journal call inside a try is a probe of an optional key: the page handles
// the throw. A call outside still has to name a declared key.
func TestCheckScopeIgnoresAJournalProbeInTry(t *testing.T) {
	page := `<script>
try { const feed = bd.journal("mp_act") } catch (err) {}
bd.journal("nope");
</script>`
	findings := checkScopeForTest(t, page, `{"known":{}}`)
	if hasScopeFinding(findings, scopeJournalKey, "mp_act") {
		t.Fatalf("findings = %+v, want the try probe accepted", findings)
	}
	wantScopeFinding(t, findings, scopeJournalKey, "nope")
}

// A try inside a function still protects its own body: the catch is in the
// same function as the call, so a missing optional key is handled there.
func TestCheckScopeIgnoresAJournalProbeInAFunction(t *testing.T) {
	page := `<script>
function probe() { try { bd.journal("optional") } catch (err) {} }
probe();
</script>`
	findings := checkScopeForTest(t, page, `{"known":{}}`)
	if hasScopeFinding(findings, scopeJournalKey, "optional") {
		t.Fatalf("findings = %+v, want the function's own catch to cover the probe", findings)
	}
}

// Only the try body a catch covers is a probe. A finally, the catch body, and
// a callback registered inside the try all run with that catch gone.
func TestCheckScopeKeepsJournalCallsACatchCannotHandle(t *testing.T) {
	page := `<script>
try { bd.journal("in_try") } catch (err) {}
try { bd.journal("in_finally") } finally {}
try { setTimeout(function () { bd.journal("in_callback") }) } catch (err) {}
try { bd.journal("in_catch_ok") } catch (err) { bd.journal("in_catch") }
</script>`
	findings := checkScopeForTest(t, page, `{"known":{}}`)
	for _, key := range []string{"in_finally", "in_callback", "in_catch"} {
		if !hasScopeFinding(findings, scopeJournalKey, key) {
			t.Errorf("findings = %+v, want %q reported", findings, key)
		}
	}
	for _, key := range []string{"in_try", "in_catch_ok"} {
		if hasScopeFinding(findings, scopeJournalKey, key) {
			t.Errorf("findings = %+v, want %q accepted as covered by its catch", findings, key)
		}
	}
}

// A function declaration inside a top-level block is hoisted and runs at
// startup, so a call into it is a startup path (wonderland's hoodSpot).
func TestCheckScopeFollowsANestedBlockFunction(t *testing.T) {
	page := `<script>
{
  function hoodSpot(a) { return roadSamples[a] }
  const spot = hoodSpot(0)
}
const roadSamples = []
</script>`
	findings := checkScopeForTest(t, page, "")
	wantScopeFinding(t, findings, scopeStartupTDZ, "roadSamples")
	for _, finding := range findings {
		if finding.Rule == scopeStartupTDZ && finding.Name == "roadSamples" &&
			finding.Line != 4 {
			t.Fatalf("line = %d, want the call at 4", finding.Line)
		}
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

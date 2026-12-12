package webmaster

import (
	"context"
	"crypto/sha256"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/js"
	"golang.org/x/net/html"
)

// The rules a scope finding can carry. They key the shadow-mode log and the
// diff against the page the turn started from.
const (
	scopeNoUndef    = "no-undef"
	scopeStartupTDZ = "startup-tdz"
	scopeJournalKey = "journal-key"
	scopeTimeText   = "time-text"
	scopeStartupVar = "startup-var"
)

const (
	// scopeDeadline bounds one run. A page past it reports nothing.
	scopeDeadline = 500 * time.Millisecond
	// scopeCallDepth is how many hoisted function calls a startup TDZ follows.
	scopeCallDepth = 3
	// scopeCacheSize is how many page results the cache keeps before it starts
	// over.
	scopeCacheSize = 64
)

// ScopeFinding is one static scope problem in a page's scripts. Line is an
// html line, or the script's first line when the token pass cannot place it.
type ScopeFinding struct {
	Rule string
	Name string
	Line int
	// via is the hoisted function whose body made the startup read, when the
	// finding came through a call. It places the blame line and is not logged.
	via string
}

// scopeUnit is one JavaScript program from the page: all classic scripts
// merged, or one module script. Spans map its source lines to html lines.
type scopeUnit struct {
	source    string
	module    bool
	classic   bool
	firstLine int
	spans     []scopeSpan
	ast       *js.AST
	index     *scopeIndex
}

type scopeSpan struct {
	line int
	html int
}

// scopeRun is one scope check's result. applied names the rules this run could
// apply: a page that loads an external script, or uses with or eval, leaves
// no-undef out, and a page the parser rejects leaves every rule out. finished
// reports the run reached its end before the deadline, so only a finished run
// is cached.
type scopeRun struct {
	findings []ScopeFinding
	applied  map[string]bool
	finished bool
}

// CheckScope runs the static scope rules over a page in shadow mode. It only
// returns findings; the caller decides what to log. The result is cached by the
// page and its journal schema keys, and a run that is already busy or past its
// deadline reports nothing.
func CheckScope(ctx context.Context, page, journalSchema string) []ScopeFinding {
	return checkPageScope(ctx, page, journalSchema).findings
}

// checkPageScope is CheckScope with the run's result state.
func checkPageScope(ctx context.Context, page, journalSchema string) scopeRun {
	keys := journalSchemaKeys(journalSchema)
	key := scopeCacheKey(page, keys)
	if run, ok := scopeCacheGet(key); ok {
		return run
	}
	select {
	case scopeSlot <- struct{}{}:
		defer func() { <-scopeSlot }()
	default:
		return scopeRun{}
	}
	ctx, cancel := context.WithTimeout(ctx, scopeDeadline)
	defer cancel()
	run := checkScope(ctx, page, keys)
	if run.finished {
		scopeCachePut(key, run)
	}
	return run
}

// NewScopeFindings returns the findings on next that current does not already
// carry, keyed by rule and name. Lines move between versions; names do not. A
// rule the current page's run did not apply has no baseline: a page that skipped
// no-undef must not report a read it already had as new. The comparison itself
// is per rule, so a rule that did run still reports.
func NewScopeFindings(ctx context.Context, current, next Site) []ScopeFinding {
	old := checkPageScope(ctx, current.HTML, current.JournalSchema)
	fresh := checkPageScope(ctx, next.HTML, next.JournalSchema)
	seen := make(map[string]bool, len(old.findings))
	for _, finding := range old.findings {
		seen[scopeFindingKey(finding)] = true
	}
	var findings []ScopeFinding
	for _, finding := range fresh.findings {
		if !old.applied[finding.Rule] || seen[scopeFindingKey(finding)] {
			continue
		}
		findings = append(findings, finding)
	}
	return findings
}

func scopeFindingKey(finding ScopeFinding) string {
	return finding.Rule + "\x00" + finding.Name
}

// checkScope parses every script and runs the rules. The run is unfinished when
// the deadline cuts it short, and applies no rule when the page holds syntax the
// parser cannot read.
func checkScope(ctx context.Context, page string, journalKeys []string) scopeRun {
	classic, modules, _, _ := pageScripts(page)
	units := scopeUnits(classic, modules)
	pageNames, external := pageScopeNames(page)
	applied := map[string]bool{
		scopeStartupTDZ: true,
		scopeJournalKey: true,
		scopeTimeText:   true,
		scopeStartupVar: true,
	}
	if !external {
		applied[scopeNoUndef] = true
	}
	if len(units) == 0 {
		return scopeRun{applied: applied, finished: true}
	}
	for i := range units {
		if ctx.Err() != nil {
			return scopeRun{}
		}
		// tdewolff reads `accessor x = 1` as two fields instead of rejecting
		// it, so skip the page rather than run on a wrong scope.
		if strings.Contains(units[i].source, "accessor") {
			return scopeRun{finished: true}
		}
		ast, err := js.Parse(parse.NewInputString(units[i].source), js.Options{})
		if err != nil {
			// tdewolff has no error recovery and rejects syntax esbuild still
			// accepts. Skip the whole page rather than guess at its scope.
			return scopeRun{finished: true}
		}
		units[i].ast = ast
	}

	for name := range scopeGlobals(units) {
		pageNames[name] = true
	}
	scoped := applied[scopeNoUndef]
	if scoped && hasWithOrEval(units) {
		scoped = false
		delete(applied, scopeNoUndef)
	}

	type rawFinding struct {
		finding ScopeFinding
		unit    *scopeUnit
	}
	seen := map[string]bool{}
	var raw []rawFinding
	add := func(rule, name string, unit *scopeUnit, via string) {
		key := rule + "\x00" + name
		if seen[key] {
			return
		}
		seen[key] = true
		raw = append(raw, rawFinding{
			finding: ScopeFinding{Rule: rule, Name: name, via: via},
			unit:    unit,
		})
	}
	for i := range units {
		if ctx.Err() != nil {
			return scopeRun{}
		}
		unit := &units[i]
		if scoped {
			for name := range undeclaredReads(unit.ast, pageNames, unitImports(unit.ast)) {
				add(scopeNoUndef, name, unit, "")
			}
		}
		for name, via := range startupTDZ(unit.ast) {
			add(scopeStartupTDZ, name, unit, via)
		}
		for name, via := range startupVar(unit.ast) {
			add(scopeStartupVar, name, unit, via)
		}
		for name := range timeText(unit.ast) {
			add(scopeTimeText, name, unit, "")
		}
		for _, key := range journalCalls(unit.ast) {
			if !scopeHasKey(journalKeys, key) {
				add(scopeJournalKey, key, unit, "")
			}
		}
	}
	if len(raw) == 0 {
		return scopeRun{applied: applied, finished: true}
	}

	pageLines := strings.Count(page, "\n") + 1
	findings := make([]ScopeFinding, len(raw))
	for i := range raw {
		if ctx.Err() != nil {
			return scopeRun{}
		}
		unit := raw[i].unit
		if unit.index == nil {
			unit.index = unit.indexTokens(pageLines)
		}
		findings[i] = raw[i].finding
		findings[i].Line = scopeLine(unit, findings[i])
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Rule != findings[j].Rule {
			return findings[i].Rule < findings[j].Rule
		}
		return findings[i].Name < findings[j].Name
	})
	// The work above can land past the deadline. A run that did is not a
	// result: report nothing and leave the cache alone.
	if ctx.Err() != nil {
		return scopeRun{}
	}
	return scopeRun{findings: findings, applied: applied, finished: true}
}

// scopeUnits builds the programs the browser runs: classic scripts share one
// global scope, so they merge into one source with the separators CheckPage
// uses; each module is its own program.
func scopeUnits(classic, modules []pageScript) []scopeUnit {
	var units []scopeUnit
	if len(classic) > 0 {
		unit := scopeUnit{classic: true, firstLine: classic[0].line}
		var source strings.Builder
		line := 1
		for _, block := range classic {
			unit.spans = append(unit.spans, scopeSpan{line: line, html: block.line})
			source.WriteString(block.content)
			source.WriteString(";\n")
			line += strings.Count(block.content, "\n") + 1
		}
		unit.source = source.String()
		units = append(units, unit)
	}
	for _, block := range modules {
		units = append(units, scopeUnit{
			source:    block.content,
			module:    true,
			firstLine: block.line,
			spans:     []scopeSpan{{line: 1, html: block.line}},
		})
	}
	return units
}

// scopeGlobals collects the names a page's own scripts put on the global
// object: a classic script's top-level declarations, window.x assignments and,
// in a classic script, an assignment to a name that was never declared.
func scopeGlobals(units []scopeUnit) map[string]bool {
	globals := map[string]bool{}
	for i := range units {
		unit := &units[i]
		if unit.classic {
			for _, variable := range unit.ast.Declared {
				globals[string(variable.Data)] = true
			}
		}
		js.Walk(&globalAssignVisitor{module: unit.module, globals: globals}, unit.ast)
	}
	return globals
}

type globalAssignVisitor struct {
	module  bool
	globals map[string]bool
}

func (v *globalAssignVisitor) Enter(node js.INode) js.IVisitor {
	assign, ok := node.(*js.BinaryExpr)
	if !ok || assign.Op != js.EqToken {
		return v
	}
	switch target := assign.X.(type) {
	case *js.DotExpr:
		base, ok := target.X.(*js.Var)
		if !ok {
			return v
		}
		switch string(base.Data) {
		case "window", "globalThis", "self":
			if name, ok := dotName(target.Y); ok && name != "" {
				v.globals[name] = true
			}
		}
	case *js.Var:
		if !v.module && resolveVar(target).Decl == js.NoDecl {
			v.globals[string(target.Data)] = true
		}
	}
	return v
}

func (v *globalAssignVisitor) Exit(js.INode) {}

// pageScopeNames reads the names the html itself declares: element ids, which
// a browser exposes on window, and whether the page loads an external script
// whose bindings this check cannot see.
func pageScopeNames(page string) (map[string]bool, bool) {
	names := map[string]bool{}
	external := false
	tokens := html.NewTokenizer(strings.NewReader(page))
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			return names, external
		case html.StartTagToken, html.SelfClosingTagToken:
		default:
			continue
		}
		name, _ := tokens.TagName()
		isScript := string(name) == "script"
		for {
			key, value, more := tokens.TagAttr()
			switch string(key) {
			case "id":
				if id := string(value); id != "" {
					names[id] = true
				}
			case "src":
				if isScript {
					external = true
				}
			}
			if !more {
				break
			}
		}
	}
}

// hasWithOrEval reports a page whose scope a static pass cannot know. Both
// change what a name resolves to at runtime.
func hasWithOrEval(units []scopeUnit) bool {
	visitor := &scopeSkipVisitor{}
	for i := range units {
		if visitor.found {
			return true
		}
		js.Walk(visitor, units[i].ast)
	}
	return visitor.found
}

type scopeSkipVisitor struct {
	found bool
}

func (v *scopeSkipVisitor) Enter(node js.INode) js.IVisitor {
	if v.found {
		return nil
	}
	switch node := node.(type) {
	case *js.WithStmt:
		v.found = true
	case *js.CallExpr:
		if callee, ok := node.X.(*js.Var); ok && string(callee.Data) == "eval" {
			v.found = true
		}
	}
	return v
}

func (v *scopeSkipVisitor) Exit(js.INode) {}

// undeclaredReads names every unbound name that is read outside typeof. The
// top-level Undeclared set is already linked to outer declarations by
// HoistUndeclared, so a name that resolves to a binding stays out.
func undeclaredReads(
	ast *js.AST, pageNames map[string]bool, imports map[string]bool,
) map[string]bool {
	plain := plainReads(ast)
	names := map[string]bool{}
	for _, variable := range ast.Undeclared {
		if variable.Decl != js.NoDecl || variable.Uses == 0 {
			continue
		}
		name := string(variable.Data)
		if !plain[name] || browserGlobals[name] || pageNames[name] || imports[name] {
			continue
		}
		names[name] = true
	}
	return names
}

// plainReads marks names read anywhere except directly under typeof, where an
// undeclared name is safe.
func plainReads(ast *js.AST) map[string]bool {
	visitor := &scopeReadVisitor{plain: map[string]bool{}}
	js.Walk(visitor, ast)
	return visitor.plain
}

type scopeReadVisitor struct {
	parents []js.INode
	plain   map[string]bool
}

func (v *scopeReadVisitor) Enter(node js.INode) js.IVisitor {
	if variable, ok := node.(*js.Var); ok && !v.underTypeof() {
		if resolveVar(variable).Decl == js.NoDecl {
			v.plain[string(variable.Data)] = true
		}
	}
	v.parents = append(v.parents, node)
	return v
}

func (v *scopeReadVisitor) Exit(js.INode) {
	v.parents = v.parents[:len(v.parents)-1]
}

func (v *scopeReadVisitor) underTypeof() bool {
	if len(v.parents) == 0 {
		return false
	}
	unary, ok := v.parents[len(v.parents)-1].(*js.UnaryExpr)
	return ok && unary.Op == js.TypeofToken
}

// unitImports names the module bindings. The parser keeps imports out of every
// scope, so a check that reads scope.Undeclared must add them itself.
func unitImports(ast *js.AST) map[string]bool {
	imports := map[string]bool{}
	for _, statement := range ast.List {
		stmt, ok := statement.(*js.ImportStmt)
		if !ok {
			continue
		}
		if stmt.Default != nil {
			imports[string(stmt.Default)] = true
		}
		for _, alias := range stmt.List {
			if alias.Binding != nil {
				imports[string(alias.Binding)] = true
			}
		}
	}
	return imports
}

// startupTDZ names top-level let, const and class bindings that a top-level
// read reaches before its declaration, including reads reached through up to
// scopeCallDepth hoisted function calls. The value is the function a call edge
// went through, or empty for a direct read.
func startupTDZ(ast *js.AST) map[string]string {
	declaredAt := map[*js.Var]int{}
	funcs := map[*js.Var]*js.FuncDecl{}
	for i, statement := range ast.List {
		for _, variable := range topLevelLexicalVars(statement) {
			if _, ok := declaredAt[variable]; !ok {
				declaredAt[variable] = i
			}
		}
		topLevelFuncs(funcs, statement)
	}
	if len(declaredAt) == 0 {
		return nil
	}

	funcReads := map[*js.Var][]*js.Var{}
	funcCalls := map[*js.Var][]*js.Var{}
	for key, decl := range funcs {
		walker := &tdzWalker{skipFuncs: true}
		js.Walk(walker, &decl.Body)
		funcReads[key] = walker.vars
		funcCalls[key] = walker.calls
	}

	isTDZ := func(variable *js.Var, statement int) bool {
		variable = resolveVar(variable)
		declared, ok := declaredAt[variable]
		return ok && declared > statement
	}

	findings := map[string]string{}
	for i, statement := range ast.List {
		walker := &tdzWalker{skipFuncs: true}
		js.Walk(walker, statement)
		for _, variable := range walker.vars {
			if isTDZ(variable, i) {
				recordTDZ(findings, string(resolveVar(variable).Data), "")
			}
		}

		type callEdge struct {
			key   *js.Var
			depth int
		}
		queue := make([]callEdge, 0, len(walker.calls))
		for _, callee := range walker.calls {
			queue = append(queue, callEdge{key: resolveVar(callee), depth: 1})
		}
		visited := map[*js.Var]bool{}
		for len(queue) > 0 {
			edge := queue[0]
			queue = queue[1:]
			if visited[edge.key] {
				continue
			}
			visited[edge.key] = true
			if _, ok := funcs[edge.key]; !ok {
				continue
			}
			for _, variable := range funcReads[edge.key] {
				if isTDZ(variable, i) {
					recordTDZ(findings, string(resolveVar(variable).Data),
						string(edge.key.Data))
				}
			}
			if edge.depth < scopeCallDepth {
				for _, callee := range funcCalls[edge.key] {
					queue = append(queue, callEdge{
						key:   resolveVar(callee),
						depth: edge.depth + 1,
					})
				}
			}
		}
	}
	return findings
}

// topLevelFuncs collects the function declarations a top-level statement can
// reach without entering a function body: its own declarations and those
// inside a top-level block. The key is the binding the parser resolves, so a
// call follows only the declaration it names.
func topLevelFuncs(funcs map[*js.Var]*js.FuncDecl, statement js.IStmt) {
	switch stmt := statement.(type) {
	case *js.FuncDecl:
		if stmt.Name != nil {
			funcs[resolveVar(stmt.Name)] = stmt
		}
	case *js.BlockStmt:
		for _, item := range stmt.List {
			topLevelFuncs(funcs, item)
		}
	case *js.ExportStmt:
		if decl, ok := stmt.Decl.(*js.FuncDecl); ok && decl.Name != nil {
			funcs[resolveVar(decl.Name)] = decl
		}
	}
}

// recordTDZ keeps the first reason for a name, so a page with many calls into
// the same function reports one line per name.
func recordTDZ(findings map[string]string, name, via string) {
	if _, ok := findings[name]; !ok {
		findings[name] = via
	}
}

// tdzWalker collects the vars read and the names called along one startup
// path. A return cuts off the rest of its own statement list; a return inside
// a conditional body cuts only that body, so a call after the if still counts.
type tdzWalker struct {
	skipFuncs bool
	// dead marks a statement list whose remaining siblings follow a return.
	dead []bool
	// parents is the node stack, so a return can tell a direct sibling from
	// one inside a conditional body.
	parents []js.INode
	vars    []*js.Var
	calls   []*js.Var
}

func (w *tdzWalker) Enter(node js.INode) js.IVisitor {
	if w.isDead() {
		return nil
	}
	if w.skipFuncs {
		// FuncDecl covers declarations and function expressions, so a handler
		// passed to addEventListener, onclick or setTimeout is not startup code.
		switch node.(type) {
		case *js.FuncDecl, *js.ArrowFunc, *js.MethodDecl, *js.ClassDecl, *js.Field:
			return nil
		}
	}
	switch node := node.(type) {
	case *js.BinaryExpr:
		switch node.Op {
		case js.OrToken, js.AndToken, js.NullishToken:
			// Only the left operand is always evaluated.
			js.Walk(w, node.X)
			return nil
		}
	case *js.CondExpr:
		js.Walk(w, node.Cond)
		return nil
	case *js.BlockStmt, *js.CaseClause:
		w.dead = append(w.dead, false)
	case *js.Var:
		w.vars = append(w.vars, node)
	case *js.CallExpr:
		// A call after a return in the same body may never run when the
		// function is called, so it is not a startup path. Direct uses still
		// count: a call can get past the return.
		if callee, ok := node.X.(*js.Var); ok {
			w.calls = append(w.calls, callee)
		}
	}
	w.parents = append(w.parents, node)
	return w
}

func (w *tdzWalker) Exit(node js.INode) {
	if _, ok := node.(*js.ReturnStmt); ok && w.directInList() {
		w.dead[len(w.dead)-1] = true
	}
	switch node.(type) {
	case *js.BlockStmt, *js.CaseClause:
		w.dead = w.dead[:len(w.dead)-1]
	}
	w.parents = w.parents[:len(w.parents)-1]
}

func (w *tdzWalker) isDead() bool {
	return len(w.dead) > 0 && w.dead[len(w.dead)-1]
}

// directInList reports a return written directly in a statement list, not as
// the single statement of an if or loop body. The parent stack holds the
// return itself last.
func (w *tdzWalker) directInList() bool {
	if len(w.parents) < 2 || len(w.dead) == 0 {
		return false
	}
	switch w.parents[len(w.parents)-2].(type) {
	case *js.BlockStmt, *js.CaseClause:
		return true
	}
	return false
}

// topLevelLexicalVars returns the let, const and class bindings a statement
// declares, including one behind export.
func topLevelLexicalVars(statement js.IStmt) []*js.Var {
	switch stmt := statement.(type) {
	case *js.VarDecl:
		if stmt.TokenType != js.ConstToken && stmt.TokenType != js.LetToken {
			return nil
		}
		var vars []*js.Var
		for _, element := range stmt.List {
			vars = append(vars, bindingVars(element.Binding)...)
		}
		return vars
	case *js.ClassDecl:
		if stmt.Name != nil {
			return []*js.Var{stmt.Name}
		}
	case *js.ExportStmt:
		switch decl := stmt.Decl.(type) {
		case *js.VarDecl:
			return topLevelLexicalVars(decl)
		case *js.ClassDecl:
			return topLevelLexicalVars(decl)
		}
	}
	return nil
}

func bindingVars(binding js.IBinding) []*js.Var {
	switch binding := binding.(type) {
	case *js.Var:
		return []*js.Var{binding}
	case *js.BindingArray:
		var vars []*js.Var
		for _, item := range binding.List {
			vars = append(vars, bindingVars(item.Binding)...)
		}
		if binding.Rest != nil {
			vars = append(vars, bindingVars(binding.Rest)...)
		}
		return vars
	case *js.BindingObject:
		var vars []*js.Var
		for _, item := range binding.List {
			if item.Value.Binding != nil {
				vars = append(vars, bindingVars(item.Value.Binding)...)
			}
		}
		if binding.Rest != nil {
			vars = append(vars, bindingVars(binding.Rest)...)
		}
		return vars
	}
	return nil
}

func resolveVar(variable *js.Var) *js.Var {
	for i := 0; variable.Link != nil && i < 32; i++ {
		variable = variable.Link
	}
	return variable
}

// timeText names the patterns that treat a journal row's time string as a
// number: converting it, subtracting it, comparing it to a number, or asking
// typeof for a number. The name is the member read, at or now.
func timeText(ast *js.AST) map[string]bool {
	visitor := &timeTextVisitor{names: map[string]bool{}}
	js.Walk(visitor, ast)
	return visitor.names
}

type timeTextVisitor struct {
	names map[string]bool
}

func (v *timeTextVisitor) Enter(node js.INode) js.IVisitor {
	switch node := node.(type) {
	case *js.CallExpr:
		if scopeConvertsAt(node) {
			v.names["at"] = true
		}
	case *js.UnaryExpr:
		if node.Op == js.PosToken && scopeAtMember(node.X) {
			v.names["at"] = true
		}
	case *js.BinaryExpr:
		if scopeAtArithmetic(node) || scopeAtCompare(node) ||
			scopeAtTypeof(node) {
			v.names["at"] = true
		}
		if scopeMixesClock(node) {
			v.names["now"] = true
		}
	}
	return v
}

func (v *timeTextVisitor) Exit(js.INode) {}

// scopeConvertsAt reports Number(row.at), parseInt(row.at) and parseFloat of
// the same member. Date.parse and new Date keep the string and are fine.
func scopeConvertsAt(call *js.CallExpr) bool {
	callee, ok := call.X.(*js.Var)
	if !ok || resolveVar(callee).Decl != js.NoDecl {
		return false
	}
	switch string(callee.Data) {
	case "Number", "parseInt", "parseFloat":
	default:
		return false
	}
	if len(call.Args.List) == 0 {
		return false
	}
	return scopeAtMember(call.Args.List[0].Value)
}

// scopeAtMember reports a member read named at. A call such as list.at(0) is
// an array method and not a journal row.
func scopeAtMember(expr js.IExpr) bool {
	return scopeMemberName(expr, "at")
}

func scopeMemberName(expr js.IExpr, name string) bool {
	dot, ok := expr.(*js.DotExpr)
	if !ok {
		return false
	}
	member, ok := dotName(dot.Y)
	return ok && member == name
}

// scopeAtArithmetic reports subtraction with a time string on either side.
func scopeAtArithmetic(expr *js.BinaryExpr) bool {
	return expr.Op == js.SubToken &&
		(scopeAtMember(expr.X) || scopeAtMember(expr.Y))
}

// scopeAtCompare reports an ordering comparison between a time string and
// something that reads as a number. Two at members compare as ISO strings,
// which sorts correctly.
func scopeAtCompare(expr *js.BinaryExpr) bool {
	switch expr.Op {
	case js.LtToken, js.GtToken, js.LtEqToken, js.GtEqToken:
	default:
		return false
	}
	return (scopeAtMember(expr.X) && scopeNumberish(expr.Y)) ||
		(scopeAtMember(expr.Y) && scopeNumberish(expr.X))
}

func scopeNumberish(expr js.IExpr) bool {
	if scopeAtMember(expr) {
		return false
	}
	switch expr := expr.(type) {
	case *js.LiteralExpr:
		return expr.TokenType != js.StringToken && expr.TokenType != js.TemplateToken
	case *js.TemplateExpr:
		return false
	}
	return true
}

// scopeAtTypeof reports typeof row.at === "number", or its !== form.
func scopeAtTypeof(expr *js.BinaryExpr) bool {
	if expr.Op != js.EqEqEqToken && expr.Op != js.NotEqEqToken {
		return false
	}
	left := scopeTypeofAt(expr.X) && scopeNumberString(expr.Y)
	right := scopeTypeofAt(expr.Y) && scopeNumberString(expr.X)
	return left || right
}

func scopeTypeofAt(expr js.IExpr) bool {
	unary, ok := expr.(*js.UnaryExpr)
	return ok && unary.Op == js.TypeofToken && scopeAtMember(unary.X)
}

func scopeNumberString(expr js.IExpr) bool {
	literal, ok := expr.(*js.LiteralExpr)
	return ok && literal.TokenType == js.StringToken &&
		scopeStringLiteral(literal.Data) == "number"
}

// scopeMixesClock reports one binary operation that combines performance.now()
// with another clock: Date.now(), bd.now() or a .ms field.
func scopeMixesClock(expr *js.BinaryExpr) bool {
	switch expr.Op {
	case js.AddToken, js.SubToken, js.LtToken, js.GtToken,
		js.LtEqToken, js.GtEqToken:
	default:
		return false
	}
	return (scopeMethodCall(expr.X, "performance", "now") &&
		scopeOtherClock(expr.Y)) ||
		(scopeMethodCall(expr.Y, "performance", "now") &&
			scopeOtherClock(expr.X))
}

func scopeOtherClock(expr js.IExpr) bool {
	return scopeMethodCall(expr, "Date", "now") ||
		scopeMethodCall(expr, "bd", "now") ||
		scopeMemberName(expr, "ms")
}

// scopeMethodCall reports base.method() where base is the global, not a local
// binding of the same name.
func scopeMethodCall(expr js.IExpr, base, method string) bool {
	call, ok := expr.(*js.CallExpr)
	if !ok {
		return false
	}
	dot, ok := call.X.(*js.DotExpr)
	if !ok {
		return false
	}
	variable, ok := dot.X.(*js.Var)
	if !ok || string(variable.Data) != base || resolveVar(variable).Decl != js.NoDecl {
		return false
	}
	return scopeMemberName(dot, method)
}

// startupVar names top-level var bindings that a top-level read reaches before
// the statement that assigns them, including reads reached through up to
// scopeCallDepth hoisted function calls. Only a member access or call on the
// binding counts: reading undefined alone is harmless. The value is the
// function a call edge went through, or empty for a direct read.
func startupVar(ast *js.AST) map[string]string {
	declared := map[*js.Var]bool{}
	assignedAt := map[*js.Var]int{}
	for i, statement := range ast.List {
		for _, decl := range topLevelVarDecls(statement) {
			for _, element := range decl.List {
				for _, variable := range bindingVars(element.Binding) {
					variable = resolveVar(variable)
					declared[variable] = true
					if element.Default == nil {
						continue
					}
					if _, ok := assignedAt[variable]; !ok {
						assignedAt[variable] = i
					}
				}
			}
		}
		if target := topLevelAssignVar(statement); target != nil {
			target = resolveVar(target)
			if _, ok := assignedAt[target]; !ok {
				assignedAt[target] = i
			}
		}
	}
	if len(declared) == 0 {
		return nil
	}

	funcs := map[*js.Var]*js.FuncDecl{}
	for _, statement := range ast.List {
		topLevelFuncs(funcs, statement)
	}
	funcReads := map[*js.Var][]*js.Var{}
	funcCalls := map[*js.Var][]*js.Var{}
	for key, decl := range funcs {
		walker := &varReadWalker{skipFuncs: true}
		js.Walk(walker, &decl.Body)
		funcReads[key] = walker.reads
		funcCalls[key] = walker.calls
	}

	isEarly := func(variable *js.Var, statement int) (string, bool) {
		variable = resolveVar(variable)
		if !declared[variable] {
			return "", false
		}
		assigned, ok := assignedAt[variable]
		if !ok || statement >= assigned {
			return "", false
		}
		return string(variable.Data), true
	}

	findings := map[string]string{}
	for i, statement := range ast.List {
		walker := &varReadWalker{skipFuncs: true}
		js.Walk(walker, statement)
		for _, variable := range walker.reads {
			if name, ok := isEarly(variable, i); ok {
				recordTDZ(findings, name, "")
			}
		}

		type callEdge struct {
			key   *js.Var
			depth int
		}
		queue := make([]callEdge, 0, len(walker.calls))
		for _, callee := range walker.calls {
			queue = append(queue, callEdge{key: resolveVar(callee), depth: 1})
		}
		visited := map[*js.Var]bool{}
		for len(queue) > 0 {
			edge := queue[0]
			queue = queue[1:]
			if visited[edge.key] {
				continue
			}
			visited[edge.key] = true
			if _, ok := funcs[edge.key]; !ok {
				continue
			}
			for _, variable := range funcReads[edge.key] {
				if name, ok := isEarly(variable, i); ok {
					recordTDZ(findings, name, string(edge.key.Data))
				}
			}
			if edge.depth < scopeCallDepth {
				for _, callee := range funcCalls[edge.key] {
					queue = append(queue, callEdge{
						key:   resolveVar(callee),
						depth: edge.depth + 1,
					})
				}
			}
		}
	}
	return findings
}

// topLevelVarDecls returns the var declaration a top-level statement holds,
// including one behind export.
func topLevelVarDecls(statement js.IStmt) []*js.VarDecl {
	switch stmt := statement.(type) {
	case *js.VarDecl:
		if stmt.TokenType == js.VarToken {
			return []*js.VarDecl{stmt}
		}
	case *js.ExportStmt:
		if decl, ok := stmt.Decl.(*js.VarDecl); ok {
			return topLevelVarDecls(decl)
		}
	}
	return nil
}

// topLevelAssignVar returns the binding a top-level `v = ...` statement
// assigns.
func topLevelAssignVar(statement js.IStmt) *js.Var {
	expr, ok := statement.(*js.ExprStmt)
	if !ok {
		return nil
	}
	assign, ok := expr.Value.(*js.BinaryExpr)
	if !ok || assign.Op != js.EqToken {
		return nil
	}
	target, _ := assign.X.(*js.Var)
	return target
}

// varReadWalker collects the vars read through a member or call and the names
// called, skipping function bodies when skipFuncs is set. A return cuts off
// the rest of its own statement list only.
type varReadWalker struct {
	skipFuncs bool
	dead      []bool
	parents   []js.INode
	reads     []*js.Var
	calls     []*js.Var
}

func (w *varReadWalker) Enter(node js.INode) js.IVisitor {
	if w.isDead() {
		return nil
	}
	if w.skipFuncs {
		switch node.(type) {
		case *js.FuncDecl, *js.ArrowFunc, *js.MethodDecl, *js.ClassDecl, *js.Field:
			return nil
		}
	}
	switch node := node.(type) {
	case *js.BlockStmt, *js.CaseClause:
		w.dead = append(w.dead, false)
	case *js.Var:
		if w.memberRead(node) {
			w.reads = append(w.reads, node)
		}
	case *js.CallExpr:
		if callee, ok := node.X.(*js.Var); ok {
			w.calls = append(w.calls, callee)
		}
	}
	w.parents = append(w.parents, node)
	return w
}

func (w *varReadWalker) Exit(node js.INode) {
	if _, ok := node.(*js.ReturnStmt); ok && w.directInList() {
		w.dead[len(w.dead)-1] = true
	}
	switch node.(type) {
	case *js.BlockStmt, *js.CaseClause:
		w.dead = w.dead[:len(w.dead)-1]
	}
	w.parents = w.parents[:len(w.parents)-1]
}

func (w *varReadWalker) isDead() bool {
	return len(w.dead) > 0 && w.dead[len(w.dead)-1]
}

func (w *varReadWalker) directInList() bool {
	if len(w.parents) < 2 || len(w.dead) == 0 {
		return false
	}
	switch w.parents[len(w.parents)-2].(type) {
	case *js.BlockStmt, *js.CaseClause:
		return true
	}
	return false
}

// memberRead reports a var used as the base of a member access or the callee.
// An optional access is safe on an undefined binding, so it is not a crash.
func (w *varReadWalker) memberRead(variable *js.Var) bool {
	if len(w.parents) == 0 {
		return false
	}
	switch parent := w.parents[len(w.parents)-1].(type) {
	case *js.DotExpr:
		if parent.Optional {
			return false
		}
		base, ok := parent.X.(*js.Var)
		return ok && base == variable
	case *js.IndexExpr:
		if parent.Optional {
			return false
		}
		base, ok := parent.X.(*js.Var)
		return ok && base == variable
	case *js.CallExpr:
		if parent.Optional {
			return false
		}
		callee, ok := parent.X.(*js.Var)
		return ok && callee == variable
	}
	return false
}

// journalCalls lists the literal keys the page opens with bd.journal("key").
func journalCalls(ast *js.AST) []string {
	visitor := &journalVisitor{caught: map[*js.BlockStmt]bool{}}
	js.Walk(visitor, ast)
	return visitor.keys
}

type journalVisitor struct {
	keys []string
	// caught marks the body of a try that has a catch, so a journal call in it
	// is a probe: the page handles the throw. A finally, a catch body, or a
	// callback registered inside the try is not covered by that catch.
	caught map[*js.BlockStmt]bool
	// depth counts the function bodies the walk is inside.
	depth int
	// protected holds the function depth of each entered try body with a
	// catch. A call is covered only when the innermost one is at the call's
	// depth: a function defined inside the body runs later, outside the catch.
	protected []int
}

func (v *journalVisitor) Enter(node js.INode) js.IVisitor {
	switch node := node.(type) {
	case *js.TryStmt:
		if node.Catch != nil {
			v.caught[node.Body] = true
		}
		return v
	case *js.FuncDecl, *js.ArrowFunc, *js.MethodDecl, *js.ClassDecl, *js.Field:
		v.depth++
		return v
	case *js.BlockStmt:
		if v.caught[node] {
			v.protected = append(v.protected, v.depth)
		}
		return v
	}
	call, ok := node.(*js.CallExpr)
	if !ok || len(call.Args.List) == 0 {
		return v
	}
	if len(v.protected) > 0 && v.protected[len(v.protected)-1] == v.depth {
		return v
	}
	dot, ok := call.X.(*js.DotExpr)
	if !ok {
		return v
	}
	base, ok := dot.X.(*js.Var)
	if !ok || string(base.Data) != "bd" || resolveVar(base).Decl != js.NoDecl {
		return v
	}
	if name, ok := dotName(dot.Y); !ok || name != "journal" {
		return v
	}
	literal, ok := call.Args.List[0].Value.(*js.LiteralExpr)
	if !ok || literal.TokenType != js.StringToken {
		return v
	}
	if key := scopeStringLiteral(literal.Data); key != "" {
		v.keys = append(v.keys, key)
	}
	return v
}

func (v *journalVisitor) Exit(node js.INode) {
	switch node := node.(type) {
	case *js.FuncDecl, *js.ArrowFunc, *js.MethodDecl, *js.ClassDecl, *js.Field:
		v.depth--
	case *js.BlockStmt:
		if v.caught[node] {
			v.protected = v.protected[:len(v.protected)-1]
		}
	}
}

// dotName reads a non-computed property name from a dot expression. The
// parser stores a property name as a value literal in one place and a pointer
// in another, so both shapes count.
func dotName(expr js.IExpr) (string, bool) {
	switch expr := expr.(type) {
	case *js.Var:
		return string(expr.Data), true
	case js.LiteralExpr:
		return literalName(expr)
	case *js.LiteralExpr:
		return literalName(*expr)
	}
	return "", false
}

func literalName(expr js.LiteralExpr) (string, bool) {
	if expr.TokenType == js.IdentifierToken {
		return string(expr.Data), true
	}
	return "", false
}

func scopeStringLiteral(data []byte) string {
	if value, err := strconv.Unquote(string(data)); err == nil {
		return value
	}
	return strings.Trim(string(data), `"'`)
}

func scopeHasKey(keys []string, name string) bool {
	for _, key := range keys {
		if key == name {
			return true
		}
	}
	return false
}

// journalSchemaKeys is the set a page declares, in a stable order for the cache
// key.
func journalSchemaKeys(raw string) []string {
	schema := ParseJournalSchema(raw)
	keys := make([]string, 0, len(schema))
	for name := range schema {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	return keys
}

// scopeLine places a finding in the html. The token index gives the line; a
// name it cannot place, or a line past the page, falls back to the first line
// of the script block that holds it.
func scopeLine(unit *scopeUnit, finding ScopeFinding) int {
	var place scopePlace
	var ok bool
	switch finding.Rule {
	case scopeNoUndef:
		place, ok = unit.index.reads[finding.Name]
	case scopeStartupTDZ, scopeStartupVar:
		place, ok = unit.index.tdz(finding.Name, finding.via)
	case scopeJournalKey:
		place, ok = unit.index.strings[finding.Name]
	case scopeTimeText:
		place, ok = unit.index.members[finding.Name]
		if !ok {
			place, ok = unit.index.reads[finding.Name]
		}
	}
	if !ok {
		return unit.firstLine
	}
	if place.line == 0 {
		return place.start
	}
	return place.line
}

// spanStart is the first html line of the classic block that holds local.
func (u *scopeUnit) spanStart(local int) int {
	line := u.firstLine
	for _, span := range u.spans {
		if span.line <= local {
			line = span.html
		}
	}
	return line
}

func (u *scopeUnit) htmlLine(local int) int {
	line := u.firstLine
	for _, span := range u.spans {
		if span.line <= local {
			line = span.html + local - span.line
		}
	}
	return line
}

// scopePlace is where the token pass puts a name: line is its html line, or 0
// when the mapped line is outside the page, and start is the first line of the
// script block that holds it.
type scopePlace struct {
	line  int
	start int
}

type scopeToken struct {
	tt   js.TokenType
	text string
	line int
}

// scopeIndex is the token pass's answer for one program, keyed by name: the html
// line each read, call and string literal sits on. Placing a finding is then one
// lookup instead of a scan of page text that may hold the whole script.
type scopeIndex struct {
	reads   map[string]scopePlace
	calls   map[string]scopePlace
	strings map[string]scopePlace
	members map[string]scopePlace
}

// tdz places a startup TDZ finding: the call when the read came through one,
// else the read itself.
func (i *scopeIndex) tdz(name, via string) (scopePlace, bool) {
	if via != "" {
		if place, ok := i.calls[via]; ok {
			return place, true
		}
	}
	place, ok := i.reads[name]
	return place, ok
}

// indexTokens walks the tokens once and places every name. Only the significant
// token before and after a name matters: a dot before it makes it a property, an
// open paren after it makes it a call, and a function keyword before that a
// declaration.
func (u *scopeUnit) indexTokens(pageLines int) *scopeIndex {
	tokens := lexScopeSource(u.source)
	index := &scopeIndex{
		reads:   map[string]scopePlace{},
		calls:   map[string]scopePlace{},
		strings: map[string]scopePlace{},
		members: map[string]scopePlace{},
	}
	significant := make([]int, 0, len(tokens))
	for i, token := range tokens {
		switch token.tt {
		case js.WhitespaceToken, js.LineTerminatorToken,
			js.CommentToken, js.CommentLineTerminatorToken:
			continue
		}
		significant = append(significant, i)
	}
	for k, i := range significant {
		token := tokens[i]
		switch token.tt {
		case js.IdentifierToken:
			if k > 0 && scopeDotToken(tokens[significant[k-1]].tt) {
				index.first(index.members, token.text,
					u.place(token.line, pageLines))
				continue
			}
			place := u.place(token.line, pageLines)
			index.first(index.reads, token.text, place)
			if k+1 < len(significant) &&
				tokens[significant[k+1]].tt == js.OpenParenToken &&
				!scopeDeclaredAt(tokens, significant, k-1) {
				index.first(index.calls, token.text, place)
			}
		case js.StringToken:
			index.first(index.strings, scopeStringLiteral([]byte(token.text)),
				u.place(token.line, pageLines))
		}
	}
	return index
}

// place maps a source line to the html. A line outside the page keeps only the
// block start.
func (u *scopeUnit) place(local, pageLines int) scopePlace {
	place := scopePlace{line: u.htmlLine(local), start: u.spanStart(local)}
	if place.line < 1 || place.line > pageLines {
		place.line = 0
	}
	return place
}

// first keeps the place of the first occurrence of a name.
func (i *scopeIndex) first(places map[string]scopePlace, name string, place scopePlace) {
	if _, ok := places[name]; !ok {
		places[name] = place
	}
}

func scopeDotToken(tt js.TokenType) bool {
	return tt == js.DotToken || tt == js.OptChainToken
}

// scopeDeclaredAt reports a name the function keyword introduces, at the
// significant token before the name: the declaration, not a call.
func scopeDeclaredAt(tokens []scopeToken, significant []int, prev int) bool {
	if prev < 0 {
		return false
	}
	switch tokens[significant[prev]].tt {
	case js.FunctionToken:
		return true
	case js.MulToken:
		return prev > 0 && tokens[significant[prev-1]].tt == js.FunctionToken
	}
	return false
}

// lexScopeSource tokenizes one program and keeps every token's start line. A
// slash is rescanned as a regular expression only where an expression may
// start, so a division never swallows the rest of the file.
func lexScopeSource(source string) []scopeToken {
	lexer := js.NewLexer(parse.NewInputString(source))
	line := 1
	prev := js.ErrorToken
	var tokens []scopeToken
	for {
		tt, text := lexer.Next()
		if tt == js.ErrorToken {
			return tokens
		}
		if (tt == js.DivToken || tt == js.DivEqToken) && scopeRegexPosition(prev) {
			tt, text = lexer.RegExp()
			if tt == js.ErrorToken {
				return tokens
			}
		}
		tokens = append(tokens, scopeToken{tt: tt, text: string(text), line: line})
		line += strings.Count(string(text), "\n")
		switch tt {
		case js.WhitespaceToken, js.LineTerminatorToken,
			js.CommentToken, js.CommentLineTerminatorToken:
		default:
			prev = tt
		}
	}
}

// scopeRegexPosition reports whether a slash after prev starts a regular
// expression. Ambiguous closers stay on the division side: a wrong division
// costs a line, a wrong regular expression can run past the next line.
func scopeRegexPosition(prev js.TokenType) bool {
	switch prev {
	case js.IdentifierToken, js.PrivateIdentifierToken, js.NumericToken,
		js.StringToken, js.TemplateToken, js.TemplateEndToken, js.RegExpToken,
		js.CloseParenToken, js.CloseBracketToken, js.CloseBraceToken,
		js.IncrToken, js.DecrToken, js.TrueToken, js.FalseToken,
		js.NullToken, js.ThisToken, js.SuperToken:
		return false
	}
	return true
}

var (
	scopeSlot    = make(chan struct{}, 1)
	scopeCacheMu sync.Mutex
	scopeCache   = map[[32]byte]scopeRun{}
)

func scopeCacheKey(page string, keys []string) [32]byte {
	hash := sha256.New()
	hash.Write([]byte(page))
	hash.Write([]byte{0})
	for _, key := range keys {
		hash.Write([]byte(key))
		hash.Write([]byte{0})
	}
	var sum [32]byte
	copy(sum[:], hash.Sum(nil))
	return sum
}

func scopeCacheGet(key [32]byte) (scopeRun, bool) {
	scopeCacheMu.Lock()
	defer scopeCacheMu.Unlock()
	run, ok := scopeCache[key]
	return run, ok
}

func scopeCachePut(key [32]byte, run scopeRun) {
	scopeCacheMu.Lock()
	defer scopeCacheMu.Unlock()
	if len(scopeCache) >= scopeCacheSize {
		clear(scopeCache)
	}
	scopeCache[key] = run
}

// browserGlobals are the names a browser provides, curated from the globals
// npm package (browser and builtin sets, v17.15.0), plus the shell's bd and
// Datastar.
var browserGlobals = scopeNameSet(`
	 AbortController AbortSignal AggregateError AnalyserNode AnimationEvent Array ArrayBuffer
	Atomics Audio AudioBuffer AudioContext AudioNode BigInt BigInt64Array BigUint64Array
	BiquadFilterNode Blob Boolean BroadcastChannel CanvasGradient CanvasPattern
	CanvasRenderingContext2D ChannelMergerNode ChannelSplitterNode Clipboard ClipboardEvent
	CloseEvent CompositionEvent CompressionStream ConvolverNode CustomElementRegistry
	CustomEvent DOMException DOMMatrix DOMParser DOMPoint DOMRect DOMRectReadOnly DOMStringMap
	DOMTokenList DataTransfer DataTransferItem DataView Datastar Date DecompressionStream
	DelayNode Document DocumentFragment DragEvent DynamicsCompressorNode Element Error
	ErrorEvent EvalError Event EventSource EventTarget File FileReader FinalizationRegistry
	Float32Array Float64Array FocusEvent FormData FormDataEvent Function GainNode Geolocation
	GeolocationPosition HTMLAnchorElement HTMLAudioElement HTMLButtonElement HTMLCanvasElement
	HTMLDivElement HTMLElement HTMLImageElement HTMLInputElement HTMLSpanElement
	HTMLVideoElement HashChangeEvent Headers Image ImageBitmap ImageBitmapRenderingContext
	ImageData Infinity InputEvent Int16Array Int32Array Int8Array IntersectionObserver Intl
	Iterator JSON KeyboardEvent Map Math MediaRecorder MediaStream MediaStreamTrack
	MessageChannel MessageEvent MouseEvent MutationObserver NaN NamedNodeMap Node NodeFilter
	NodeList Notification Number Object OfflineAudioContext OffscreenCanvas Option
	OscillatorNode PageTransitionEvent PannerNode Path2D PeriodicWave PointerEvent
	PopStateEvent ProgressEvent Promise PromiseRejectionEvent Proxy RTCDataChannel
	RTCPeerConnection RTCPeerConnectionIceEvent RTCSessionDescription Range RangeError
	ReadableStream ReadableStreamDefaultController ReadableStreamDefaultReader ReferenceError
	Reflect RegExp Request ResizeObserver Response Selection Set ShadowRoot SharedArrayBuffer
	SharedWorker SpeechRecognition SpeechSynthesisUtterance StaticRange StorageEvent String
	SubmitEvent Symbol SyntaxError Text TextDecoder TextEncoder TextMetrics Touch TouchEvent
	TouchList TransformStream TransitionEvent TreeWalker TypeError UIEvent URIError URL
	URLSearchParams Uint16Array Uint32Array Uint8Array Uint8ClampedArray ValidityState
	WaveShaperNode WeakMap WeakRef WeakSet WebAssembly WebGL2RenderingContext WebGLActiveInfo
	WebGLBuffer WebGLFramebuffer WebGLProgram WebGLRenderbuffer WebGLRenderingContext
	WebGLShader WebGLShaderPrecisionFormat WebGLTexture WebGLUniformLocation
	WebGLVertexArrayObject WebSocket WheelEvent Worker WritableStream
	WritableStreamDefaultWriter XMLDocument XMLHttpRequest XMLSerializer XPathEvaluator
	XPathExpression XPathResult XSLTProcessor addEventListener alert arguments atob bd blur
	btoa caches cancelAnimationFrame cancelIdleCallback clearInterval clearTimeout
	clientInformation close closed confirm console cookieStore createImageBitmap credentialless
	crossOriginIsolated crypto customElements decodeURI decodeURIComponent devicePixelRatio
	dispatchEvent document encodeURI encodeURIComponent escape eval event external fence fetch
	fetchLater find focus frames getComputedStyle getScreenDetails getSelection globalThis
	history indexedDB innerHeight innerWidth isFinite isNaN isSecureContext launchQueue length
	localStorage location locationbar matchMedia menubar moveBy moveTo name navigation
	navigator open opener origin outerHeight outerWidth pageXOffset pageYOffset parent
	parseFloat parseInt performance personalbar postMessage print prompt queryLocalFonts
	queueMicrotask removeEventListener reportError requestAnimationFrame requestIdleCallback
	resizeBy resizeTo scheduler screen screenLeft screenTop screenX screenY scroll scrollBy
	scrollTo scrollX scrollY scrollbars self sessionStorage setInterval setTimeout
	sharedStorage showDirectoryPicker showOpenFilePicker showSaveFilePicker speechSynthesis
	status statusbar stop structuredClone toolbar top trustedTypes undefined unescape
	visualViewport webkitAudioContext window
`)

// scopeNameSet turns a space-separated list into a lookup set.
func scopeNameSet(names string) map[string]bool {
	set := make(map[string]bool)
	for _, name := range strings.Fields(names) {
		set[name] = true
	}
	return set
}

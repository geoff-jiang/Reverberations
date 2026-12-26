package trace

import (
	"cmp"
	"go/ast"
	"go/token"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// Seed names a function to trace callers of. Package is the package path
// (external test packages end in _test); Receiver is "T", "*T" or "".
type Seed struct{ Package, Receiver, Name string }

// Result is what the walk found.
type Result struct {
	// Affected lists every function that reaches a seed, each with its shortest
	// path (ties broken by package, receiver, name, file, line). Seeds are not listed.
	Affected []plan.Affected
	// ImportedBy maps each module package to the module packages whose imports,
	// test imports included, reach it (itself included).
	ImportedBy map[string][]string
	// Gaps are problems that may have hidden callers.
	Gaps []plan.Gap
	// Notes name the functions on the way to a change that code outside the
	// module calls. They are too common to be gaps (see outsideNotes).
	Notes []plan.Gap
	// BaseImportedBy is ImportedBy for the base version; nil unless it was traced.
	BaseImportedBy map[string][]string
	// Gone lists tests of the base version, removed or reaching removed code,
	// that go test does not run at head. They are never recommended.
	Gone []plan.Function
	// Broader lists the test directories whose imports reach a seed's package or
	// a mark; Package, Chain and Reason are set.
	Broader []plan.BroaderPackage
	// Files are the Go files and go.mod files of the head version that were read
	// from directories people edit, so not from the standard library or the module
	// cache. It is nil when something could not be loaded: what is wrong then,
	// such as a module that is not downloaded, need not be in a file.
	Files []string
}

// Removed is what the change removed, to be traced in the base version of the module.
type Removed struct {
	Dir, Root string   // the module directory and the repository root of the base version
	Env       []string // environment entries for its go commands
	Seeds     []Seed   // removed functions and methods
	Decls     []Decl   // removed constants, variables, types, fields and interface methods
}

// baseSide prefixes the gaps that come from loading the base version.
const baseSide = "base version: "

// Run loads the module in dir (module path modPath, inside the repository at
// root) and walks callers of seeds backwards through functions of that module.
// Callers are found at any distance; each function is visited once, so cycles end.
// goEnv is added to the environment of every go command, see analyze.goEnv.
// decls are changed constants, variables, types, fields and interface methods:
// the functions that refer to them are traced like seeds, and a declaration
// nothing refers to becomes a mark with the reason.
// removed, when not nil, is traced the same way in the base version, after the
// head version has been released from memory; only tests that are still run at
// head are kept.
func Run(dir, root, modPath string, goEnv []string, seeds []Seed, decls []Decl, marks []Mark, removed *Removed) *Result {
	l, gaps := load(dir, root, modPath, goEnv, "")
	res := &Result{Gaps: gaps}
	if l == nil {
		return res
	}
	if len(gaps) == 0 {
		res.Files = l.localFiles()
	}
	res.ImportedBy = l.importedBy
	tests := testKinds(l.pkgs, l.inModule)
	var best chains
	var perRoot map[string]chains
	if len(decls) > 0 {
		var unref []Decl
		best, perRoot, unref = buildRefs(l).reach(decls, relFile(realPath(root)))
		for _, d := range unref {
			marks = append(marks, Mark{Package: d.Package, Why: "has a changed " + d.Kind + " " + d.Name + " that no function in the module refers to (or that is not in the loaded program), so no test could be traced to it"})
		}
	}
	if len(seeds) > 0 || len(best) > 0 { // otherwise only marks: nothing to trace, the imports are enough
		marks = append(marks, traceHead(l, root, seeds, best, perRoot, tests, res)...)
	}
	if removed != nil {
		l.pkgs = nil // the broader tier needs only the import graph
		runtime.GC()
		marks = append(marks, removed.trace(modPath, root, tests, res)...)
	}
	res.Broader = l.broader(modPath, marks)
	return res
}

// traceHead walks callers of the changed functions in the loaded head version.
// It returns the marks for packages whose initializers reach a change.
func traceHead(l *loaded, root string, seeds []Seed, best chains, perRoot map[string]chains, tests map[testKey]testDecl, res *Result) []Mark {
	w, all := newWalker(l, root, tests)
	var initPkgs []string
	res.Affected, initPkgs = w.walk(all, seeds, best)
	w.preferImported(all, seeds, perRoot, res.Affected)
	w.changedTests(all, seeds, res)
	res.Notes = append(res.Notes, w.outsideNotes("")...)
	var marks []Mark
	for _, p := range initPkgs {
		marks = append(marks, Mark{Package: p, Why: "has a package-level variable initializer that reaches a changed function"})
	}
	return marks
}

// trace finds, in the base version, the tests that reach the removed code, and
// keeps those that go test still runs at head: same package, same name, found
// by the loader under the build configuration, and not already found at head.
// A kept test carries its path in the base version, every frame marked Base.
// headTests are the tests of the head version.
func (r *Removed) trace(modPath, headRoot string, headTests map[testKey]testDecl, res *Result) []Mark {
	l, gaps := load(r.Dir, r.Root, modPath, r.Env, baseSide)
	res.Gaps = append(res.Gaps, gaps...)
	if len(gaps) > 0 {
		res.Files = nil
	}
	if l == nil {
		return nil
	}
	res.BaseImportedBy = l.importedBy
	var marks []Mark
	var best chains
	if len(r.Decls) > 0 {
		var unref []Decl
		best, _, unref = buildRefs(l).reach(r.Decls, relFile(realPath(r.Root)))
		for _, d := range unref {
			marks = append(marks, Mark{Package: d.Package, Why: "had a removed " + d.Kind + " " + d.Name + " that no function in the module referred to (or that is not in the loaded program), so no test could be traced to it"})
		}
	}
	tests := testKinds(l.pkgs, l.inModule)
	baseRel, headRel := relFile(realPath(r.Root)), relFile(realPath(headRoot))
	gone := map[testKey]plan.Function{}
	for _, s := range r.Seeds { // a removed test is never recommended, and is worth saying so
		k := testKey{s.Package, s.Name}
		if d := tests[k]; s.Receiver == "" && d.kind == runs && headTests[k].kind != runs {
			gone[k] = plan.Function{Package: s.Package, Name: s.Name, File: baseRel(d.file), Line: d.line, Base: true}
		}
	}
	if len(r.Seeds) > 0 || len(best) > 0 {
		w, all := newWalker(l, r.Root, tests)
		w.seen = map[Seed]bool{}
		found, initPkgs := w.walk(all, r.Seeds, best)
		res.Notes = append(res.Notes, w.outsideNotes(baseSide)...)
		for _, s := range r.Seeds {
			if !w.seen[s] {
				res.Gaps = append(res.Gaps, plan.Gap{File: s.Package, Reason: baseSide + "the removed function " + s.Name + " was not found in the loaded program, so the tests that reached it were not traced"})
			}
		}
		for _, p := range initPkgs {
			marks = append(marks, Mark{Package: p, Why: "had a package-level variable initializer that reached removed code"})
		}
		atHead := map[testKey]bool{}
		for _, a := range res.Affected {
			if a.IsTest {
				atHead[testKey{a.Package, a.Name}] = true
			}
		}
		for _, a := range found {
			k := testKey{a.Package, a.Name}
			if !a.IsTest {
				continue // shortcut: only the tests a base path leads to are listed, not the other functions on it; list them when a reader needs them
			}
			path := a.Path
			for i := range path {
				path[i].Base = true
			}
			if d := headTests[k]; d.kind != runs {
				f := a.Function
				f.Base = true
				gone[k] = f
			} else if !atHead[k] {
				res.Affected = append(res.Affected, plan.Affected{
					Function: plan.Function{Package: k.pkg, Name: k.name, File: headRel(d.file), Line: d.line}, IsTest: true, Path: path})
			}
		}
	}
	for _, f := range gone {
		res.Gone = append(res.Gone, f)
	}
	return marks
}

// newWalker builds the SSA program, the VTA call graph and the walker of the
// loaded module at repository root root, and returns it with every function.
func newWalker(l *loaded, root string, tests map[testKey]testDecl) (*walker, map[*ssa.Function]bool) {
	prog := protoSSA(l.pkgs)
	prog.Build()
	all := ssautil.AllFunctions(prog)
	lap("ssa")
	return &walker{prog: prog, g: callGraph(prog, all), l: l, root: realPath(root), fns: map[*ssa.Function]plan.Function{}, tests: tests,
		outside: map[plan.Function]map[string]bool{}}, all
}

func callGraph(prog *ssa.Program, all map[*ssa.Function]bool) *callgraph.Graph {
	defer lap("call graph")
	return protoGraph(prog, all)
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

type walker struct {
	prog  *ssa.Program
	g     *callgraph.Graph
	l     *loaded
	root  string
	fns   map[*ssa.Function]plan.Function // memo: sorting asks for these many times
	tests map[testKey]testDecl
	seen  map[Seed]bool          // when not nil, the seeds found in the program
	vals  map[*ssa.Function]bool // memo of valueTaken
	// outside: functions on the way to a change that code outside the module
	// calls, each with the packages that call it. The walk stops at such a call.
	outside map[plan.Function]map[string]bool
}

// canon is the declared function a node belongs to: closures map to their
// outermost enclosing function and generic instances to their origin. A
// function literal in a package-level declaration has no declared function
// around it, only the compiler's package initializer, so it is its own
// function (see describe).
func canon(f *ssa.Function) *ssa.Function {
	for f.Parent() != nil && f.Parent().Synthetic != initializer {
		f = f.Parent()
	}
	if o := f.Origin(); o != nil {
		f = o
	}
	return f
}

// initializer is the Synthetic of the function that runs a package's
// package-level declarations.
const initializer = "package initializer"

// hidden functions are compiler-generated (wrappers, thunks, package initializers).
func hidden(c *ssa.Function) bool {
	return c.Synthetic != "" || c.Pkg == nil || !c.Pos().IsValid()
}

func (w *walker) fn(c *ssa.Function) plan.Function {
	f, ok := w.fns[c]
	if !ok {
		f = w.describe(c)
		w.fns[c] = f
	}
	return f
}

func (w *walker) describe(c *ssa.Function) plan.Function {
	pos := w.prog.Fset.PositionFor(c.Pos(), false)
	name := c.Name()
	if strings.HasPrefix(name, "init#") {
		name = "init"
	}
	if c.Parent() != nil { // a literal in a package-level declaration is named after it
		name = w.declaredName(c, name)
	}
	recv := recvOf(c.Signature)
	return plan.Function{Package: basePath(c.Pkg.Pkg.Path()), Receiver: recv, Name: name, File: relFile(w.root)(pos.Filename), Line: pos.Line}
}

// declaredName is the name of the package-level variable whose initializer
// holds the function literal c, or fallback when the source does not say.
func (w *walker) declaredName(c *ssa.Function, fallback string) string {
	pos := c.Pos()
	for _, p := range w.l.pkgs {
		for _, f := range p.Syntax {
			if f.FileStart > pos || pos >= f.FileEnd {
				continue
			}
			for _, d := range f.Decls {
				g, ok := d.(*ast.GenDecl)
				if !ok || g.Tok != token.VAR || g.Pos() > pos || pos >= g.End() {
					continue
				}
				for _, s := range g.Specs {
					vs := s.(*ast.ValueSpec)
					if vs.Pos() > pos || pos >= vs.End() {
						continue
					}
					for i, v := range vs.Values {
						if v.Pos() <= pos && pos < v.End() && len(vs.Values) == len(vs.Names) {
							return vs.Names[i].Name
						}
					}
					return vs.Names[0].Name // var a, b = f(): the first name stands for the group
				}
			}
			return fallback
		}
	}
	return fallback
}

func less(a, b plan.Function) bool {
	switch {
	case a.Package != b.Package:
		return a.Package < b.Package
	case a.Receiver != b.Receiver:
		return a.Receiver < b.Receiver
	case a.Name != b.Name:
		return a.Name < b.Name
	case a.File != b.File:
		return a.File < b.File
	}
	return a.Line < b.Line
}

// walkable reports whether paths may run through f: module code, or the
// compiler's own wrappers around it. Standard library callers are excluded.
func (w *walker) walkable(f *ssa.Function) bool {
	c := canon(f)
	if c.Pkg == nil {
		return c.Synthetic != ""
	}
	return w.l.inModule[basePath(c.Pkg.Pkg.Path())]
}

func (w *walker) callers(n *ssa.Function) []*ssa.Function {
	// Code in a test runs only when that test does. Without this, shared code that
	// calls back into one test's closure would link every other test through it.
	if c := canon(n); !hidden(c) && w.kind(w.fn(c)) != notTest {
		if n.Parent() != nil {
			return []*ssa.Function{n.Parent()}
		}
		return nil
	}
	var out []*ssa.Function
	if cn := w.g.Nodes[n]; cn != nil {
		for _, e := range cn.In {
			if e.Caller != nil && e.Caller.Func != nil {
				out = append(out, e.Caller.Func)
			}
		}
	}
	if n.Parent() != nil { // code in a closure belongs to its enclosing function
		out = append(out, n.Parent())
	}
	return out
}

// calledFromOutside records that c, which is not module code, calls n, a node on
// the way to a change. The call is real but the walk cannot go through it, so
// tests behind it are missed: the plan says so in a note. Two kinds of call are
// left out. A closure is followed through its enclosing function, so nothing is
// lost. The testing package and the generated test main call tests, benchmarks
// and TestMain, which run only when go test selects them.
func (w *walker) calledFromOutside(n, c *ssa.Function, toward map[*ssa.Function]*ssa.Function) {
	if n.Parent() != nil {
		return
	}
	from := "an unnamed package"
	if p := canon(c).Pkg; p != nil {
		from = basePath(p.Pkg.Path())
		if from == "testing" || p.Pkg.Name() == "main" && strings.HasSuffix(from, ".test") {
			return
		}
	}
	w.noteOutside(n, from, toward)
}

// noteOutside files from under the declared function n stands for: n may be a
// compiler wrapper (a bound method, a thunk), and toward leads to what it wraps.
func (w *walker) noteOutside(n *ssa.Function, from string, toward map[*ssa.Function]*ssa.Function) {
	for ; n != nil; n = toward[n] {
		if d := canon(n); !hidden(d) {
			f := w.fn(d)
			if w.outside[f] == nil {
				w.outside[f] = map[string]bool{}
			}
			w.outside[f][from] = true
			return
		}
	}
}

func (w *walker) taken(all map[*ssa.Function]bool) map[*ssa.Function]bool {
	if w.vals == nil {
		w.vals = w.valueTaken(all)
	}
	return w.vals
}

// valueTaken returns the functions that module code uses as a value: passed,
// stored or converted rather than called. For a method value that is the
// compiler's wrapper around the method.
//
// shortcut: a taken function raises a note only when the call graph has no call
// of it at all. One that is also called directly somewhere is not reported,
// though the use of its value may still be a call the graph cannot see. Check
// each use of the value when that matters.
func (w *walker) valueTaken(all map[*ssa.Function]bool) map[*ssa.Function]bool {
	taken := map[*ssa.Function]bool{}
	var ops []*ssa.Value
	for f := range all {
		if !w.walkable(f) {
			continue
		}
		for _, b := range f.Blocks {
			for _, in := range b.Instrs {
				var callee ssa.Value // the function a static call names is called, not taken
				if c, ok := in.(ssa.CallInstruction); ok && !c.Common().IsInvoke() {
					callee = c.Common().Value
				}
				ops = in.Operands(ops[:0])
				for _, op := range ops {
					if fn, ok := (*op).(*ssa.Function); ok && fn != callee && fn.Parent() == nil {
						taken[fn] = true
					}
				}
			}
		}
	}
	return taken
}

// outsideNotes turns the recorded functions into notes. side is the prefix of
// the reasons ("" or baseSide). A function recorded under "" is one whose value
// is taken while no call of it was found; the others name the calling packages.
// They are notes, not gaps: on the evaluated repositories about half of the
// plans have one and few of those miss a test (eval/results/REPORT.md).
func (w *walker) outsideNotes(side string) []plan.Gap {
	var gaps []plan.Gap
	for f, from := range w.outside {
		how := "is used as a value (passed, stored or converted) and no call of that value was found, so it is probably called by code outside the module"
		if pkgs := slices.DeleteFunc(slices.Sorted(maps.Keys(from)), func(p string) bool { return p == "" }); len(pkgs) > 0 {
			if len(pkgs) > 3 { // enough to see what kind of code calls it
				pkgs = append(pkgs[:3], "and others")
			}
			how = "is called by code outside the module (" + strings.Join(pkgs, ", ") + ")"
		}
		gaps = append(gaps, plan.Gap{File: f.File, Line: f.Line, Kind: plan.KindOutsideCaller,
			Reason: side + f.Qualified() + " reaches the change and " + how +
				"; such calls are not followed, so tests that reach it only that way are not targeted. The broader tier covers them"})
	}
	return gaps
}

// preferImported re-walks from one changed package at a time for tests whose
// shortest path ends in a package they do not import: a longer path may reach
// another changed package that they do import, and that one connects them.
func (w *walker) preferImported(all map[*ssa.Function]bool, seeds []Seed, perRoot map[string]chains, affected []plan.Affected) {
	imported := func(a plan.Affected) bool {
		return slices.Contains(w.l.importedBy[a.Path[len(a.Path)-1].Package], a.Package)
	}
	todo := map[plan.Function]*plan.Affected{}
	for i := range affected {
		if a := &affected[i]; a.IsTest && !imported(*a) {
			todo[a.Function] = a
		}
	}
	byPkg := map[string][]Seed{}
	for _, s := range seeds {
		byPkg[s.Package] = append(byPkg[s.Package], s)
	}
	pkgs := map[string]bool{}
	for k := range byPkg {
		pkgs[k] = true
	}
	for k := range perRoot {
		pkgs[k] = true
	}
	if len(todo) == 0 || len(pkgs) < 2 {
		return
	}
	best := map[plan.Function][]plan.Function{}
	for _, pkg := range slices.Sorted(maps.Keys(pkgs)) {
		found, _ := w.walk(all, byPkg[pkg], perRoot[pkg])
		for _, a := range found {
			if old, ok := best[a.Function]; todo[a.Function] != nil && imported(a) && (!ok || len(a.Path) < len(old)) {
				best[a.Function] = a.Path
			}
		}
	}
	for f, path := range best {
		todo[f].Path = path
	}
}

// ranker orders the nodes of one breadth-first level at a time, so that the
// result never depends on map or pointer order. A node's key is not unique (a
// function, its closures and its generic instances share one, and so do the
// variants of a package built for tests), so no order of single keys is enough.
// Nodes are ranked by the rank of the next node toward a seed, then by their own
// key. Nodes that tie have the same keys all the way to a seed, hence print the
// same path, and it does not matter which of them is taken first.
//
// shortcut: shortest counts call-graph nodes, so a call through a closure counts
// one more than the printed path shows, and a tie between nodes can print more
// frames than the other choice would. Count printed frames when that matters.
type ranker struct {
	w      *walker
	toward map[*ssa.Function]*ssa.Function
	rank   map[*ssa.Function]int // shared by ties, increasing from level to level
	last   int
}

// order sorts one level, whose next nodes are already ranked, and ranks it.
func (r *ranker) order(level []*ssa.Function) {
	// Every key is made first: describing a function resolves symlinks, which
	// a comparator must not do (it runs many times, and the file system may change).
	type key struct {
		next   int // 0 for the nodes the walk starts from
		hidden bool
		name   string
		fn     plan.Function
	}
	keys := make(map[*ssa.Function]key, len(level))
	for _, f := range level {
		k := key{next: r.rank[r.toward[f]]}
		if c := canon(f); hidden(c) {
			k.hidden, k.name = true, c.String()
		} else {
			k.fn = r.w.fn(c)
		}
		keys[f] = k
	}
	compare := func(x, y *ssa.Function) int {
		a, b := keys[x], keys[y]
		switch {
		case a.next != b.next:
			return cmp.Compare(a.next, b.next)
		case a.hidden != b.hidden:
			if a.hidden {
				return 1
			}
			return -1
		case a.hidden:
			return strings.Compare(a.name, b.name)
		case less(a.fn, b.fn):
			return -1
		case less(b.fn, a.fn):
			return 1
		}
		return 0
	}
	slices.SortFunc(level, compare)
	for i, f := range level {
		if i == 0 || compare(level[i-1], f) != 0 {
			r.last++
		}
		r.rank[f] = r.last
	}
}

// walk traces callers of seeds (changed functions) and of refs: functions that
// refer to a changed declaration, which are affected themselves and carry the
// declaration frames to append to their path.
func (w *walker) walk(all map[*ssa.Function]bool, seeds []Seed, refs chains) ([]plan.Affected, []string) {
	isSeed := map[Seed]bool{}
	for _, s := range seeds {
		isSeed[s] = true
	}
	seedOf := func(f *ssa.Function) bool {
		c := canon(f)
		if hidden(c) {
			return false
		}
		d := w.fn(c)
		k := Seed{d.Package, d.Receiver, d.Name}
		if isSeed[k] && w.seen != nil {
			w.seen[k] = true
		}
		return isSeed[k]
	}
	refOf := func(f *ssa.Function) ([]plan.Function, bool) {
		c := canon(f)
		if hidden(c) || seedOf(c) {
			return nil, false
		}
		d := w.fn(c)
		ch, ok := refs[Seed{d.Package, d.Receiver, d.Name}]
		return ch, ok
	}
	var level []*ssa.Function
	var found []*ssa.Function
	for f := range all {
		if _, ok := refOf(f); ok || seedOf(f) {
			level = append(level, f)
		}
	}
	toward := map[*ssa.Function]*ssa.Function{} // next node on the way to a seed
	r := ranker{w: w, toward: toward, rank: map[*ssa.Function]int{}}
	r.order(level)
	for _, f := range level {
		if _, ok := refOf(f); ok {
			found = append(found, f) // refers to the change itself: affected, not only a path
		}
	}
	visited := map[*ssa.Function]bool{}
	for _, f := range level {
		visited[f] = true
	}
	taken := w.taken(all)
	for len(level) > 0 {
		var next []*ssa.Function
		for _, n := range level {
			if canon(n).Synthetic == initializer {
				continue // its callers are only the initializers of importing packages
			}
			// level is in rank order, so the first n to reach c is its best next node
			callers := w.callers(n)
			if len(callers) == 0 && taken[n] {
				w.noteOutside(n, "", toward)
			}
			for _, c := range callers {
				if !w.walkable(c) {
					w.calledFromOutside(n, c, toward)
					continue
				}
				if visited[c] {
					continue
				}
				visited[c] = true
				toward[c] = n
				next = append(next, c)
			}
		}
		r.order(next)
		found = append(found, next...)
		level = next
	}
	var out []plan.Affected
	var inits []string
	done := map[plan.Function]bool{}
	for _, f := range found {
		c := canon(f)
		if c.Synthetic == initializer && c.Pkg != nil {
			inits = append(inits, basePath(c.Pkg.Pkg.Path()))
		}
		if hidden(c) || seedOf(c) {
			continue
		}
		head := w.fn(c)
		if done[head] {
			continue
		}
		done[head] = true
		var path []plan.Function
		end := f
		for n := f; n != nil; n = toward[n] {
			end = n
			if c := canon(n); !hidden(c) {
				if fr := w.fn(c); len(path) == 0 || path[len(path)-1] != fr {
					path = append(path, fr)
				}
			}
		}
		if ch, ok := refOf(end); ok {
			path = append(path, ch...)
		}
		out = append(out, plan.Affected{Function: head, IsTest: w.kind(head) == runs, Path: path})
	}
	heads, target := map[plan.Function][]*ssa.Function{}, map[*ssa.Function]bool{}
	if proto == "rta" {
		for f := range all {
			if c := canon(f); c == f && !hidden(c) && w.kind(w.fn(c)) == runs {
				heads[w.fn(c)] = append(heads[w.fn(c)], f)
			}
			if _, ok := refOf(f); ok || seedOf(f) {
				target[f] = true
			}
		}
	}
	out = keepReal(out, heads, target)
	sort.Strings(inits)
	return out, slices.Compact(inits)
}

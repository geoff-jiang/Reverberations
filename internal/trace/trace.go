package trace

import (
	"go/ast"
	"go/token"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"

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
	// Notes name the functions on the way to a change that start-up code hands
	// to code outside the module. They are no gaps (see outsideNotes).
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
	if len(decls) > 0 {
		var unref []Decl
		best, unref = buildRefs(l).reach(decls, relFile(realPath(root)))
		for _, d := range unref {
			marks = append(marks, Mark{Package: d.Package, Why: "has a changed " + d.Kind + " " + d.Name + " that no function in the module refers to (or that is not in the loaded program), so no test could be traced to it"})
		}
	}
	if len(seeds) > 0 || len(best) > 0 { // otherwise only marks: nothing to trace, the imports are enough
		marks = append(marks, traceHead(l, root, seeds, best, tests, res)...)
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
func traceHead(l *loaded, root string, seeds []Seed, best chains, tests map[testKey]testDecl, res *Result) []Mark {
	w := newWalker(l, root, tests)
	var initPkgs []string
	res.Affected, initPkgs = w.walk(seeds, best)
	w.changedTests(seeds, res)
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
		best, unref = buildRefs(l).reach(r.Decls, relFile(realPath(r.Root)))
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
		w := newWalker(l, r.Root, tests)
		w.seen = map[Seed]bool{}
		found, initPkgs := w.walk(r.Seeds, best)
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

// newWalker builds the SSA program, the graph and the walker of the loaded
// module at repository root root.
func newWalker(l *loaded, root string, tests map[testKey]testDecl) *walker {
	prog, own := buildSSA(l)
	w := &walker{prog: prog, l: l, rel: memo(relFile(realPath(root))), fns: map[*ssa.Function]plan.Function{}, tests: tests}
	w.files = map[*token.File]*ast.File{}
	for _, p := range own {
		for _, f := range p.Syntax {
			w.files[p.Fset.File(f.FileStart)] = f
		}
	}
	buildGraph(w, own)
	return w
}

// memo remembers the results of f, which resolves symlinks.
func memo(f func(string) string) func(string) string {
	known := map[string]string{}
	return func(s string) string {
		r, ok := known[s]
		if !ok {
			r = f(s)
			known[s] = r
		}
		return r
	}
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

type walker struct {
	prog  *ssa.Program
	g     *graph
	l     *loaded
	rel   func(string) string // names a file relative to the repository root
	files map[*token.File]*ast.File
	fns   map[*ssa.Function]plan.Function // memo of describe
	tests map[testKey]testDecl
	seen  map[Seed]bool     // when not nil, the seeds found in the program
	roots map[int32][]int32 // a test's owner number -> its own nodes
	mains map[string]int32  // test directory -> the owner number of its TestMain
	// handed: functions on the way to a change that start-up code hands to code
	// outside the module, each with the functions that do so.
	handed map[plan.Function]map[string]bool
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
	return plan.Function{Package: basePath(c.Pkg.Pkg.Path()), Receiver: recv, Name: name, File: w.rel(pos.Filename), Line: pos.Line}
}

// declaredName is the name of the package-level variable whose initializer
// holds the function literal c, or fallback when the source does not say.
func (w *walker) declaredName(c *ssa.Function, fallback string) string {
	pos := c.Pos()
	f := w.files[w.prog.Fset.File(pos)]
	if f == nil {
		return fallback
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

// outsideNotes turns the recorded functions into notes. side is the prefix of
// the reasons ("" or baseSide). A function that a test hands to a library is
// followed from that test. One that init functions hand over is not: the library
// may call it in any test of a program that has the package. They are notes, not
// gaps: the broader tier has those tests, and most changes behind such a function
// are found another way.
func (w *walker) outsideNotes(side string) []plan.Gap {
	var gaps []plan.Gap
	for f, by := range w.handed {
		from := slices.Sorted(maps.Keys(by))
		if len(from) > 3 { // enough to see where it happens
			from = append(from[:3], "and others")
		}
		gaps = append(gaps, plan.Gap{File: f.File, Line: f.Line, Kind: plan.KindOutsideCaller,
			Reason: side + f.Qualified() + " reaches the change and is given to code outside the module while a package starts (by " + strings.Join(from, ", ") +
				"); what that code does with it is not followed, so tests that reach it only that way are not targeted. The broader tier covers them"})
	}
	return gaps
}

// noteHanded records that start-up code from hands n, a node on the way to a
// change, to code outside the module. n may be a compiler wrapper (a bound
// method): toward leads to what it wraps.
func (w *walker) noteHanded(n, from int32, toward []int32) {
	for ; n >= 0; n = toward[n] {
		if d := &w.g.nodes[n]; !d.hidden && d.fn != nil {
			if w.handed == nil {
				w.handed = map[plan.Function]map[string]bool{}
			}
			if w.handed[d.frame] == nil {
				w.handed[d.frame] = map[string]bool{}
			}
			by := "the initial value of a variable"
			if f := &w.g.nodes[from]; !f.hidden {
				by = f.frame.Qualified()
			}
			w.handed[d.frame][by] = true
			return
		}
	}
}

// walk finds what reaches the seeds (changed functions) and the refs: functions
// that refer to a changed declaration, which are affected themselves and carry
// the declaration frames to append to their path. It walks backwards from the
// change over everything that may lead to it, and then looks from every test it
// met whether that test can really get there (see closure). It also returns the
// packages whose initializers reach the change.
func (w *walker) walk(seeds []Seed, refs chains) ([]plan.Affected, []string) {
	g := w.g
	isSeed := map[Seed]bool{}
	for _, s := range seeds {
		isSeed[s] = true
	}
	key := func(i int32) Seed {
		f := &g.nodes[i].frame
		return Seed{f.Package, f.Receiver, f.Name}
	}
	seedOf := func(i int32) bool { n := &g.nodes[i]; return n.fn != nil && !n.hidden && isSeed[key(i)] }
	refOf := func(i int32) []plan.Function {
		if n := &g.nodes[i]; n.fn == nil || n.hidden || seedOf(i) {
			return nil
		}
		return refs[key(i)]
	}
	// Breadth first. Both the queue and the callers of a node are in an order that
	// follows the printed names, so of several shortest ways the same one is
	// always taken.
	target := make([]bool, len(g.nodes))
	met := make([]bool, len(g.nodes))
	toward := make([]int32, len(g.nodes)) // next node on the way to the change
	var queue, found []int32
	for i := range int32(len(g.nodes)) {
		toward[i] = -1
		if seedOf(i) || refOf(i) != nil {
			target[i], met[i] = true, true
			queue = append(queue, i)
			if seedOf(i) {
				if w.seen != nil {
					w.seen[key(i)] = true
				}
			} else {
				found = append(found, i) // refers to the change itself: affected, not only a path
			}
		}
	}
	follow := func(k int, callers [][]int32, meet func(n, c int32)) {
		for ; k < len(queue); k++ {
			n := queue[k]
			if g.nodes[n].init {
				continue // its callers are only the initializers of importing packages
			}
			for _, c := range g.rev[n] {
				meet(n, c)
			}
			if callers != nil {
				for _, c := range callers[n] {
					meet(n, c)
				}
			}
		}
	}
	follow(0, nil, func(n, c int32) {
		if g.nodes[c].start && w.hands(c, n) {
			w.noteHanded(n, c, toward)
		}
		if !met[c] {
			met[c], toward[c] = true, n
			queue = append(queue, c)
			found = append(found, c)
		}
	})
	// A package that starts can change the variables of others, such as the
	// logger. That matters only in programs that have the package, so it is no
	// reason to list the functions that use them, but tests are looked at.
	var further []int32
	follow(0, g.filledBy, func(_, c int32) {
		if !met[c] {
			met[c] = true
			queue = append(queue, c)
			further = append(further, c)
		}
	})

	frames := func(nodes []int32) (path []plan.Function) {
		for _, i := range nodes {
			n := &g.nodes[i]
			if n.hidden {
				continue
			}
			if last := len(path) - 1; last >= 0 {
				if path[last] == n.frame {
					continue
				}
				if v := path[last]; v.Kind == "var" && n.fn != nil && n.frame.Package == v.Package && n.frame.Name == v.Name {
					path = path[:last] // a function literal carries the name of its variable
				}
			}
			path = append(path, n.frame)
		}
		return append(path, refOf(nodes[len(nodes)-1])...)
	}
	var out []plan.Affected
	var inits []string
	done := map[plan.Function]bool{}
	var tests []int32
	for _, i := range found {
		n := &g.nodes[i]
		if n.init {
			inits = append(inits, basePath(n.fn.Pkg.Pkg.Path()))
		}
		if n.hidden || n.fn == nil || seedOf(i) || done[n.frame] {
			continue
		}
		done[n.frame] = true
		if w.kind(n.frame) == runs {
			tests = append(tests, i)
			continue
		}
		var way []int32
		for j := i; j >= 0; j = toward[j] {
			way = append(way, j)
		}
		out = append(out, plan.Affected{Function: n.frame, Path: frames(way)})
	}
	linked := map[string]map[string]bool{} // test directory -> the module's packages in its test binary
	for p, by := range w.l.importedBy {
		for _, t := range by {
			d := testDir(t)
			if linked[d] == nil {
				linked[d] = map[string]bool{}
			}
			linked[d][p] = true
		}
	}
	for _, i := range further {
		if n := &g.nodes[i]; n.fn != nil && !n.hidden && !done[n.frame] && w.kind(n.frame) == runs {
			done[n.frame] = true
			tests = append(tests, i)
		}
	}
	paths := make([][]int32, len(tests))
	scratch := sync.Pool{New: func() any { return newClosure(g) }}
	each(len(tests), func(k int) {
		c := scratch.Get().(*closure)
		defer scratch.Put(c)
		n := &g.nodes[tests[k]]
		c.linked = linked[testDir(n.frame.Package)]
		from, main := w.roots[n.owner], w.mains[testDir(n.frame.Package)]
		if c.run(from, n.owner, main, target) {
			paths[k] = c.path(from, n.owner, main, target)
		}
	})
	for k, i := range tests {
		if paths[k] != nil {
			out = append(out, plan.Affected{Function: g.nodes[i].frame, IsTest: true, Path: frames(paths[k])})
		}
	}
	slices.Sort(inits)
	return out, slices.Compact(inits)
}

// hands reports whether c gives n to code outside the module: as a function, or
// as a method of a value that an interface outside the module has.
func (w *walker) hands(c, n int32) bool {
	d := &w.g.nodes[c]
	if _, ok := slices.BinarySearch(d.given, n); ok {
		return true
	}
	if !d.hidden && !isInitFunc(d.fn) {
		return false // too common elsewhere: every value that is printed
	}
	return slices.ContainsFunc(d.shown, func(t int32) bool { return slices.Contains(w.g.types[t].ext, n) })
}

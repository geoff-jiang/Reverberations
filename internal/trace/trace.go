package trace

import (
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/callgraph/cha"
	"golang.org/x/tools/go/callgraph/vta"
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
	// Broader lists the test directories whose imports reach a seed's package or
	// a mark; Package, Chain and Reason are set.
	Broader []plan.BroaderPackage
}

// Run loads the module in dir (module path modPath, inside the repository at
// root) and walks callers of seeds backwards through functions of that module.
// Callers are found at any distance; each function is visited once, so cycles end.
// decls are changed constants, variables, types, fields and interface methods:
// the functions that refer to them are traced like seeds, and a declaration
// nothing refers to becomes a mark with the reason.
func Run(dir, root, modPath string, seeds []Seed, decls []Decl, marks []Mark) *Result {
	l, gaps := load(dir, root, modPath)
	res := &Result{Gaps: gaps}
	if l == nil {
		return res
	}
	res.ImportedBy = l.importedBy
	var best chains
	var perRoot map[string]chains
	if len(decls) > 0 {
		var unref []Decl
		best, perRoot, unref = buildRefs(l).reach(decls, relFile(realPath(root)))
		for _, d := range unref {
			marks = append(marks, Mark{Package: d.Package, Why: "has a changed " + d.Kind + " " + d.Name + " that no function in the module refers to (or that is not in the loaded program), so no test could be traced to it"})
		}
	}
	if len(seeds) == 0 && len(best) == 0 { // only marks: nothing to trace, the imports are enough
		res.Broader = l.broader(modPath, marks)
		return res
	}
	prog, _ := ssautil.AllPackages(l.pkgs, ssa.InstantiateGenerics)
	prog.Build()
	all := ssautil.AllFunctions(prog)
	g := vta.CallGraph(all, cha.CallGraph(prog))
	var initPkgs []string
	w := &walker{prog: prog, g: g, l: l, root: realPath(root), fns: map[*ssa.Function]plan.Function{}, tests: testKinds(l.pkgs, l.inModule)}
	res.Affected, initPkgs = w.walk(all, seeds, best)
	w.preferImported(all, seeds, perRoot, res.Affected)
	w.changedTests(all, seeds, res)
	for _, p := range initPkgs {
		marks = append(marks, Mark{Package: p, Why: "has a package-level variable initializer that reaches a changed function"})
	}
	res.Broader = l.broader(modPath, marks)
	return res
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
	tests map[testKey]testKind
}

// canon is the declared function a node belongs to: closures map to their
// outermost enclosing function and generic instances to their origin.
func canon(f *ssa.Function) *ssa.Function {
	for f.Parent() != nil {
		f = f.Parent()
	}
	if o := f.Origin(); o != nil {
		f = o
	}
	return f
}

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
	recv := recvOf(c.Signature)
	file := pos.Filename
	if rel, err := filepath.Rel(w.root, realPath(file)); err == nil {
		file = filepath.ToSlash(rel)
	}
	return plan.Function{Package: basePath(c.Pkg.Pkg.Path()), Receiver: recv, Name: name, File: file, Line: pos.Line}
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
		return isSeed[Seed{d.Package, d.Receiver, d.Name}]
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
	// order is by declared function so the result never depends on map or pointer order
	order := func(fs []*ssa.Function) {
		sort.SliceStable(fs, func(i, j int) bool {
			a, b := canon(fs[i]), canon(fs[j])
			switch {
			case hidden(a) != hidden(b):
				return hidden(b)
			case hidden(a):
				return a.String() < b.String()
			}
			return less(w.fn(a), w.fn(b))
		})
	}
	var level []*ssa.Function
	var found []*ssa.Function
	for f := range all {
		if seedOf(f) {
			level = append(level, f)
		} else if _, ok := refOf(f); ok {
			level = append(level, f)
			found = append(found, f) // refers to the change itself: affected, not only a path
		}
	}
	order(level)
	order(found)
	toward := map[*ssa.Function]*ssa.Function{} // next node on the way to a seed
	visited := map[*ssa.Function]bool{}
	for _, f := range level {
		visited[f] = true
	}
	for len(level) > 0 {
		var next []*ssa.Function
		for _, n := range level {
			if canon(n).Synthetic == "package initializer" {
				continue // its callers are only the initializers of importing packages
			}
			cs := w.callers(n)
			order(cs)
			for _, c := range cs {
				if visited[c] || !w.walkable(c) {
					continue
				}
				visited[c] = true
				toward[c] = n
				next = append(next, c)
				found = append(found, c)
			}
		}
		level = next
	}
	var out []plan.Affected
	var inits []string
	done := map[plan.Function]bool{}
	for _, f := range found {
		c := canon(f)
		if c.Synthetic == "package initializer" && c.Pkg != nil {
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
	sort.Strings(inits)
	return out, slices.Compact(inits)
}

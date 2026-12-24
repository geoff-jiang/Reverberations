package trace

import (
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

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
func Run(dir, root, modPath string, seeds []Seed, marks []Mark) *Result {
	l, gaps := load(dir, root, modPath)
	res := &Result{Gaps: gaps}
	if l == nil {
		return res
	}
	res.ImportedBy = l.importedBy
	if len(seeds) == 0 { // only marks: nothing to trace, the imports are enough
		res.Broader = l.broader(modPath, marks)
		return res
	}
	prog, _ := ssautil.AllPackages(l.pkgs, ssa.InstantiateGenerics)
	prog.Build()
	all := ssautil.AllFunctions(prog)
	g := vta.CallGraph(all, cha.CallGraph(prog))
	var initPkgs []string
	w := &walker{prog: prog, g: g, l: l, root: realPath(root), fns: map[*ssa.Function]plan.Function{}}
	res.Affected, initPkgs = w.walk(all, seeds)
	w.preferImported(all, seeds, res.Affected)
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
	prog *ssa.Program
	g    *callgraph.Graph
	l    *loaded
	root string
	fns  map[*ssa.Function]plan.Function // memo: sorting asks for these many times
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
	recv := ""
	if r := c.Signature.Recv(); r != nil {
		t := types.Unalias(r.Type())
		if p, ok := t.(*types.Pointer); ok {
			recv, t = "*", types.Unalias(p.Elem())
		}
		if n, ok := t.(*types.Named); ok {
			recv += n.Obj().Name()
		}
	}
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
func (w *walker) preferImported(all map[*ssa.Function]bool, seeds []Seed, affected []plan.Affected) {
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
	if len(todo) == 0 || len(byPkg) < 2 {
		return
	}
	best := map[plan.Function][]plan.Function{}
	for _, pkg := range slices.Sorted(maps.Keys(byPkg)) {
		found, _ := w.walk(all, byPkg[pkg])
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

func (w *walker) walk(all map[*ssa.Function]bool, seeds []Seed) ([]plan.Affected, []string) {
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
	for f := range all {
		if seedOf(f) {
			level = append(level, f)
		}
	}
	order(level)
	toward := map[*ssa.Function]*ssa.Function{} // next node on the way to a seed
	visited := map[*ssa.Function]bool{}
	for _, f := range level {
		visited[f] = true
	}
	var found []*ssa.Function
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
		for n := f; n != nil; n = toward[n] {
			if c := canon(n); !hidden(c) {
				if fr := w.fn(c); len(path) == 0 || path[len(path)-1] != fr {
					path = append(path, fr)
				}
			}
		}
		out = append(out, plan.Affected{Function: head, IsTest: w.isTest(c), Path: path})
	}
	sort.Strings(inits)
	return out, slices.Compact(inits)
}

// isTest reports whether c is a Test, Fuzz or Example function that go test runs.
func (w *walker) isTest(c *ssa.Function) bool {
	if c.Signature.Recv() != nil || !strings.HasSuffix(w.prog.Fset.PositionFor(c.Pos(), false).Filename, "_test.go") {
		return false
	}
	name := c.Name()
	for _, p := range []struct{ prefix, param string }{{"Test", "testing.T"}, {"Fuzz", "testing.F"}, {"Example", ""}} {
		rest, ok := strings.CutPrefix(name, p.prefix)
		if !ok || name == "TestMain" {
			continue
		}
		if r, _ := utf8.DecodeRuneInString(rest); rest != "" && unicode.IsLower(r) {
			continue
		}
		params := c.Signature.Params()
		if p.param == "" {
			return params.Len() == 0
		}
		return params.Len() == 1 && strings.HasSuffix(params.At(0).Type().String(), "*"+p.param)
	}
	return false
}

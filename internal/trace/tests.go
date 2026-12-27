package trace

import (
	"go/ast"
	"go/doc"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/packages"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// testKind says what `go test` does with a top-level function of a _test.go file.
type testKind int

const (
	notTest     testKind = iota
	runs                 // a Test, Fuzz (seed corpus) or Example with output: -run selects it
	compileOnly          // an Example without an Output comment: go test only compiles it
)

type testKey struct{ pkg, name string }

// testDecl is a top-level test function: what go test does with it, and where
// it is declared (file as the loader reports it, line of its name).
type testDecl struct {
	kind testKind
	file string
	line int
}

// testKinds classifies the top-level functions of the module's _test.go files
// with the go command's own rules (cmd/go/internal/load/test.go: isTest,
// isTestFunc) and go/doc's example parser, so it agrees with `go test -list`.
func testKinds(pkgs []*packages.Package, inModule map[string]bool) map[testKey]testDecl {
	out := map[testKey]testDecl{}
	for _, p := range pkgs {
		pkg := basePath(p.PkgPath)
		if !inModule[pkg] {
			continue
		}
		for _, f := range p.Syntax {
			if !strings.HasSuffix(p.Fset.File(f.Pos()).Name(), "_test.go") {
				continue
			}
			decls := map[string]*ast.FuncDecl{}
			at := func(name string, k testKind) testDecl {
				fd := decls[name]
				if fd == nil {
					return testDecl{kind: k}
				}
				pos := p.Fset.PositionFor(fd.Name.Pos(), false)
				return testDecl{k, pos.Filename, pos.Line}
			}
			for _, d := range f.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
					n := fd.Name.Name
					decls[n] = fd
					if n != "TestMain" && (isTest(n, "Test") && isTestFunc(fd, "T") || isTest(n, "Fuzz") && isTestFunc(fd, "F")) {
						out[testKey{pkg, n}] = at(n, runs)
					}
				}
			}
			for _, e := range doc.Examples(f) {
				k := compileOnly
				if e.Output != "" || e.EmptyOutput {
					k = runs
				}
				out[testKey{pkg, "Example" + e.Name}] = at("Example"+e.Name, k)
			}
		}
	}
	return out
}

func (w *walker) kind(f plan.Function) testKind {
	if f.Receiver != "" {
		return notTest
	}
	return w.tests[testKey{f.Package, f.Name}].kind
}

// isTest is the go command's name rule: "Test" alone is a test, "Testify" is not.
func isTest(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(r)
}

// isTestFunc is the go command's signature rule: func(*T) or func(*pkg.T), no results.
func isTestFunc(fn *ast.FuncDecl, arg string) bool {
	ps := fn.Type.Params.List
	if fn.Type.Results != nil && len(fn.Type.Results.List) > 0 || len(ps) != 1 || len(ps[0].Names) > 1 {
		return false
	}
	ptr, ok := ps[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	switch x := ptr.X.(type) {
	case *ast.Ident:
		return x.Name == arg
	case *ast.SelectorExpr:
		return x.Sel.Name == arg
	}
	return false
}

// owners says which code belongs to a test: it runs only when that test does.
// Tests are numbered from 1. The code of a TestMain runs for the tests of its
// own directory only, which have negative numbers.
func (w *walker) owners(g *graph) {
	w.mains = map[string]int32{}
	g.roots, g.mains = map[int32][]int32{}, map[int32][]int32{}
	known := map[testKey]int32{}
	for i := range g.nodes {
		n := &g.nodes[i]
		if n.hidden || n.fn == nil {
			continue
		}
		f := n.frame
		if f.Name == "TestMain" && f.Receiver == "" && strings.HasSuffix(f.File, "_test.go") {
			dir := testDir(f.Package)
			if w.mains[dir] == 0 {
				w.mains[dir] = -int32(len(w.mains)) - 1
			}
			n.owner = w.mains[dir]
			if isTestMain(n) {
				g.mains[n.owner] = append(g.mains[n.owner], int32(i))
			}
			continue
		}
		if w.kind(f) == notTest {
			continue
		}
		k := testKey{f.Package, f.Name}
		if known[k] == 0 {
			known[k] = int32(len(known)) + 1
		}
		n.owner = known[k]
		if n.fn.Parent() == nil {
			g.roots[n.owner] = append(g.roots[n.owner], int32(i))
		}
	}
}

// helpers finds the tests that a test runs in a process of their own, as in
// exec.Command(os.Args[0], "-test.run=^TestHelperProcess$"). flags has the
// values of the -test.run flags that a node names.
func (w *walker) helpers(g *graph, flags map[int32]map[string]bool) {
	for i, values := range flags {
		n := &g.nodes[i]
		for v := range values {
			v, _, _ = strings.Cut(v, "/") // the rest selects subtests
			rx, err := regexp.Compile(v)
			if err != nil {
				continue
			}
			for owner, nodes := range g.roots {
				f := g.nodes[nodes[0]].frame
				if owner != n.owner && testDir(f.Package) == testDir(n.frame.Package) && rx.MatchString(f.Name) {
					n.helps = append(n.helps, owner)
				}
			}
		}
		slices.Sort(n.helps)
	}
}

// testDir is the package whose test binary holds the tests of pkg.
func testDir(pkg string) string { return strings.TrimSuffix(pkg, "_test") }

// changedTests adds the changed tests themselves, each with a one-frame path
// (the walk skips seeds), and reports a changed compile-only Example as a gap.
// One that is only reached stays among the other affected functions. A test
// that is gone at head is not in the loaded program and so is never listed.
func (w *walker) changedTests(seeds []Seed, res *Result) {
	isSeed := map[Seed]bool{}
	for _, s := range seeds {
		isSeed[s] = true
	}
	var inert []plan.Function
	listed := map[plan.Function]bool{}
	for i := range w.g.nodes {
		n := &w.g.nodes[i]
		d := n.frame
		if n.fn == nil || n.hidden || n.fn.Parent() != nil || listed[d] {
			continue
		}
		listed[d] = true
		if !isSeed[Seed{d.Package, d.Receiver, d.Name}] {
			continue
		}
		switch w.kind(d) {
		case runs:
			res.Affected = append(res.Affected, plan.Affected{Function: d, IsTest: true, Path: []plan.Function{d}})
		case compileOnly:
			inert = append(inert, d)
		}
	}
	for _, d := range inert {
		res.Gaps = append(res.Gaps, plan.Gap{File: d.File, Line: d.Line, Kind: plan.KindCompileOnly,
			Reason: d.Name + " has no // Output: comment, so go test only compiles it and no command can run it; it is not targeted"})
	}
}

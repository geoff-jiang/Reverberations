package trace

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// The two closures of Hub are one declared function, so they sort as equals,
// but they have different callers: the paths through RunA and through RunB to
// Top are equally short. The call graph lists the edges in an order that differs
// from run to run, so the path must not depend on that order.
func TestPathDoesNotDependOnEdgeOrder(t *testing.T) {
	const src = `package p

func Low() {}

func RunA(f func()) { f() }

func RunB(f func()) { f() }

func Hub() {
	RunA(func() { Low() })
	RunB(func() { Low() })
}

func Top() {
	RunA(nil)
	RunB(nil)
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg, _, err := ssautil.BuildPackage(&types.Config{}, fset, types.NewPackage("p", ""), []*ast.File{f}, ssa.InstantiateGenerics)
	if err != nil {
		t.Fatal(err)
	}
	all := ssautil.AllFunctions(pkg.Prog)
	w := &walker{prog: pkg.Prog, g: callGraph(pkg.Prog, all), l: &loaded{inModule: map[string]bool{"p": true}},
		fns: map[*ssa.Function]plan.Function{}}

	for _, order := range []string{"as built", "reversed"} {
		affected, _ := w.walk(all, []Seed{{Package: "p", Name: "Low"}}, nil)
		i := slices.IndexFunc(affected, func(a plan.Affected) bool { return a.Name == "Top" })
		if i < 0 {
			t.Fatalf("Top not affected: %+v", affected)
		}
		var names []string
		for _, fr := range affected[i].Path {
			names = append(names, fr.Name)
		}
		if got := strings.Join(names, ">"); got != "Top>RunA>Hub>Low" {
			t.Errorf("edges %s: path %s", order, got)
		}
		for _, n := range w.g.Nodes {
			slices.Reverse(n.In)
		}
	}
}

package trace

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// planOf traces the function changed in a one-file package p and returns the
// path of every affected function, by name.
func planOf(t *testing.T, src, changed string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p_test.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Implicits: map[ast.Node]types.Object{}, Instances: map[*ast.Ident]types.Instance{}, Scopes: map[ast.Node]*types.Scope{},
		Selections: map[*ast.SelectorExpr]*types.Selection{}, FileVersions: map[*ast.File]string{}}
	pkg, err := (&types.Config{Importer: importer.ForCompiler(fset, "source", nil)}).Check("p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	l := &loaded{inModule: map[string]bool{"p": true},
		pkgs: []*packages.Package{{ID: "p", Name: "p", PkgPath: "p", Fset: fset, Syntax: []*ast.File{f}, Types: pkg, TypesInfo: info}}}
	for _, i := range pkg.Imports() {
		l.pkgs = append(l.pkgs, &packages.Package{ID: i.Path(), Name: i.Name(), PkgPath: i.Path(), Fset: fset, Types: i})
	}
	affected, _ := newWalker(l, ".", testKinds(l.pkgs, l.inModule)).walk([]Seed{{Package: "p", Name: changed}}, nil)
	paths := map[string]string{}
	for _, a := range affected {
		var names []string
		for _, fr := range a.Path {
			names = append(names, fr.Name)
		}
		paths[a.Name] = strings.Join(names, ">")
	}
	return paths
}

// Top reaches Low by four equally short ways, two of them through closures
// that print the same. The one that is printed must not depend on map order.
func TestPathDoesNotDependOnMapOrder(t *testing.T) {
	const src = `package p

func Low() {}

func RunB() { func() { Low() }() }

func RunA() {
	func() { Low() }()
	func() { Low() }()
}

func Top() {
	RunB()
	RunA()
}
`
	for i := range 20 {
		if got := planOf(t, src, "Low")["Top"]; got != "Top>RunA>Low" {
			t.Fatalf("round %d: path %s", i, got)
		}
	}
}

// Each initial value belongs to its own variable: code that uses one variable
// is not tied to what makes another. The forms differ in the code that the
// compiler makes for them.
func TestInitialValuesBelongToTheirVariable(t *testing.T) {
	for name, vars := range map[string]string{
		"plain":            "var other, v = 1, low()",
		"conditional":      "var v = other > 0 && (other > 1 || low() > 0)\n\nvar other = one()",
		"several results":  "var v, w = two()\n\nvar other = one()",
		"second of two":    "var w, v = two()\n\nvar other = one()",
		"struct":           "var v = struct{ a, b int }{one(), low()}\n\nvar other = one()",
		"table":            "var v = map[string]func() int{\"a\": one, \"b\": low}\n\nvar other = one()",
		"through another":  "var v = &w\n\nvar w = []int{low()}\n\nvar other = one()",
		"literal":          "var v = func() int { return low() }\n\nvar other = one()",
		"after a blank":    "var _ = one()\n\nvar v = low()\n\nvar other = one()",
		"blank before":     "var _ = low()\n\nvar other = one()\n\nvar v = low()",
		"interface result": "var v, w any = two()\n\nvar other = one()",
	} {
		t.Run(name, func(t *testing.T) {
			src := fmt.Sprintf(`package p

import "testing"

%s

func low() int { return 1 }

func one() int { return 1 }

func two() (int, int) { return low(), 1 }

func TestUses(t *testing.T) { _ = v }

func TestOther(t *testing.T) { _ = other }
`, vars)
			got := planOf(t, src, "low")
			if got["TestUses"] == "" || got["TestOther"] != "" {
				t.Fatalf("%q", got)
			}
		})
	}
}

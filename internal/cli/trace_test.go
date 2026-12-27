package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

type frame struct {
	Package, Receiver, Name, File string
	Line                          int
}

type affected struct {
	frame
	IsTest bool    `json:"is_test"`
	Path   []frame `json:"path"`
}

func affectedOf(t *testing.T, r *testrepo.Repo) ([]affected, testrepo.Result) {
	t.Helper()
	res := r.Run("plan", "--json")
	var p struct {
		Affected []affected `json:"affected_functions"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil {
		t.Fatalf("bad JSON: %v\n%s\n%s", err, res.Stdout, res.Stderr)
	}
	return p.Affected, res
}

func find(as []affected, name string) *affected {
	for i := range as {
		if as[i].Name == name {
			return &as[i]
		}
	}
	return nil
}

func pathNames(a *affected) string {
	var s []string
	for _, f := range a.Path {
		s = append(s, f.Name)
	}
	return strings.Join(s, ">")
}

// chain: pricing.Round <- invoice.Total <- checkout.Pay <- checkout test.
func chainRepo(t *testing.T) *testrepo.Repo {
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("pricing/pricing.go", "package pricing\n\nfunc Round(x int) int { return x }\n")
	r.Write("other/other.go", "package other\n\nfunc Round(x int) int { return x }\n\nfunc Use() int { return Round(1) }\n")
	r.Write("invoice/invoice.go", "package invoice\n\nimport \"example.com/shop/pricing\"\n\nfunc Total(x int) int {\n\treturn pricing.Round(x)\n}\n")
	r.Write("checkout/checkout.go", "package checkout\n\nimport \"example.com/shop/invoice\"\n\nfunc Pay(x int) int { return invoice.Total(x) }\n")
	r.Write("checkout/checkout_test.go", "package checkout\n\nimport \"testing\"\n\nfunc TestPay(t *testing.T) {\n\tif Pay(1) != 1 {\n\t\tt.Fatal()\n\t}\n}\n")
	r.Commit("init")
	r.Write("pricing/pricing.go", "package pricing\n\nfunc Round(x int) int { return x + 1 }\n")
	return r
}

func TestCallerSeveralPackagesAwayHasFullPath(t *testing.T) {
	t.Parallel()
	as, res := affectedOf(t, chainRepo(t))
	a := find(as, "TestPay")
	if a == nil || !a.IsTest {
		t.Fatalf("TestPay not affected: %+v\n%s", as, res.Stdout)
	}
	if got := pathNames(a); got != "TestPay>Pay>Total>Round" {
		t.Fatalf("path %s", got)
	}
	last := a.Path[3]
	if last.Package != "example.com/shop/pricing" || last.File != "pricing/pricing.go" || last.Line != 3 {
		t.Fatalf("last frame %+v", last)
	}
	if a.Path[1].File != "checkout/checkout.go" || a.Path[1].Line != 5 {
		t.Fatalf("frame %+v", a.Path[1])
	}
	if find(as, "Round") != nil || find(as, "Use") != nil {
		t.Fatalf("changed function or same-named function in other package listed: %+v", as)
	}
	text := r0(t, chainRepo(t))
	for _, want := range []string{"Targeted tests (", "checkout.TestPay  checkout/checkout_test.go:5", "-> example.com/shop/pricing.Round  pricing/pricing.go:3"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text lacks %q:\n%s", want, text)
		}
	}
}

func r0(t *testing.T, r *testrepo.Repo) string { return r.Run("plan").Stdout }

func TestCallThroughInterfaceIsFound(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("store/store.go", "package store\n\ntype Saver interface{ Save(int) int }\n\ntype Disk struct{}\n\nfunc (Disk) Save(x int) int { return x }\n\nfunc New() Saver { return Disk{} }\n")
	r.Write("app/app.go", "package app\n\nimport \"example.com/shop/store\"\n\nfunc Run() int { return store.New().Save(1) }\n")
	r.Write("app/app_test.go", "package app\n\nimport \"testing\"\n\nfunc TestRun(t *testing.T) { Run() }\n")
	r.Commit("init")
	r.Write("store/store.go", "package store\n\ntype Saver interface{ Save(int) int }\n\ntype Disk struct{}\n\nfunc (Disk) Save(x int) int { return x + 1 }\n\nfunc New() Saver { return Disk{} }\n")
	as, res := affectedOf(t, r)
	if a := find(as, "TestRun"); a == nil || pathNames(a) != "TestRun>Run>Save" {
		t.Fatalf("interface caller missing: %+v\n%s", as, res.Stdout)
	}
}

func TestDependencyCyclesTerminate(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("c/c.go", "package c\n\nfunc Even(n int) bool {\n\tif n == 0 {\n\t\treturn true\n\t}\n\treturn Odd(n - 1)\n}\n\nfunc Odd(n int) bool {\n\tif n == 0 {\n\t\treturn false\n\t}\n\treturn Even(n - 1)\n}\n\nfunc Self(n int) int { return Self(n-1) + base() }\n\nfunc base() int { return 1 }\n")
	r.Write("c/c_test.go", "package c\n\nimport \"testing\"\n\nfunc TestEven(t *testing.T) { Even(2) }\n\nfunc TestSelf(t *testing.T) { Self(2) }\n")
	r.Commit("init")
	r.Write("c/c.go", strings.Replace(mustRead(t, r, "c/c.go"), "return true", "return !false", 1))
	r.Write("c/c.go", strings.Replace(mustRead(t, r, "c/c.go"), "return 1 }", "return 2 }", 1))
	as, res := affectedOf(t, r)
	if res.Code != 0 && res.Code != 3 {
		t.Fatalf("code %d %s", res.Code, res.Stderr)
	}
	if a := find(as, "TestEven"); a == nil || pathNames(a) != "TestEven>Even" {
		t.Fatalf("%+v", as)
	}
	if a := find(as, "TestSelf"); a == nil || pathNames(a) != "TestSelf>Self>base" {
		t.Fatalf("%+v", as)
	}
	if find(as, "Odd") == nil {
		t.Fatalf("Odd calls Even and must be affected: %+v", as)
	}
}

func mustRead(t *testing.T, r *testrepo.Repo, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.Dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Two equally short routes from the test to the change: the same one must win every run.
func TestDisplayedPathIsShortestAndStable(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("d/d.go", `package d

func X() int { return 0 }

func Zed() int { return X() }

func Alpha() int { return X() }

func Mid() int { return Alpha() + Zed() }

func Long() int { return Mid() }

func Top() int { return Long() + Zed() }
`)
	r.Write("d/d_test.go", "package d\n\nimport \"testing\"\n\nfunc TestTop(t *testing.T) { Top() }\n\nfunc TestMid(t *testing.T) { Mid() }\n")
	r.Commit("init")
	r.Write("d/d.go", strings.Replace(mustRead(t, r, "d/d.go"), "return 0", "return 1", 1))
	var first string
	for i := 0; i < 6; i++ {
		res := r.Run("plan", "--json")
		if i == 0 {
			first = withoutAnalysisTime(res.Stdout)
			as, _ := affectedOf(t, r)
			if a := find(as, "TestTop"); a == nil || pathNames(a) != "TestTop>Top>Zed>X" {
				t.Fatalf("not the shortest, smallest path: %+v", as)
			}
			if a := find(as, "TestMid"); a == nil || pathNames(a) != "TestMid>Mid>Alpha>X" {
				t.Fatalf("tie not broken by name: %+v", as)
			}
		} else if withoutAnalysisTime(res.Stdout) != first {
			t.Fatalf("run %d differs:\n%s\nvs\n%s", i, res.Stdout, first)
		}
	}
}

const exoticBase = `package e

import (
	"sync"
	"testing"
)

func Target() int { return 0 }

func Map[T any](xs []T) int { return len(xs) + Target() }

type Runner struct{}

func (Runner) Go() int { return Target() }

type Wrapper struct{ Runner }

func ViaGeneric() int { return Map([]string{"a"}) }

func ViaMethodValue() int {
	f := Runner{}.Go
	return f()
}

func ViaEmbedded() int { return Wrapper{}.Go() }

func ViaDefer() {
	defer Target()
}

func ViaGoStmt() {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); Target() }()
	wg.Wait()
}

var fromVar = Target()

func init() { Target() }

func OnlyFromInitVar() int { return Target() }

var _ = OnlyFromInitVar()

func TestSub(t *testing.T) {
	t.Parallel()
	t.Run("case", func(t *testing.T) { ViaEmbedded() })
}

func TestTable(t *testing.T) {
	t.Parallel()
	for _, c := range []func(){func() { Target() }} {
		t.Run("x", func(t *testing.T) { c() })
	}
}
`

func TestCompilerGeneratedFunctionsNeverAppear(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	cut := strings.Index(exoticBase, "func TestSub")
	r.Write("e/e.go", strings.Replace(exoticBase[:cut], "import (\n\t\"sync\"\n\t\"testing\"\n)", "import \"sync\"", 1))
	r.Write("e/e_test.go", "package e\n\nimport \"testing\"\n\n"+exoticBase[cut:])
	r.Commit("init")
	r.Write("e/e.go", strings.Replace(mustRead(t, r, "e/e.go"), "func Target() int { return 0 }", "func Target() int { return 1 }", 1))
	as, res := affectedOf(t, r)
	for _, bad := range []string{"$1", "init#", "bound", "thunk", "wrapper", "instance of", "(*Wrapper)"} {
		if strings.Contains(res.Stdout, bad) {
			t.Fatalf("output contains %q:\n%s", bad, res.Stdout)
		}
	}
	for name, path := range map[string]string{
		"Map":             "Map>Target",
		"Go":              "Go>Target",
		"ViaGeneric":      "ViaGeneric>Map>Target",
		"ViaMethodValue":  "ViaMethodValue>Go>Target",
		"ViaEmbedded":     "ViaEmbedded>Go>Target",
		"ViaDefer":        "ViaDefer>Target",
		"ViaGoStmt":       "ViaGoStmt>Target",
		"init":            "init>Target",
		"OnlyFromInitVar": "OnlyFromInitVar>Target",
		"TestSub":         "TestSub>ViaEmbedded>Go>Target",
		"TestTable":       "TestTable>Target",
	} {
		a := find(as, name)
		if a == nil {
			t.Errorf("%s missing", name)
		} else if got := pathNames(a); got != path {
			t.Errorf("%s: path %s, want %s", name, got, path)
		}
	}
	if a := find(as, "TestSub"); a != nil && !a.IsTest {
		t.Error("TestSub not marked as a test")
	}
	if a := find(as, "ViaDefer"); a != nil && a.IsTest {
		t.Error("ViaDefer marked as a test")
	}
}

func TestNoLoadWhenNoGoPackageIsInvolved(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nconst K = 1\n\nfunc F() int { return undefined }\n") // does not type-check
	r.Write("README.md", "x\n")
	r.Commit("init")
	r.Write("README.md", "y\n")
	res := r.Run("plan")
	if strings.Contains(res.Stdout, "type-check") || strings.Contains(res.Stdout, "failed to load") {
		t.Fatalf("loaded packages although no Go package is involved:\n%s", res.Stdout)
	}
	// A constant is not a function, but its package is involved, so loading happens.
	r.Write("a/a.go", strings.Replace(mustRead(t, r, "a/a.go"), "K = 1", "K = 2", 1))
	if res := r.Run("plan"); !strings.Contains(res.Stdout, "failed to load or type-check") {
		t.Fatalf("a Go change without a changed function should still load:\n%s", res.Stdout)
	}
}

func TestBrokenDependencyIsAGap(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("dep/dep.go", "package dep\n\nfunc D() int { return 1 }\n")
	r.Write("use/use.go", "package use\n\nimport \"example.com/shop/dep\"\n\nfunc U() int { return dep.D() }\n\nfunc V() int { return 1 }\n")
	r.Commit("init")
	r.Write("dep/dep.go", "package dep\n\nfunc D() int { return undefined }\n")
	r.Write("use/use.go", strings.Replace(mustRead(t, r, "use/use.go"), "V() int { return 1 }", "V() int { return 2 }", 1))
	p, res := planJSON(t, r)
	if res.Code != 3 || p.Result != "gaps" {
		t.Fatalf("code %d result %q\n%s", res.Code, p.Result, res.Stdout)
	}
	ok := false
	for _, g := range p.Gaps {
		ok = ok || (strings.Contains(g.File, "dep") && strings.Contains(g.Reason, "type-check"))
	}
	if !ok {
		t.Fatalf("no gap naming the broken dependency: %+v", p.Gaps)
	}
}

// The change is reached only from the initial value of a variable: the tests
// that use the variable are targeted, and the broader tier gives the reason for
// the others that import it.
func TestChangeReachedThroughAnInitialValue(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("v/v.go", "package v\n\nvar Rate = compute()\n\nfunc compute() int { return 1 }\n")
	r.Write("w/w.go", "package w\n\nimport \"example.com/shop/v\"\n\nfunc Rate() int { return v.Rate }\n")
	r.Write("w/w_test.go", "package w\n\nimport \"testing\"\n\nfunc TestRate(t *testing.T) { Rate() }\n")
	r.Commit("init")
	r.Write("v/v.go", strings.Replace(mustRead(t, r, "v/v.go"), "return 1", "return 2", 1))
	p, res := broaderOf(t, r)
	if res.Code != 0 || len(p.Gaps) != 0 {
		t.Fatalf("code %d gaps %+v\n%s", res.Code, p.Gaps, res.Stdout)
	}
	if len(p.Broader.Packages) != 1 || p.Broader.Packages[0].Package != "example.com/shop/w" || !strings.Contains(p.Broader.Packages[0].Reason, "package-level variable initializer") {
		t.Fatalf("want w with the initializer reason:\n%s", res.Stdout)
	}
	out := r.Run("plan").Stdout
	if !strings.Contains(out, "TestRate  w/w_test.go:5\n    -> example.com/shop/w.Rate  w/w.go:5\n    -> refers to var example.com/shop/v.Rate  v/v.go:3\n    -> example.com/shop/v.compute  v/v.go:5\n") {
		t.Fatalf("want TestRate with the variable in its path:\n%s", out)
	}
}

package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

type broaderEntry struct {
	Package  string
	Reason   string
	Chain    []string
	Targeted int `json:"targeted_tests"`
	Command  string
	Argv     []string
	RunFrom  string `json:"run_from"`
}

type broaderJSON struct {
	Broader struct {
		Packages []broaderEntry
		Reason   string
	}
	Targeted struct{ Tests []struct{ Name string } }
	Gaps     []struct{ File, Reason string }
}

func broaderOf(t *testing.T, r *testrepo.Repo) (broaderJSON, testrepo.Result) {
	t.Helper()
	res := r.Run("plan", "--json")
	var p broaderJSON
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil {
		t.Fatalf("bad JSON: %v\n%s\n%s", err, res.Stdout, res.Stderr)
	}
	return p, res
}

func pkgsOf(p broaderJSON) string {
	var s []string
	for _, e := range p.Broader.Packages {
		s = append(s, strings.TrimPrefix(e.Package, "example.com/shop/"))
	}
	return strings.Join(s, ",")
}

func entry(t *testing.T, p broaderJSON, pkg string) broaderEntry {
	t.Helper()
	for _, e := range p.Broader.Packages {
		if e.Package == "example.com/shop/"+pkg {
			return e
		}
	}
	t.Fatalf("%s not in the broader tier: %+v", pkg, p.Broader.Packages)
	return broaderEntry{}
}

// pricing.Round changed. checkout reaches it by calls; report only by imports;
// audit's test imports pricing (a test-only import); dashboard imports audit
// outside tests, so audit's test import must not connect it; lone is unrelated.
func broaderRepo(t *testing.T) *testrepo.Repo {
	r := chainRepo(t)
	r.Git("checkout", "--", "pricing/pricing.go")
	r.Write("report/report.go", "package report\n\nimport \"example.com/shop/checkout\"\n\nfunc Name() string { _ = checkout.Pay; return \"r\" }\n")
	r.Write("report/report_test.go", "package report_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/shop/report\"\n)\n\nfunc TestName(t *testing.T) { report.Name() }\n")
	r.Write("audit/audit.go", "package audit\n\nfunc Ok() bool { return true }\n")
	r.Write("audit/audit_test.go", "package audit\n\nimport (\n\t\"testing\"\n\n\t\"example.com/shop/pricing\"\n)\n\nfunc TestOk(t *testing.T) { _ = pricing.Round; Ok() }\n")
	r.Write("dashboard/dashboard.go", "package dashboard\n\nimport \"example.com/shop/audit\"\n\nfunc Show() bool { return audit.Ok() }\n")
	r.Write("dashboard/dashboard_test.go", "package dashboard\n\nimport \"testing\"\n\nfunc TestShow(t *testing.T) { Show() }\n")
	r.Write("lone/lone_test.go", "package lone\n\nimport \"testing\"\n\nfunc TestLone(t *testing.T) {}\n")
	r.Commit("more packages")
	r.Write("pricing/pricing.go", "package pricing\n\nfunc Round(x int) int { return x + 1 }\n")
	return r
}

func TestBroaderTierListsEveryImportConnectedTestPackageWithAChain(t *testing.T) {
	t.Parallel()
	r := broaderRepo(t)
	p, res := broaderOf(t, r)
	if got := pkgsOf(p); got != "audit,checkout,report" {
		t.Fatalf("broader packages %s (dashboard and lone must not be listed):\n%s", got, res.Stdout)
	}
	if res.Code != 0 {
		t.Fatalf("code %d", res.Code)
	}
	co := entry(t, p, "checkout")
	if co.Targeted != 1 || strings.Join(co.Chain, ">") != "example.com/shop/checkout>example.com/shop/invoice>example.com/shop/pricing" {
		t.Fatalf("checkout %+v", co)
	}
	if co.Command != "go test ./checkout" || strings.Join(co.Argv, " ") != "go test ./checkout" || co.RunFrom != "." {
		t.Fatalf("checkout command %+v", co)
	}
	if rp := entry(t, p, "report"); rp.Targeted != 0 || len(rp.Chain) != 4 || rp.Chain[1] != "example.com/shop/checkout" {
		t.Fatalf("external test package must belong to its directory: %+v", rp)
	}
	if au := entry(t, p, "audit"); len(au.Chain) != 2 || !strings.Contains(au.Reason, "audit -> pricing") {
		t.Fatalf("test-only import: %+v", au)
	}
	// The command is runnable as written (checkout's test fails here: Round changed on purpose).
	if out, _ := direct(t, r.Dir, co.Argv); !strings.Contains(out, "example.com/shop/checkout") {
		t.Fatalf("argv did not run checkout:\n%s", out)
	}
	// Deterministic.
	if again := r.Run("plan", "--json").Stdout; withoutAnalysisTime(again) != withoutAnalysisTime(res.Stdout) {
		t.Fatal("output differs between runs")
	}
}

func TestTextShowsTargetedThenBroaderThenGaps(t *testing.T) {
	t.Parallel()
	r := broaderRepo(t)
	r.Write("pricing/pricing.go", "package pricing\n\nfunc Round(x int) int { return x + 1 }\n")
	r.Write("pricing/notes.txt", "x\n") // a gap
	text := r.Run("plan").Stdout
	i, j, k := strings.Index(text, "Targeted tests: 1"), strings.Index(text, "Broader tier"), strings.Index(text, "Gaps (")
	if i < 0 || j < i || k < j {
		t.Fatalf("order wrong (%d %d %d):\n%s", i, j, k, text)
	}
	for _, want := range []string{"run `go test ./report` from the repository root (0 test(s) already targeted)", "report -> checkout -> invoice -> pricing; pricing has changed code"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text lacks %q:\n%s", want, text)
		}
	}
}

func TestChangedPackagesOwnTestsAndUnmappedGoChangesAreBroader(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nconst K = 1\n")
	r.Write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestK(t *testing.T) {}\n")
	r.Write("b/b.go", "package b\n\nimport \"example.com/shop/a\"\n\nvar _ = a.K\n")
	r.Write("b/b_test.go", "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nconst K = 2\n") // no function changed
	p, res := broaderOf(t, r)
	if res.Code != 0 || pkgsOf(p) != "a,b" { // the constant is mapped: nothing refers to it, so its package and importers are listed with that reason
		t.Fatalf("code %d packages %s\n%s", res.Code, pkgsOf(p), res.Stdout)
	}
	if e := entry(t, p, "a"); len(e.Chain) != 1 {
		t.Fatalf("own tests: %+v", e)
	}
	// A change in a test file affects that package's tests only.
	r.Git("checkout", "--", "a/a.go")
	r.Write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestK(t *testing.T) { _ = 1 }\n")
	if p, _ := broaderOf(t, r); pkgsOf(p) != "a" {
		t.Fatalf("test file change reached importers: %s", pkgsOf(p))
	}
}

func TestInitTestMainAndInitializerChangesAreCoveredNotGaps(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("base/base.go", "package base\n\nvar Names = []string{\"a\"}\n\nfunc init() { Names = append(Names, \"b\") }\n")
	r.Write("base/main_test.go", "package base\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(m.Run()) }\n\nfunc TestNames(t *testing.T) {}\n")
	r.Write("user/user.go", "package user\n\nimport \"example.com/shop/base\"\n\nfunc N() int { return len(base.Names) }\n")
	r.Write("user/user_test.go", "package user\n\nimport \"testing\"\n\nfunc TestN(t *testing.T) { N() }\n")
	r.Write("deep/deep.go", "package deep\n\nimport \"example.com/shop/user\"\n\nvar _ = user.N\n")
	r.Write("deep/deep_test.go", "package deep\n\nimport \"testing\"\n\nfunc TestDeep(t *testing.T) {}\n")
	r.Commit("init")

	// init: every test package importing base, and base itself.
	r.Write("base/base.go", strings.Replace(mustRead(t, r, "base/base.go"), `"b")`, `"c")`, 1))
	p, res := broaderOf(t, r)
	if res.Code != 0 || len(p.Gaps) != 0 || pkgsOf(p) != "base,deep,user" {
		t.Fatalf("init: code %d gaps %+v packages %s\n%s", res.Code, p.Gaps, pkgsOf(p), res.Stdout)
	}
	if e := entry(t, p, "base"); !strings.Contains(e.Reason, "changed init function") {
		t.Fatalf("init reason %q", e.Reason)
	}
	// TestMain: that package only.
	r.Git("checkout", "--", "base/base.go")
	r.Write("base/main_test.go", strings.Replace(mustRead(t, r, "base/main_test.go"), "os.Exit(m.Run())", "os.Exit(m.Run() + 0)", 1))
	if p, res := broaderOf(t, r); res.Code != 0 || pkgsOf(p) != "base" || !strings.Contains(p.Broader.Packages[0].Reason, "TestMain") {
		t.Fatalf("TestMain: code %d\n%s", res.Code, res.Stdout)
	}
	// An initializer in base that calls a changed function in a different package.
	r.Git("checkout", "--", "base/main_test.go")
	r.Write("calc/calc.go", "package calc\n\nfunc Seed() int { return 1 }\n")
	r.Write("base/base.go", "package base\n\nimport \"example.com/shop/calc\"\n\nvar Names = []string{\"a\"}\n\nvar Seed = calc.Seed()\n\nfunc init() { Names = append(Names, \"b\") }\n")
	r.Commit("calc")
	r.Write("calc/calc.go", "package calc\n\nfunc Seed() int { return 2 }\n")
	p, res = broaderOf(t, r)
	if res.Code != 0 || pkgsOf(p) != "base,deep,user" {
		t.Fatalf("initializer elsewhere: code %d packages %s\n%s", res.Code, pkgsOf(p), res.Stdout)
	}
}

// A changed handler reached only through a callback registered with net/http: the first tier cannot follow it, this tier still lists the package.
func TestCallbackGivenToExternalCodeIsStillCovered(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("order/order.go", "package order\n\nimport \"net/http\"\n\nfunc Handle(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }\n")
	r.Write("app/app.go", "package app\n\nimport (\n\t\"net/http\"\n\n\t\"example.com/shop/order\"\n)\n\n"+
		"var registry = map[string]http.HandlerFunc{}\n\nfunc init() { registry[\"/\"] = order.Handle }\n\n"+
		"func Mux() *http.ServeMux {\n\tm := http.NewServeMux()\n\tfor path, h := range registry {\n\t\tm.HandleFunc(path, h)\n\t}\n\treturn m\n}\n")
	r.Write("app/app_test.go", "package app\n\nimport (\n\t\"net/http/httptest\"\n\t\"testing\"\n)\n\nfunc TestMuxServes(t *testing.T) {\n\tMux().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(\"GET\", \"/\", nil))\n}\n")
	r.Commit("init")
	r.Write("order/order.go", "package order\n\n(a, b string) bool { return len(a) <= len(b) }\n")
	p, res := broaderOf(t, r)
	if len(p.Targeted.Tests) != 0 {
		t.Fatalf("the first tier must not follow a callback kept in a registry and run by net/http: %+v", p.Targeted.Tests)
	}
	if pkgsOf(p) != "app" || entry(t, p, "app").Targeted != 0 {
		t.Fatalf("want app in the broader tier:\n%s", res.Stdout)
	}
}

func TestEmbeddedAndTestDataFilesBringTheirPackagesTests(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("web/web.go", "package web\n\nimport _ \"embed\"\n\n//go:embed static\nvar Static string\n")
	r.Write("web/static/a.txt", "a\n")
	r.Write("web/web_test.go", "package web\n\nimport \"testing\"\n\nfunc TestStatic(t *testing.T) {}\n")
	r.Write("use/use.go", "package use\n\nimport \"example.com/shop/web\"\n\nvar _ = web.Static\n")
	r.Write("use/use_test.go", "package use\n\nimport \"testing\"\n\nfunc TestUse(t *testing.T) {}\n")
	r.Write("data/data_test.go", "package data\n\nimport \"testing\"\n\nfunc TestData(t *testing.T) {}\n")
	r.Write("data/testdata/x.json", "{}\n")
	r.Commit("init")
	r.Write("web/static/a.txt", "b\n")
	p, res := broaderOf(t, r)
	if res.Code != 3 || pkgsOf(p) != "use,web" || len(p.Gaps) != 1 {
		t.Fatalf("embedded: code %d packages %s gaps %+v", res.Code, pkgsOf(p), p.Gaps)
	}
	r.Git("checkout", "--", "web/static/a.txt")
	r.Write("data/testdata/x.json", "[]\n")
	if p, res := broaderOf(t, r); res.Code != 3 || pkgsOf(p) != "data" || len(p.Gaps) != 1 {
		t.Fatalf("testdata: code %d packages %s\n%s", res.Code, pkgsOf(p), res.Stdout)
	}
}

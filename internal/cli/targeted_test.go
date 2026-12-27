package cli_test

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

type targetedJSON struct {
	Targeted struct {
		Tests []struct {
			Package, Name, File string
			Line                int
			Path                []frame
			Command             string
			Argv                []string
			RunFrom             string `json:"run_from"`
		}
		Commands []struct {
			Command string
			Argv    []string
			RunFrom string `json:"run_from"`
			Tests   []string
		}
		Reason string
	}
}

func targetedOf(t *testing.T, r *testrepo.Repo) (targetedJSON, testrepo.Result) {
	t.Helper()
	return targetedIn(t, r, "plan", "--json")
}

func targetedIn(t *testing.T, r *testrepo.Repo, args ...string) (targetedJSON, testrepo.Result) {
	t.Helper()
	res := r.Run(args...)
	var p targetedJSON
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil {
		t.Fatalf("bad JSON: %v\n%s\n%s", err, res.Stdout, res.Stderr)
	}
	return p, res
}

// sh runs a command line through a shell; direct runs argv without one.
func sh(t *testing.T, dir, line string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", "-c", line)
	cmd.Dir = dir
	o, err := cmd.CombinedOutput()
	return string(o), err
}

func direct(t *testing.T, dir string, argv []string) (string, error) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	o, err := cmd.CombinedOutput()
	return string(o), err
}

const (
	pricingBase = "package pricing\n\n// Discount is the amount taken off cents, truncated to a whole cent.\nfunc Discount(cents, percent int) int {\n\treturn cents * percent / 100\n}\n"
	pricingHead = "package pricing\n\n// Discount is the amount taken off cents, rounded to the nearest cent.\nfunc Discount(cents, percent int) int {\n\treturn (cents*percent + 50) / 100\n}\n"
)

func TestDemoPricingPassesCheckoutFailsPlanTargetsIt(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("pricing/pricing.go", pricingBase)
	r.Write("pricing/pricing_test.go", "package pricing\n\nimport \"testing\"\n\nfunc TestDiscountWholeAmounts(t *testing.T) {\n\tif got := Discount(1000, 10); got != 100 {\n\t\tt.Fatalf(\"got %d\", got)\n\t}\n}\n")
	r.Write("invoice/invoice.go", "package invoice\n\nimport \"example.com/shop/pricing\"\n\nfunc Total(cents, percent int) int {\n\treturn cents - pricing.Discount(cents, percent)\n}\n")
	r.Write("checkout/checkout.go", "package checkout\n\nimport \"example.com/shop/invoice\"\n\nfunc Pay(cents int) int { return invoice.Total(cents, 10) }\n")
	r.Write("checkout/checkout_test.go", "package checkout\n\nimport \"testing\"\n\nfunc TestPayTenPercentOff(t *testing.T) {\n\tif got := Pay(335); got != 302 {\n\t\tt.Fatalf(\"Pay(335) = %d, want 302\", got)\n\t}\n}\n")
	r.Commit("init")
	if out, err := direct(t, r.Dir, []string{"go", "test", "./..."}); err != nil {
		t.Fatalf("base should pass the full suite: %v\n%s", err, out)
	}

	r.Write("pricing/pricing.go", pricingHead)
	if out, err := direct(t, r.Dir, []string{"go", "test", "./pricing"}); err != nil {
		t.Fatalf("pricing should still pass at head: %v\n%s", err, out)
	}
	if out, err := direct(t, r.Dir, []string{"go", "test", "./checkout"}); err == nil || !strings.Contains(out, "TestPayTenPercentOff") {
		t.Fatalf("checkout should fail at head: %v\n%s", err, out)
	}

	p, res := targetedOf(t, r)
	// Both tests reach Discount; the pricing one passes and the checkout one fails.
	if len(p.Targeted.Tests) != 2 || len(p.Targeted.Commands) != 2 {
		t.Fatalf("want the pricing and checkout tests targeted:\n%s", res.Stdout)
	}
	tt := p.Targeted.Tests[0]
	var chain []string
	for _, f := range tt.Path {
		chain = append(chain, f.Name)
	}
	if tt.Name != "TestPayTenPercentOff" || strings.Join(chain, ">") != "TestPayTenPercentOff>Pay>Total>Discount" {
		t.Fatalf("targeted %s via %v", tt.Name, chain)
	}
	const want = "go test ./checkout -run '^(TestPayTenPercentOff)$'"
	if tt.Command != want || p.Targeted.Commands[0].Command != want || tt.RunFrom != "." {
		t.Fatalf("command %q / %+v run_from %q", tt.Command, p.Targeted.Commands, tt.RunFrom)
	}

	// The text command, copied exactly from the output, through a shell.
	if !strings.Contains(r.Run("plan").Stdout, "`"+want+"`") {
		t.Fatalf("text lacks the command:\n%s", r.Run("plan").Stdout)
	}
	if out, err := sh(t, r.Dir, want); err == nil || !strings.Contains(out, "--- FAIL: TestPayTenPercentOff") {
		t.Fatalf("printed command should reproduce the failure: %v\n%s", err, out)
	}
	// The JSON argv, with no shell.
	if out, err := direct(t, r.Dir, tt.Argv); err == nil || !strings.Contains(out, "--- FAIL: TestPayTenPercentOff") {
		t.Fatalf("argv should reproduce the failure: %v\n%s", err, out)
	}
	if strings.Contains(r.Run("plan").Stdout, "passed") {
		t.Fatalf("the plan must not imply tests ran")
	}
}

func TestCommandsAreAnchoredGroupedAndRunFromModule(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("svc/go.mod", goMod)
	r.Write("svc/lib/lib.go", "package lib\n\nfunc F() int { return 1 }\n\nfunc G() int { return 2 }\n")
	r.Write("svc/lib/lib_test.go", "package lib\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { F() }\n\nfunc TestAB(t *testing.T) { G() }\n")
	r.Write("svc/lib/lib_x_test.go", "package lib_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/shop/lib\"\n)\n\nfunc TestExternal(t *testing.T) { lib.F(); lib.F() }\n\nfunc TestA2(t *testing.T) { lib.F() }\n")
	r.Commit("init")
	r.Write("svc/lib/lib.go", strings.Replace(mustRead(t, r, "svc/lib/lib.go"), "return 1", "return 3", 1))
	res := r.RunSub("svc", "plan", "--json")
	var p targetedJSON
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil {
		t.Fatalf("bad JSON: %v\n%s\n%s", err, res.Stdout, res.Stderr)
	}
	if len(p.Targeted.Commands) != 1 {
		t.Fatalf("want one command for the package directory:\n%s", res.Stdout)
	}
	c := p.Targeted.Commands[0]
	if c.Command != "go test ./lib -run '^(TestA|TestA2|TestExternal)$'" || c.RunFrom != "svc" {
		t.Fatalf("%+v", c)
	}
	if len(p.Targeted.Tests) != 3 {
		t.Fatalf("each test listed once: %s", res.Stdout)
	}
	out, err := sh(t, filepath.Join(r.Dir, "svc"), c.Command+" -v")
	if err != nil || !strings.Contains(out, "--- PASS: TestA ") || strings.Contains(out, "TestAB") || !strings.Contains(out, "--- PASS: TestExternal") {
		t.Fatalf("command must run exactly the named tests: %v\n%s", err, out)
	}
	if !strings.Contains(res.Stdout, `"run_from": "svc"`) {
		t.Fatalf("%s", res.Stdout)
	}
}

func TestTestOutsideImportsOfChangedPackageIsNotTargeted(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("store/store.go", "package store\n\ntype Disk struct{}\n\nfunc (Disk) Save(x int) int { return x }\n")
	r.Write("app/app.go", "package app\n\ntype Saver interface{ Save(int) int }\n\nvar Default Saver\n\nfunc Run() int { return Default.Save(1) }\n")
	r.Write("app/app_test.go", "package app_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/shop/app\"\n)\n\nfunc TestRun(t *testing.T) { app.Run() }\n")
	r.Write("wire/wire.go", "package wire\n\nimport (\n\t\"example.com/shop/app\"\n\t\"example.com/shop/store\"\n)\n\nfunc init() { app.Default = store.Disk{} }\n")
	r.Commit("init")
	r.Write("store/store.go", strings.Replace(mustRead(t, r, "store/store.go"), "return x", "return x + 1", 1))
	// Run can reach Save, but not in the program of TestRun, which has no wire.
	as, res := affectedOf(t, r)
	if find(as, "Run") == nil || find(as, "TestRun") != nil {
		t.Fatalf("want Run without TestRun: %+v\n%s", as, res.Stdout)
	}
	p, _ := targetedOf(t, r)
	if len(p.Targeted.Tests) != 0 || !strings.Contains(p.Targeted.Reason, "1 function(s) reach the change through calls, but none of them is a test") {
		t.Fatalf("%+v", p.Targeted)
	}
	r.Write("all/all_test.go", "package all\n\nimport (\n\t\"testing\"\n\n\t\"example.com/shop/app\"\n\t_ \"example.com/shop/wire\"\n)\n\nfunc TestAll(t *testing.T) { app.Run() }\n")
	r.Git("add", "all")
	r.Git("commit", "-q", "-m", "all")
	if p, _ = targetedOf(t, r); len(p.Targeted.Tests) != 1 || p.Targeted.Tests[0].Name != "TestAll" {
		t.Fatalf("want TestAll, which has wire: %+v", p.Targeted)
	}
}

func TestNoTargetedTestsAlwaysExplained(t *testing.T) {
	t.Parallel()
	base := func(t *testing.T) *testrepo.Repo {
		r := testrepo.New(t)
		r.Write("go.mod", goMod)
		r.Write("a/a.go", "package a\n\nconst K = 1\n\nfunc Lonely() int { return 1 }\n\nfunc Used() int { return 1 }\n")
		r.Write("b/b.go", "package b\n\nimport \"example.com/shop/a\"\n\nfunc Use() int { return a.Used() }\n")
		r.Commit("init")
		return r
	}
	for name, c := range map[string]struct{ edit, from, to, reason string }{
		"no callers":      {"a/a.go", "func Lonely() int { return 1 }", "func Lonely() int { return 2 }", "no other function in the module calls the changed function"},
		"callers no test": {"a/a.go", "func Used() int { return 1 }", "func Used() int { return 2 }", "1 function(s) reach the change through calls, but none of them is a test"},
		"no function":     {"a/a.go", "const K = 1", "const K = 1 // note", "no function changed"},
		"unreferenced":    {"a/a.go", "const K = 1", "const K = 2", "refers to a changed declaration"},
	} {
		t.Run(name, func(t *testing.T) {
			r := base(t)
			r.Write(c.edit, strings.Replace(mustRead(t, r, c.edit), c.from, c.to, 1))
			p, _ := targetedOf(t, r)
			if len(p.Targeted.Tests) != 0 || !strings.Contains(p.Targeted.Reason, c.reason) {
				t.Fatalf("json reason %q", p.Targeted.Reason)
			}
			if text := r.Run("plan").Stdout; !strings.Contains(text, "Targeted tests: none. "+p.Targeted.Reason) {
				t.Fatalf("text lacks the reason:\n%s", text)
			}
		})
	}
	t.Run("empty diff", func(t *testing.T) {
		r := base(t)
		p, _ := targetedOf(t, r)
		if p.Targeted.Reason != "" || strings.Contains(r.Run("plan").Stdout, "Targeted tests") {
			t.Fatalf("an empty diff needs no explanation: %+v", p.Targeted)
		}
	})
}

func TestManyTestsPutCommandsFirstAndKeepEveryTest(t *testing.T) {
	t.Parallel()
	var tests strings.Builder
	tests.WriteString("package lib\n\nimport \"testing\"\n\n")
	const n = 120
	for i := 0; i < n; i++ {
		fmt.Fprintf(&tests, "func TestN%03d(t *testing.T) { Wrap() }\n\n", i)
	}
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("lib/lib.go", "package lib\n\nfunc Core() int { return 1 }\n\nfunc Wrap() int { return Core() }\n\nfunc Helper() int { return Core() }\n")
	r.Write("lib/lib_test.go", tests.String())
	r.Commit("init")
	r.Write("lib/lib.go", strings.Replace(mustRead(t, r, "lib/lib.go"), "return 1", "return 2", 1))
	p, res := targetedOf(t, r)
	if len(p.Targeted.Tests) != n || len(p.Targeted.Commands) != 1 || len(p.Targeted.Commands[0].Tests) != n {
		t.Fatalf("want %d tests in one command, got %d tests, %d commands", n, len(p.Targeted.Tests), len(p.Targeted.Commands))
	}
	text := r.Run("plan").Stdout
	cmd := strings.Index(text, "Targeted tests: 120 (1 command")
	first := strings.Index(text, "lib.TestN000")
	other := strings.Index(text, "Other affected functions (2)")
	if cmd < 0 || first < cmd || other < first || strings.Count(text, "lib.TestN") != n {
		t.Fatalf("summary and commands must come first, every test listed once, other callers last (%d %d %d)", cmd, first, other)
	}
	if strings.Contains(text[:first], "TestN119") && !strings.Contains(text[cmd:first], "run `go test ./lib") {
		t.Fatal("command missing")
	}
	if text[other:] == "" || strings.Contains(text[other:], "TestN") {
		t.Fatalf("tests leaked into the other callers section")
	}
	_ = res
}

// The shortest path ends in store, which the test does not import. A longer one
// ends in deep, which it does: that change must still target the test.
func TestLongerPathToAnImportedChangeStillTargets(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("store/store.go", "package store\n\ntype Disk struct{}\n\nfunc (Disk) Save(x int) int { return x }\n")
	r.Write("deep/deep.go", "package deep\n\nfunc Bottom() int { return 1 }\n\nfunc Mid() int { return Bottom() }\n")
	r.Write("app/app.go", "package app\n\nimport \"example.com/shop/deep\"\n\ntype Saver interface{ Save(int) int }\n\nvar Default Saver\n\nfunc Run() int { return Default.Save(1) + deep.Mid() }\n")
	r.Write("app/app_test.go", "package app\n\nimport \"testing\"\n\nfunc TestRun(t *testing.T) { Run() }\n")
	r.Write("wire/wire.go", "package wire\n\nimport (\n\t\"example.com/shop/app\"\n\t\"example.com/shop/store\"\n)\n\nfunc init() { app.Default = store.Disk{} }\n")
	r.Commit("init")
	r.Write("store/store.go", strings.Replace(mustRead(t, r, "store/store.go"), "return x", "return x + 1", 1))
	r.Write("deep/deep.go", strings.Replace(mustRead(t, r, "deep/deep.go"), "return 1", "return 2", 1))
	p, res := targetedOf(t, r)
	if len(p.Targeted.Tests) != 1 || p.Targeted.Tests[0].Name != "TestRun" {
		t.Fatalf("%+v\n%s", p.Targeted, res.Stdout)
	}
	if path := p.Targeted.Tests[0].Path; path[len(path)-1].Name != "Bottom" {
		t.Fatalf("path must end at the imported change: %+v", path)
	}
}

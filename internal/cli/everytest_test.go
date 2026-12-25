package cli_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

// ran runs every targeted command with -v and returns the names that really
// executed (--- PASS or --- FAIL lines), proving the command selects them.
func ran(t *testing.T, r *testrepo.Repo, p targetedJSON) []string {
	t.Helper()
	var out []string
	for _, c := range p.Targeted.Commands {
		o, err := sh(t, filepath.Join(r.Dir, c.RunFrom), c.Command+" -v")
		if err != nil {
			t.Fatalf("%s: %v\n%s", c.Command, err, o)
		}
		for _, l := range strings.Split(o, "\n") {
			if rest, ok := strings.CutPrefix(l, "--- PASS: "); ok {
				out = append(out, strings.Fields(rest)[0])
			}
		}
	}
	slices.Sort(out)
	return out
}

func commandsOf(p targetedJSON) []string {
	var out []string
	for _, c := range p.Targeted.Commands {
		out = append(out, c.Command)
	}
	return out
}

func targetedNames(p targetedJSON) []string {
	var out []string
	for _, tt := range p.Targeted.Tests {
		out = append(out, tt.Name)
	}
	slices.Sort(out)
	return out
}

func edit(t *testing.T, r *testrepo.Repo, rel, from, to string) {
	t.Helper()
	s := mustRead(t, r, rel)
	if !strings.Contains(s, from) {
		t.Fatalf("%s lacks %q", rel, from)
	}
	r.Write(rel, strings.Replace(s, from, to, 1))
}

func TestCallOnlyInsideSubtestTargetsTheTopLevelTestAndItRuns(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("lib/lib.go", "package lib\n\nfunc Core() int { return 1 }\n")
	r.Write("lib/lib_test.go", "package lib\n\nimport \"testing\"\n\nfunc TestTable(t *testing.T) {\n\tfor _, n := range []string{\"a\", \"b\"} {\n\t\tt.Run(n, func(t *testing.T) {\n\t\t\tt.Run(\"deep\", func(t *testing.T) { Core() })\n\t\t})\n\t}\n}\n")
	r.Commit("init")
	edit(t, r, "lib/lib.go", "return 1", "return 2")
	p, res := targetedOf(t, r)
	if !slices.Equal(targetedNames(p), []string{"TestTable"}) || strings.Contains(res.Stdout, "$1") {
		t.Fatalf("want only TestTable, never a generated name:\n%s", res.Stdout)
	}
	o, err := sh(t, r.Dir, p.Targeted.Commands[0].Command+" -v")
	if err != nil || !strings.Contains(o, "--- PASS: TestTable/a/deep") || !strings.Contains(o, "--- PASS: TestTable/b/deep") {
		t.Fatalf("the command must execute the test and its subtests: %v\n%s", err, o)
	}
}

// Every kind of function in one package, all calling Core. The plan must target
// what `go test -list` says go runs, minus benchmarks, and the printed commands
// must execute each of them.
func TestTargetsWhatGoTestRunsAndExecutesIt(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("lib/lib.go", "package lib\n\nfunc Core() int { return 1 }\n")
	r.Write("lib/lib_test.go", `package lib

import (
	"fmt"
	"testing"
)

func Test(t *testing.T)    { Core() }
func TestA(t *testing.T)   { Core() }
func Test_b(t *testing.T)  { Core() }
func TestMain(m *testing.M) { Core(); m.Run() }

func BenchmarkB(b *testing.B) { Core() }

func FuzzF(f *testing.F) {
	f.Add(1)
	f.Fuzz(func(t *testing.T, n int) { Core() })
}

func ExampleCore() {
	fmt.Println(Core())
	// Output: 2
}

func ExampleCore_empty() {
	Core()
	// Output:
}

func ExampleCore_unordered() {
	fmt.Println(Core())
	// Unordered output: 2
}

func ExampleCore_noOutput() { fmt.Println(Core()) }

func ExampleCore_notOutput() {
	fmt.Println(Core())
	// not an output comment
}
`)
	r.Commit("init")
	edit(t, r, "lib/lib.go", "return 1", "return 2")
	list, err := sh(t, r.Dir, "go test -list . ./lib")
	if err != nil {
		t.Fatalf("%v\n%s", err, list)
	}
	var want []string
	for _, l := range strings.Fields(list) {
		if l != "ok" && !strings.HasPrefix(l, "Benchmark") && !strings.HasPrefix(l, "example.com") && !strings.HasSuffix(l, "s") {
			want = append(want, l)
		}
	}
	slices.Sort(want)
	p, res := targetedOf(t, r)
	got := targetedNames(p)
	if !slices.Equal(got, want) || len(want) != 7 {
		t.Fatalf("targeted %v, go test -list runs %v\n%s", got, want, res.Stdout)
	}
	if ex := ran(t, r, p); !slices.Equal(ex, want) {
		t.Fatalf("the printed command executed %v, want %v", ex, want)
	}
	// The two examples go only compiles are not targeted, not gaps, and still listed.
	f, fres := full(t, r)
	if len(f.Gaps) != 0 || fres.Code != 0 || !strings.Contains(r.Run("plan").Stdout, "ExampleCore_noOutput  lib/lib_test.go") {
		t.Fatalf("exit %d gaps %+v", fres.Code, f.Gaps)
	}
}

// Names the go command rejects: checked against `go test -list`, vet off because
// vet would fail the build over the malformed names.
func TestNameAndSignatureRulesMatchTheGoCommand(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("lib/lib.go", "package lib\n\nfunc Core() int { return 1 }\n")
	r.Write("lib/lib_test.go", `package lib

import "testing"

func Testify(t *testing.T)        { Core() }
func Fuzzy(f *testing.F)          { Core() }
func Test(t *testing.T)           { Core() }
func Test1(t *testing.T)          { Core() }
func TestAlias(t *testing.T)      { Core() }
func (T) TestMethod(t *testing.T) { Core() }

type T struct{}

func helper(t *testing.T) { Core() }
`)
	r.Write("lib/other.go", "package lib\n\nimport \"testing\"\n\nfunc TestNotInATestFile(t *testing.T) { Core() }\n")
	r.Commit("init")
	edit(t, r, "lib/lib.go", "return 1", "return 2")
	list, _ := sh(t, r.Dir, "go test -vet=off -list . ./lib")
	p, _ := targetedOf(t, r)
	if got := targetedNames(p); !slices.Equal(got, []string{"Test", "Test1", "TestAlias"}) || strings.Contains(list, "Testify") || !strings.Contains(list, "Test1") {
		t.Fatalf("targeted %v; go test -list says:\n%s", got, list)
	}
}

func libRepo(t *testing.T) *testrepo.Repo {
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("lib/lib.go", "package lib\n\nfunc Core() int { return 1 }\n")
	r.Write("lib/lib_test.go", "package lib\n\nimport \"testing\"\n\nfunc TestTable(t *testing.T) {\n\tt.Run(\"one\", func(t *testing.T) {\n\t\tif Core() != 1 {\n\t\t\tt.Fatal(\"bad\")\n\t\t}\n\t})\n}\n\nfunc TestOther(t *testing.T) { Core() }\n")
	r.Write("lib/lib_x_test.go", "package lib_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/shop/lib\"\n)\n\nfunc TestExternal(t *testing.T) {\n\tif lib.Core() != 1 {\n\t\tt.Fatal(\"bad\")\n\t}\n}\n")
	r.Commit("init")
	return r
}

func TestEditedTestIsTargetedDirectlyWithAOneFramePath(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ file, from, to, test string }{
		"only inside a t.Run closure": {"lib/lib_test.go", `t.Fatal("bad")`, `t.Fatal("worse")`, "TestTable"},
		"external test package":       {"lib/lib_x_test.go", `t.Fatal("bad")`, `t.Fatal("worse")`, "TestExternal"},
	} {
		t.Run(name, func(t *testing.T) {
			r := libRepo(t)
			edit(t, r, c.file, c.from, c.to)
			p, res := targetedOf(t, r)
			if got := targetedNames(p); !slices.Equal(got, []string{c.test}) {
				t.Fatalf("want only %s: %v\n%s", c.test, got, res.Stdout)
			}
			if tt := p.Targeted.Tests[0]; len(tt.Path) != 1 || tt.Path[0].Name != c.test || tt.Path[0].File != c.file || tt.Path[0].Line == 0 {
				t.Fatalf("want a one-frame path: %+v", tt.Path)
			}
			if got := ran(t, r, p); !slices.Equal(got, []string{c.test}) {
				t.Fatalf("the command executed %v", got)
			}
			if !strings.Contains(r.Run("plan").Stdout, c.test) {
				t.Fatal("text lacks the test")
			}
		})
	}
}

func TestNewTestFileIsTargetedDirectly(t *testing.T) {
	t.Parallel()
	r := libRepo(t)
	r.Write("lib/new_test.go", "package lib_test\n\nimport \"testing\"\n\nfunc TestBrandNew(t *testing.T) {}\n\nfunc helperOnly(t *testing.T) {}\n")
	p, res := targetedOf(t, r)
	if got := targetedNames(p); !slices.Equal(got, []string{"TestBrandNew"}) {
		t.Fatalf("%v\n%s", got, res.Stdout)
	}
	if got := ran(t, r, p); !slices.Equal(got, []string{"TestBrandNew"}) {
		t.Fatalf("executed %v", got)
	}
}

func TestEditedTestHelperTargetsItsTests(t *testing.T) {
	t.Parallel()
	r := libRepo(t)
	r.Write("lib/lib_test.go", mustRead(t, r, "lib/lib_test.go")+"\nfunc check(t *testing.T) { Core() }\n\nfunc TestUsesHelper(t *testing.T) { check(t) }\n")
	r.Commit("helper")
	edit(t, r, "lib/lib_test.go", "func check(t *testing.T) { Core() }", "func check(t *testing.T) { Core(); Core() }")
	p, _ := targetedOf(t, r)
	if got := targetedNames(p); !slices.Equal(got, []string{"TestUsesHelper"}) {
		t.Fatalf("%v", got)
	}
	if got := ran(t, r, p); !slices.Equal(got, []string{"TestUsesHelper"}) {
		t.Fatalf("executed %v", got)
	}
}

func TestExampleOutputCommentIsPartOfTheTest(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("lib/lib.go", "package lib\n\nfunc Core() int { return 1 }\n")
	r.Write("lib/lib_test.go", "package lib\n\nimport \"fmt\"\n\nfunc ExampleCore() {\n\tfmt.Println(Core())\n\t// Output: 1\n}\n")
	r.Commit("init")

	edit(t, r, "lib/lib_test.go", "// Output: 1", "// Output: 2")
	p, res := targetedOf(t, r)
	if got := targetedNames(p); !slices.Equal(got, []string{"ExampleCore"}) {
		t.Fatalf("%v\n%s", got, res.Stdout)
	}
	// It runs, and fails: the edit made the expected output wrong.
	if o, err := sh(t, r.Dir, p.Targeted.Commands[0].Command+" -v"); err == nil || !strings.Contains(o, "--- FAIL: ExampleCore") {
		t.Fatalf("the command must execute the example: %v\n%s", err, o)
	}

	// Turning the comment into prose leaves an example go test never runs: a gap, not a target.
	edit(t, r, "lib/lib_test.go", "// Output: 2", "// done")
	p, res = targetedOf(t, r)
	f, fres := full(t, r)
	if len(p.Targeted.Tests) != 0 || p.Targeted.Reason == "" || fres.Code != 3 || len(f.Gaps) != 1 || f.Gaps[0].Kind != "compile_only" || f.Gaps[0].File != "lib/lib_test.go" {
		t.Fatalf("%+v\n%s", p.Targeted, res.Stdout)
	}
	if !strings.Contains(r.Run("plan").Stdout, "ExampleCore has no // Output: comment") {
		t.Fatal("text must say why the example is not targeted")
	}
}

func TestDeletedTestIsNeverRecommended(t *testing.T) {
	t.Parallel()
	r := libRepo(t)
	// TestOther goes away while the function it called changes.
	edit(t, r, "lib/lib_test.go", "\nfunc TestOther(t *testing.T) { Core() }\n", "")
	edit(t, r, "lib/lib.go", "return 1", "return 1 + 0")
	p, res := targetedOf(t, r)
	// The plan names the removed test, but only as removed: never as affected or in a command.
	if as, _ := affectedOf(t, r); find(as, "TestOther") != nil || strings.Contains(strings.Join(commandsOf(p), "\n"), "TestOther") {
		t.Fatalf("a deleted test must not be recommended:\n%s", res.Stdout)
	}
	if got := targetedNames(p); !slices.Equal(got, []string{"TestExternal", "TestTable"}) {
		t.Fatalf("%v", got)
	}
	// Deleting a test alone targets nothing, and says so: the test is removed, not a gap.
	r2 := libRepo(t)
	edit(t, r2, "lib/lib_test.go", "\nfunc TestOther(t *testing.T) { Core() }\n", "")
	p, res = targetedOf(t, r2)
	text := r2.Run("plan").Stdout
	if as, _ := affectedOf(t, r2); len(p.Targeted.Tests) != 0 || len(as) != 0 || strings.Contains(text, "-run") || res.Code != 0 || p.Targeted.Reason == "" {
		t.Fatalf("exit %d\n%s", res.Code, res.Stdout)
	}
	if !strings.Contains(p.Targeted.Reason, "TestOther") || !strings.Contains(text, "no longer run at head, not recommended") {
		t.Fatalf("the plan must name the deleted test:\n%s", res.Stdout)
	}
}

// A method called by reflection (testify suites) cannot be traced to its test.
func TestSuiteMethodWithoutAStaticCallerKeepsTheExplanation(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("lib/lib.go", "package lib\n\nfunc Core() int { return 1 }\n")
	r.Write("lib/lib_test.go", "package lib\n\nimport (\n\t\"reflect\"\n\t\"testing\"\n)\n\ntype suite struct{}\n\nfunc (suite) TestCore(t *testing.T) { Core() }\n\nfunc TestSuite(t *testing.T) {\n\treflect.ValueOf(suite{}).MethodByName(\"TestCore\").Call([]reflect.Value{reflect.ValueOf(t)})\n}\n")
	r.Commit("init")
	edit(t, r, "lib/lib_test.go", "func (suite) TestCore(t *testing.T) { Core() }", "func (suite) TestCore(t *testing.T) { Core(); Core() }")
	p, _ := targetedOf(t, r)
	if len(p.Targeted.Tests) != 0 || !strings.Contains(p.Targeted.Reason, "no other function in the module calls the changed function") {
		t.Fatalf("%+v", p.Targeted)
	}
}

// Shared code calls back into one test's closure. Other tests that use the same
// shared code must not be linked to the change through that test.
func TestOtherTestsAreNotReachedThroughATest(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nfunc Each(f func() int) int { return f() }\n\nfunc Changed() int { return 1 }\n")
	r.Write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestUses(t *testing.T) { Each(func() int { return Changed() }) }\n\nfunc TestUnrelated(t *testing.T) { Each(func() int { return 7 }) }\n")
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(mustRead(t, r, "a/a.go"), "return 1", "return 2", 1))
	p, res := targetedOf(t, r)
	if len(p.Targeted.Tests) != 1 || p.Targeted.Tests[0].Name != "TestUses" {
		t.Fatalf("%+v\n%s", p.Targeted.Tests, res.Stdout)
	}
	// Editing a test affects that test only.
	r.Commit("change")
	r.Write("a/a_test.go", strings.Replace(mustRead(t, r, "a/a_test.go"), "return 7", "return 8", 1))
	if p, res = targetedOf(t, r); len(p.Targeted.Tests) != 1 || p.Targeted.Tests[0].Name != "TestUnrelated" {
		t.Fatalf("%+v\n%s", p.Targeted.Tests, res.Stdout)
	}
}

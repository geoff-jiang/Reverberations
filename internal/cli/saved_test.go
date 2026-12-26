package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

const again = "nothing has changed since the last plan"

// saving is a repository with a change, and a command that keeps plans in a
// directory of the test.
func saving(t *testing.T) (*testrepo.Repo, func(env []string, args ...string) testrepo.Result) {
	t.Helper()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write(".gitignore", "gen.go\nnew/\n")
	r.Write("a/a.go", "package a\n\nfunc A() int { return gen() }\n")
	r.Write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { A() }\n\nfunc TestB(t *testing.T) {}\n")
	r.Commit("init")
	r.Write("a/gen.go", "package a\n\nfunc gen() int { return 1 }\n")
	r.Write("a/a.go", "package a\n\nfunc A() int { return gen() + 1 }\n")
	plans := "REVERBERATIONS_CACHE=" + filepath.Join(t.TempDir(), "plans")
	return r, func(env []string, args ...string) testrepo.Result {
		t.Helper()
		res, _ := runWith(t, r, ".", append([]string{plans}, env...), args...)
		return res
	}
}

func TestTheLastPlanIsUsedAgain(t *testing.T) {
	t.Parallel()
	r, cli := saving(t)
	before := r.Snapshot()
	first := cli(nil, "plan", "--json")
	if first.Code != 0 || strings.Contains(first.Stderr, again) {
		t.Fatalf("exit %d\n%s%s", first.Code, first.Stdout, first.Stderr)
	}
	// Byte for byte, the time of the analysis included.
	if second := cli(nil, "plan", "--json"); second.Stdout != first.Stdout || second.Code != first.Code || !strings.Contains(second.Stderr, again) {
		t.Errorf("exit %d\n%s\nwant\n%s\n%s", second.Code, second.Stdout, first.Stdout, second.Stderr)
	}
	if res := cli(nil, "run"); res.Code != 0 || !strings.Contains(res.Stdout, "Result: passed, 1 passed") || !strings.Contains(res.Stderr, again) {
		t.Errorf("exit %d\n%s%s", res.Code, res.Stdout, res.Stderr)
	}
	if res := cli([]string{"REVERBERATIONS_CACHE=off"}, "plan"); res.Code != 0 || strings.Contains(res.Stderr, again) {
		t.Errorf("off: exit %d\n%s", res.Code, res.Stderr)
	}
	if r.Snapshot() != before {
		t.Error("the repository changed")
	}
}

// Whatever a plan depends on, a change to it must lead to a new plan.
func TestAnyDifferenceLeadsToANewPlan(t *testing.T) {
	t.Parallel()
	const callsA = "package a\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) { A() }\n"
	for name, c := range map[string]struct {
		change func(r *testrepo.Repo)
		env    []string
		args   []string
		says   string // in the new plan
	}{
		"an edit": {change: func(r *testrepo.Repo) { r.Write("a/a_test.go", callsA) }, says: "TestNew"},
		"an ignored file": {change: func(r *testrepo.Repo) {
			r.Write("a/gen.go", "package a\n\nfunc gen() int { return 1 }\n\nfunc init() { A() }\n")
		}, says: "a.init"},
		"a new ignored file": {change: func(r *testrepo.Repo) { r.Write(".git/info/exclude", "x_test.go\n"); r.Write("a/x_test.go", callsA) }, says: "TestNew"},
		"a new ignored directory": {change: func(r *testrepo.Repo) {
			r.Write("new/x_test.go", "package x\n\nimport (\n\t\"testing\"\n\n\t\"example.com/shop/a\"\n)\n\nfunc TestNew(t *testing.T) { a.A() }\n")
		}, says: "TestNew"},
		"a file that is not Go": {change: func(r *testrepo.Repo) { r.Write("prices.csv", "1\n") }, says: "prices.csv"},
		"a commit":              {change: func(r *testrepo.Repo) { r.Commit("more") }, says: "no changes"},
		"another base":          {args: []string{"--base", "HEAD~0"}, says: "HEAD~0"},
		"a build tag":           {env: []string{"GOFLAGS=-tags=x"}, says: "TestA"},
		"a module file":         {change: func(r *testrepo.Repo) { r.Write("go.mod", goMod+"// edited\n") }, says: "go.mod"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, cli := saving(t)
			cli(nil, "plan")
			if res := cli(nil, "plan"); !strings.Contains(res.Stderr, again) {
				t.Fatalf("the plan was not saved: %s", res.Stderr)
			}
			if c.change != nil {
				c.change(r)
			}
			res := cli(c.env, append([]string{"plan"}, c.args...)...)
			if strings.Contains(res.Stderr, again) || !strings.Contains(strings.ToLower(res.Stdout), strings.ToLower(c.says)) {
				t.Errorf("want a new plan with %q:\n%s%s", c.says, res.Stdout, res.Stderr)
			}
		})
	}
}

// What is wrong with a module that does not load, such as a missing download,
// need not be in its files. A saved plan would keep the problem.
func TestAPlanWithLoadProblemsIsNotKept(t *testing.T) {
	t.Parallel()
	r, cli := saving(t)
	r.Remove("a/gen.go")
	for range 2 {
		if res := cli(nil, "plan"); res.Code != 3 || strings.Contains(res.Stderr, again) {
			t.Errorf("exit %d\n%s", res.Code, res.Stderr)
		}
	}
}

func TestDamagedOrUnwritablePlansDoNotMatter(t *testing.T) {
	t.Parallel()
	_, cli := saving(t)
	dir := filepath.Join(t.TempDir(), "plans")
	env := []string{"REVERBERATIONS_CACHE=" + dir}
	cli(env, "plan")
	kept, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(kept) != 1 {
		t.Fatalf("files: %v", kept)
	}
	if st, err := os.Stat(kept[0]); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", st.Mode(), err)
	}
	if err := os.WriteFile(kept[0], []byte(`{"Plan":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := cli(env, "plan"); res.Code != 0 || strings.Contains(res.Stderr, again) || !strings.Contains(res.Stdout, "TestA") {
		t.Errorf("damaged: exit %d\n%s%s", res.Code, res.Stdout, res.Stderr)
	}
	if res := cli([]string{"REVERBERATIONS_CACHE=" + os.DevNull + "/x"}, "plan"); res.Code != 0 || !strings.Contains(res.Stdout, "TestA") {
		t.Errorf("unwritable: exit %d\n%s%s", res.Code, res.Stdout, res.Stderr)
	}
}

func TestMCPRunsThePlanItShowed(t *testing.T) {
	t.Parallel()
	r, _ := saving(t)
	dir := filepath.Join(t.TempDir(), "plans")
	c := clientOf(t, r.Command([]string{"REVERBERATIONS_CACHE=" + dir}, "mcp"))
	if text, failed := ask(t, c, "plan_tests", nil); failed {
		t.Fatal(text)
	}
	planned := func() os.FileInfo {
		kept, _ := filepath.Glob(filepath.Join(dir, "*"))
		if len(kept) != 1 {
			t.Fatalf("files: %v", kept)
		}
		st, err := os.Stat(kept[0])
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	first := planned()
	if text, failed := ask(t, c, "run_tests", nil); failed || !strings.Contains(text, `"result": "passed"`) {
		t.Errorf("%v %s", failed, text)
	}
	if !os.SameFile(first, planned()) {
		t.Error("run_tests made a new plan")
	}
	r.Write("a/a.go", "package a\n\nfunc A() int { return gen() + 2 }\n")
	if text, failed := ask(t, c, "run_tests", nil); failed || !strings.Contains(text, `"result": "passed"`) {
		t.Errorf("%v %s", failed, text)
	}
	if os.SameFile(first, planned()) {
		t.Error("run_tests used the plan of the old code")
	}
}

package cli_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// The same for modules that are put together in less common ways. Each one
// starts with a saved plan that is right, and then changes something that only
// the analysis can see.
func TestAnyDifferenceInUnusualModulesLeadsToANewPlan(t *testing.T) {
	t.Parallel()
	const (
		callsA  = "package x\n\nimport (\n\t\"testing\"\n\n\t\"example.com/shop/a\"\n)\n\nfunc TestNew(t *testing.T) { a.A() }\n"
		picks   = "package v\n\ntype I interface{ M() }\n\ntype own struct{}\n\nfunc (own) M() {}\n\nfunc Pick(x I) I { return own{} }\n"
		usesV   = "package a\n\nimport \"example.com/v\"\n\ntype T struct{}\n\nfunc (T) M() { A() }\n\nfunc Use() { v.Pick(T{}).M() }\n"
		testUse = "package a\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) { Use() }\n"
	)
	for name, c := range map[string]struct {
		before func(r *testrepo.Repo, outside string) // before the first plan
		change func(r *testrepo.Repo, outside string)
		env    []string
		says   string // in the new plan only
		not    string // in the first plan only
	}{
		"the target of a link": {
			before: func(r *testrepo.Repo, outside string) {
				write(t, filepath.Join(outside, "h.go"), "package a\n\nfunc H() int { return 1 }\n")
				if err := os.Symlink(filepath.Join(outside, "h.go"), filepath.Join(r.Dir, "a", "h.go")); err != nil {
					t.Fatal(err)
				}
				r.Write("a/h_test.go", "package a\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) { H() }\n")
			},
			change: func(r *testrepo.Repo, outside string) {
				write(t, filepath.Join(outside, "h.go"), "package a\n\nfunc H() int { return A() }\n")
			},
			says: "TestNew",
		},
		"an ignored vendor directory": {
			before: func(r *testrepo.Repo, _ string) {
				r.Write(".git/info/exclude", "vendor/\n")
				r.Write("go.mod", goMod+"\nrequire example.com/v v1.0.0\n")
				r.Write("vendor/modules.txt", "# example.com/v v1.0.0\n## explicit\nexample.com/v\n")
				r.Write("vendor/example.com/v/v.go", picks)
				r.Write("a/use.go", usesV)
				r.Write("a/use_test.go", testUse)
			},
			change: func(r *testrepo.Repo, _ string) {
				r.Write("vendor/example.com/v/v.go", strings.Replace(picks, "return own{}", "return x", 1))
			},
			says: "TestNew",
		},
		"a module file of the workspace": {
			before: func(r *testrepo.Repo, outside string) {
				write(t, filepath.Join(outside, "other", "go.mod"), "module example.com/other\n\ngo 1.25\n")
				write(t, filepath.Join(outside, "go.work"), "go 1.25\n\nuse (\n\t"+r.Dir+"\n\t./other\n)\n")
			},
			change: func(r *testrepo.Repo, outside string) {
				write(t, filepath.Join(outside, "other", "go.mod"), "module example.com/other\n\ngo 1.25\n\nrequire example.com/v v1.0.0\n")
			},
			env: []string{"GOWORK=OUTSIDE/go.work"},
		},
		"a module file of a replacement": {
			before: func(r *testrepo.Repo, outside string) {
				write(t, filepath.Join(outside, "go.mod"), "module example.com/v\n\ngo 1.25\n")
				r.Write("go.mod", goMod+"\nrequire example.com/v v1.0.0\n\nreplace example.com/v => "+outside+"\n")
			},
			change: func(r *testrepo.Repo, outside string) {
				write(t, filepath.Join(outside, "go.mod"), "module example.com/v\n\ngo 1.25\n\nrequire example.com/w v1.0.0\n")
			},
		},
		"an ignored module file": {
			before: func(r *testrepo.Repo, _ string) {
				r.Write(".git/info/exclude", "go.mod\n")
				r.Write("sub/x_test.go", callsA)
			},
			change: func(r *testrepo.Repo, _ string) { r.Write("sub/go.mod", "module example.com/sub\n\ngo 1.25\n") },
			not:    "TestNew",
		},
		"an ignored directory without a file for this build": {
			before: func(r *testrepo.Repo, _ string) { r.Write("new/sub/x_test.go", "//go:build other\n\n"+callsA) },
			change: func(r *testrepo.Repo, _ string) { r.Write("new/sub/x_test.go", callsA) },
			says:   "TestNew",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, cli := saving(t)
			outside, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			for i := range c.env {
				c.env[i] = strings.Replace(c.env[i], "OUTSIDE", outside, 1)
			}
			c.before(r, outside)
			r.Git("add", "-A", ":!a/a.go")
			r.Git("commit", "-q", "--allow-empty", "-m", "setup")
			first := cli(c.env, "plan")
			if c.says != "" && strings.Contains(first.Stdout, c.says) || !strings.Contains(first.Stdout, c.not) {
				t.Fatalf("the first plan:\n%s%s", first.Stdout, first.Stderr)
			}
			if res := cli(c.env, "plan"); !strings.Contains(res.Stderr, again) {
				t.Fatalf("the plan was not saved: %s%s", res.Stdout, res.Stderr)
			}
			c.change(r, outside)
			res := cli(c.env, "plan")
			fresh := cli(append([]string{"REVERBERATIONS_CACHE=off"}, c.env...), "plan")
			if strings.Contains(res.Stderr, again) || res.Stdout != fresh.Stdout {
				t.Errorf("got\n%s%s\nwant\n%s", res.Stdout, res.Stderr, fresh.Stdout)
			}
			if !strings.Contains(fresh.Stdout, c.says) || c.not != "" && strings.Contains(fresh.Stdout, c.not) {
				t.Errorf("the change makes no difference:\n%s", fresh.Stdout)
			}
		})
	}
}

func write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The file that plan writes to shows in that plan, and must not in the next.
func TestAPlanWrittenToAFileInTheRepository(t *testing.T) {
	t.Parallel()
	r, _ := saving(t)
	plans := []string{"REVERBERATIONS_CACHE=" + filepath.Join(t.TempDir(), "plans")}
	out, err := os.Create(filepath.Join(r.Dir, "out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := r.Command(plans, "plan")
	cmd.Stdout = out
	_ = cmd.Run() // out.txt is a new file that the plan cannot connect to tests
	out.Close()
	r.Remove("out.txt")
	if res, _ := runWith(t, r, ".", plans, "plan"); res.Code != 0 || strings.Contains(res.Stdout, "out.txt") {
		t.Errorf("exit %d\n%s%s", res.Code, res.Stdout, res.Stderr)
	}
}

// A server that was started before an update still runs the old program, whose
// plans are not those of the new one.
func TestPlansOfAnotherProgramAreNotUsed(t *testing.T) {
	t.Parallel()
	r, _ := saving(t)
	plans := []string{"REVERBERATIONS_CACHE=" + filepath.Join(t.TempDir(), "plans")}
	server := r.Command(plans, "mcp")
	b, err := os.ReadFile(server.Path)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "reverberations")
	install := func() {
		t.Helper()
		if err := errors.Join(os.WriteFile(bin+".new", b, 0o755), os.Rename(bin+".new", bin)); err != nil {
			t.Fatal(err)
		}
	}
	install()
	server.Path = bin
	c := clientOf(t, server)
	time.Sleep(20 * time.Millisecond) // for another modification time
	install()
	if text, failed := ask(t, c, "plan_tests", nil); failed {
		t.Fatal(text)
	}
	updated := r.Command(plans, "plan")
	updated.Path = bin
	if out, err := updated.CombinedOutput(); err != nil || strings.Contains(string(out), again) {
		t.Errorf("%v\n%s", err, out)
	}
}

// Old plans are removed, and nothing else that is in the directory.
func TestOnlyOldPlansAreRemoved(t *testing.T) {
	t.Parallel()
	_, cli := saving(t)
	dir := t.TempDir()
	const plan = "plan-0123456789abcdef0123456789abcdef.json"
	mine := []string{"plan-2025.md", "plan-2025.json", "xplan-0123456789abcdef0123456789abcdef.json"}
	for _, f := range append([]string{plan, plan + ".123"}, mine...) {
		write(t, filepath.Join(dir, f), "x")
	}
	if err := os.Mkdir(filepath.Join(dir, "plan-empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	mine = append(mine, "plan-empty")
	all, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, f := range all {
		if err := os.Chtimes(f, time.Now(), time.Now().AddDate(0, 0, -60)); err != nil {
			t.Fatal(err)
		}
	}
	cli([]string{"REVERBERATIONS_CACHE=" + dir}, "plan")
	for _, f := range mine {
		if _, err := os.Lstat(filepath.Join(dir, f)); err != nil {
			t.Error(err)
		}
	}
	for _, f := range []string{plan, plan + ".123"} {
		if _, err := os.Lstat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s is still there", f)
		}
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

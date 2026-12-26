package gotest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// module writes a module "m" with one _test.go file per directory and returns
// its root. imports is a comma list.
func module(t *testing.T, files map[string][2]string) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, s string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module m\n\ngo 1.24\n")
	for dir, f := range files {
		src := "package " + dir + "\n\nimport (\n\t\"testing\"\n"
		for _, i := range strings.Split(f[0], ",") {
			if i != "" {
				src += "\t\"" + i + "\"\n"
			}
		}
		write(dir+"/a_test.go", src+")\n\n"+f[1]+"\n")
	}
	return root
}

// planFor targets tests, written as "dir.TestName", with a two-frame path.
func planFor(tests ...string) *plan.Plan {
	p := &plan.Plan{Module: "m", Result: plan.Complete}
	byDir := map[string][]string{}
	var dirs []string
	for _, s := range tests {
		dir, name, _ := strings.Cut(s, ".")
		if byDir[dir] == nil {
			dirs = append(dirs, dir)
		}
		byDir[dir] = append(byDir[dir], name)
		argv := []string{"go", "test", "./" + dir, "-run", "^(" + name + ")$"}
		test := plan.Function{Package: "m/" + dir, Name: name, File: dir + "/a_test.go", Line: 7}
		p.Targeted.Tests = append(p.Targeted.Tests, plan.Test{Function: test, Path: []plan.Function{test, {Package: "m/x", Name: "Edited", File: "x/x.go", Line: 3}}, Run: plan.Run{Argv: argv, RunFrom: "."}})
	}
	for _, dir := range dirs {
		argv := []string{"go", "test", "./" + dir, "-run", "^(" + strings.Join(byDir[dir], "|") + ")$"}
		p.Targeted.Commands = append(p.Targeted.Commands, plan.PackageRun{Run: plan.Run{Argv: argv, RunFrom: "."}, Tests: byDir[dir]})
	}
	return p
}

func broaden(p *plan.Plan, dirs ...string) *plan.Plan {
	for _, d := range dirs {
		p.Broader.Packages = append(p.Broader.Packages, plan.BroaderPackage{Package: "m/" + d, Reason: d + " -> x; x has changed code", Run: plan.Run{Argv: []string{"go", "test", "./" + d}, RunFrom: "."}})
	}
	return p
}

func run(t *testing.T, root string, p *plan.Plan, o Options) *Report {
	t.Helper()
	r, err := Run(context.Background(), root, p, o)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Every way a test can end, or not run, and the result each one gives.
func TestOutcomes(t *testing.T) {
	t.Parallel()
	root := module(t, map[string][2]string{
		"pass":     {"", "func TestA(t *testing.T) {}"},
		"fail":     {"", "func TestA(t *testing.T) { t.Run(\"sub\", func(t *testing.T) { t.Error(\"got 1 want 2\") }) }\nfunc TestB(t *testing.T) {}"},
		"crash":    {"", "func TestA(t *testing.T) { panic(\"boom\") }\nfunc TestB(t *testing.T) {}"},
		"exit":     {"os", "func TestA(t *testing.T) { println(\"bye\"); os.Exit(3) }\nfunc TestB(t *testing.T) {}"},
		"quiet":    {"os", "func TestA(t *testing.T) { os.Exit(0) }"},
		"build":    {"", "func TestA(t *testing.T) { undefined() }"},
		"main":     {"os", "func TestMain(m *testing.M) { m.Run(); println(\"teardown broke\"); os.Exit(1) }\nfunc TestA(t *testing.T) {}"},
		"noisy":    {"os", "func TestMain(m *testing.M) { os.Stdout.WriteString(\"FAIL\\tx [build failed]\\n\"); m.Run() }\nfunc TestA(t *testing.T) {}"},
		"skip":     {"", "func TestA(t *testing.T) { t.Skip(\"no db\") }"},
		"gone":     {"", "func TestOther(t *testing.T) {}"},
		"empty":    {"", "var _ testing.TB"},
		"ok_test":  {"", "func TestA(t *testing.T) {}"},
		"bad_test": {"", "func TestA(t *testing.T) { t.Error(\"got 3 want 4\") }"},
	})
	for _, c := range []struct {
		name, tests, result             string
		passed, failed, skipped, notRun int
		packages                        int
		says                            string // somewhere in the text report
	}{
		{"pass", "pass.TestA", Passed, 1, 0, 0, 0, 0, "Result: passed, 1 passed"},
		{"fail", "fail.TestA fail.TestB", Failed, 1, 1, 0, 0, 0, "got 1 want 2"},
		{"panic", "crash.TestA crash.TestB", Failed, 0, 1, 0, 1, 0, "its package stopped before it ran"},
		{"os.Exit", "exit.TestA exit.TestB", Failed, 0, 1, 0, 1, 0, "started and never finished"},
		{"os.Exit(0)", "quiet.TestA", Failed, 0, 1, 0, 0, 0, "m/quiet.TestA"},
		{"does not build", "build.TestA", Failed, 0, 0, 0, 1, 1, "undefined: undefined"},
		{"TestMain fails after the tests", "main.TestA", Failed, 1, 0, 0, 0, 1, "teardown broke"},
		{"TestMain prints another build's failure", "noisy.TestA", Passed, 1, 0, 0, 0, 0, "Result: passed, 1 passed"},
		{"only skipped", "skip.TestA", Incomplete, 0, 0, 1, 0, 0, "every test was skipped"},
		{"skipped beside passed", "skip.TestA pass.TestA", Passed, 1, 0, 1, 0, 0, "Skipped by the tests themselves (1)"},
		{"not found", "gone.TestA pass.TestA", Incomplete, 1, 0, 0, 1, 0, "go test did not run it"},
		{"no such package", "nowhere.TestA", Failed, 0, 0, 0, 1, 1, "nowhere"},
		{"directory named _test", "ok_test.TestA", Passed, 1, 0, 0, 0, 0, "Result: passed, 1 passed"},
		{"directory named _test fails", "bad_test.TestA", Failed, 0, 1, 0, 0, 0, "got 3 want 4"},
		{"no such package beside another", "nowhere.TestA pass.TestA", Failed, 1, 0, 0, 1, 1, "nowhere"},
		{"does not build beside another", "build.TestA pass.TestA", Failed, 1, 0, 0, 1, 1, "undefined: undefined"},
		{"failure wins over missing", "gone.TestA fail.TestA", Failed, 0, 1, 0, 1, 0, "Planned but not run (1)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := run(t, root, planFor(strings.Fields(c.tests)...), Options{})
			text := string(r.Text())
			if r.Result != c.result || r.Passed != c.passed || r.Failed != c.failed || r.Skipped != c.skipped || r.NotRun != c.notRun || len(r.Packages) != c.packages {
				t.Errorf("%s: %d passed, %d failed, %d skipped, %d not run, %d packages\n%s", r.Result, r.Passed, r.Failed, r.Skipped, r.NotRun, len(r.Packages), text)
			}
			if !strings.Contains(text, c.says) {
				t.Errorf("the report does not say %q:\n%s", c.says, text)
			}
		})
	}
}

func TestFailureHasPathOutputAndCommand(t *testing.T) {
	t.Parallel()
	root := module(t, map[string][2]string{"fail": {"", "func TestA(t *testing.T) { t.Error(\"got 1 want 2\") }\nfunc TestAB(t *testing.T) { t.Error(\"not planned\") }"}})
	p := planFor("fail.TestA")
	p.Gaps = []plan.Gap{{File: "data.json", Reason: "not a Go file"}}
	r := run(t, root, p, Options{})
	if len(r.Failures) != 1 {
		t.Fatalf("%+v", r.Failures)
	}
	f := r.Failures[0]
	if strings.Join(f.Path, "|") != "m/fail.TestA fail/a_test.go:7|m/x.Edited x/x.go:3" || !strings.Contains(f.Output, "got 1 want 2") || f.Command != "go test ./fail -run '^(TestA)$'" {
		t.Errorf("%+v", f)
	}
	if r.Gaps.Total != 1 || !strings.Contains(string(r.Text()), "data.json") {
		t.Errorf("the plan's gap is missing: %+v", r.Gaps)
	}
}

// A package and its external test package can both have a TestA, and go test
// reports them under one name.
func TestSameNameTwiceFailsWhenOneFails(t *testing.T) {
	t.Parallel()
	root := module(t, map[string][2]string{"a": {"", "func TestA(t *testing.T) { t.Error(\"inner broke\") }"}})
	if err := os.WriteFile(filepath.Join(root, "a", "x_test.go"), []byte("package a_test\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := planFor("a.TestA")
	other := p.Targeted.Tests[0]
	other.Package, other.File = "m/a_test", "a/x_test.go"
	p.Targeted.Tests = append(p.Targeted.Tests, other)
	r := run(t, root, p, Options{})
	if r.Result != Failed || r.Failed != 1 || r.Passed != 0 || len(r.Packages) != 0 || len(r.Failures) != 1 {
		t.Fatalf("%s", r.Text())
	}
	if f := r.Failures[0]; !strings.Contains(f.Output, "inner broke") || f.Where != "a/a_test.go:7 or a/x_test.go:7" {
		t.Errorf("%+v", f)
	}
}

func TestBroaderRunsEachPackageOnceAndSaysWhy(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "log")
	note := fmt.Sprintf("func note(s string) { f, _ := os.OpenFile(%q, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); f.WriteString(s); f.Close() }\n", log)
	root := module(t, map[string][2]string{
		"both": {"os", note + "func TestA(t *testing.T) { note(\"a\") }\nfunc TestB(t *testing.T) { note(\"b\") }"},
		"wide": {"", "func TestW(t *testing.T) { t.Error(\"wide broke\") }"},
	})
	p := broaden(planFor("both.TestA"), "both", "wide")
	if r := run(t, root, p, Options{}); r.Result != Passed || r.Passed != 1 || r.BroaderNotRun != 1 {
		t.Errorf("targeted only: %s", r.Text())
	}
	os.Remove(log)
	r := run(t, root, p, Options{Broader: true})
	if got, _ := os.ReadFile(log); string(got) != "ab" {
		t.Errorf("package both ran %q, want each test once", got)
	}
	if r.Result != Failed || r.Passed != 2 || r.BroaderNotRun != 0 || len(r.Failures) != 1 || len(r.Failures[0].Path) != 0 || !strings.Contains(r.Failures[0].Evidence, "wide -> x") {
		t.Errorf("both tiers: %s", r.Text())
	}
}

// Packages run at the same time in one command, but only when its filter picks
// no test that the plan does not name.
func TestPackagesShareCommands(t *testing.T) {
	t.Parallel()
	meet := t.TempDir()
	wait := func(me, you string) string { // passes only if both run at the same time
		return fmt.Sprintf("func TestA(t *testing.T) {\n\tos.WriteFile(%q, nil, 0o644)\n\tfor range 2000 {\n\t\tif _, err := os.Stat(%q); err == nil {\n\t\t\treturn\n\t\t}\n\t\ttime.Sleep(10 * time.Millisecond)\n\t}\n\tt.Error(\"alone\")\n}\n", filepath.Join(meet, me), filepath.Join(meet, you))
	}
	root := module(t, map[string][2]string{
		"one":   {"os,time", wait("one", "two")},
		"two":   {"os,time", wait("two", "one") + "func TestB(t *testing.T) { t.Error(\"not planned\") }"},
		"three": {"", "/* on one line */ func TestB(t *testing.T) {}"},
	})
	if has, err := testsIn(filepath.Join(root, "three")); err != nil || !slices.Contains(has, "TestB") {
		t.Errorf("tests of three: %q %v", has, err)
	}
	p := planFor("one.TestA", "two.TestA", "three.TestB")
	var got []string
	for _, b := range batches(root, jobsOf(p, false)) {
		got = append(got, strings.Join(b.args(jobsOf(p, false)), " "))
	}
	if want := "./one ./two -run ^(TestA)$; ./three -run ^(TestB)$"; strings.Join(got, "; ") != want {
		t.Errorf("commands: %q, want %q", got, want)
	}
	var seen []string
	r := run(t, root, p, Options{Progress: func(done, total int, what string) { seen = append(seen, fmt.Sprintf("%d/%d %s", done, total, what)) }})
	if r.Result != Passed || r.Passed != 3 {
		t.Errorf("%s", r.Text())
	}
	if len(seen) != 4 || seen[0] != "0/3 running the tests" || seen[3] != "3/3 ./three" {
		t.Errorf("progress %q", seen)
	}
	whole := batches(root, jobsOf(broaden(p, "one", "two", "three"), true))
	if len(whole) != 1 || strings.Join(whole[0].args(jobsOf(p, true)), " ") != "./one ./two ./three" {
		t.Errorf("whole packages: %+v", whole)
	}
	// Nothing is known about the tests of a package that cannot be read.
	for _, gone := range []string{"one", "three"} {
		jobs := jobsOf(planFor("one.TestA", "two.TestA", "three.TestA"), false)
		for i := range jobs {
			if jobs[i].dir == gone {
				jobs[i].dir = "gone"
			}
		}
		if bs := batches(root, jobs); len(bs) != 2 || len(bs[0].jobs)+len(bs[1].jobs) != 3 {
			t.Errorf("%s cannot be read: %+v", gone, bs)
		}
	}
}

// One command must not become longer than the system allows.
func TestManyPackagesGetSeveralCommands(t *testing.T) {
	var jobs []job
	for i := range 2_000 {
		jobs = append(jobs, job{dir: fmt.Sprintf("some/longer/directory/p%04d", i), whole: true})
	}
	total := 0
	for _, b := range batches(t.TempDir(), jobs) {
		total += len(b.jobs)
		if n := len(strings.Join(b.args(jobs), " ")); n > maxArgs {
			t.Errorf("a command with %d bytes", n)
		}
	}
	if total != len(jobs) {
		t.Errorf("%d of %d packages", total, len(jobs))
	}
}

func TestNothingToRun(t *testing.T) {
	t.Parallel()
	p := broaden(&plan.Plan{Module: "m", Result: plan.HasGaps}, "wide")
	p.Targeted.Reason = "no function changed"
	r := run(t, t.TempDir(), p, Options{})
	if r.Result != NothingRun || !strings.Contains(r.Reason, "no function changed") || !strings.Contains(r.Reason, "1 package(s)") {
		t.Errorf("%s: %s", r.Result, r.Reason)
	}
	if r := run(t, t.TempDir(), &plan.Plan{Module: "m", Result: plan.NoChanges}, Options{}); r.Result != plan.NoChanges {
		t.Errorf("empty diff: %s", r.Result)
	}
}

// The time limit stops the test binary itself, not only the go command, and a
// test it stopped is not reported as failed or passed.
func TestTimeLimitStopsTheTests(t *testing.T) {
	work := t.TempDir()
	t.Setenv("GOTMPDIR", work)
	alive := filepath.Join(t.TempDir(), "alive")
	root := module(t, map[string][2]string{
		"slow": {"os,time", fmt.Sprintf("func TestA(t *testing.T) {}\nfunc TestB(t *testing.T) { for { os.WriteFile(%q, []byte(time.Now().String()), 0o644); time.Sleep(20 * time.Millisecond) } }", alive)},
		// Its own TestB, which is not planned, keeps it out of the command for slow.
		"next": {"", "func TestB(t *testing.T) { t.Error(\"not planned\") }\nfunc TestC(t *testing.T) {}"},
		"done": {"", "func TestD(t *testing.T) {}"},
	})
	// Compile first, so that the limit is spent in the test and not in the compiler.
	run(t, root, planFor("slow.TestA", "done.TestD"), Options{})
	r := run(t, root, planFor("slow.TestA", "slow.TestB", "next.TestC", "done.TestD"), Options{Timeout: 4 * time.Second})
	if r.Result != Incomplete || r.Failed != 0 || r.Passed != 2 || r.NotRun != 2 || len(r.Packages) != 0 {
		t.Fatalf("%s", r.Text())
	}
	if text := string(r.Text()); !strings.Contains(text, "m/slow.TestB: it was still running when the time limit (4s) was reached") || !strings.Contains(text, "m/next.TestC: the time limit (4s) was reached first") {
		t.Errorf("%s", text)
	}
	if left, _ := filepath.Glob(filepath.Join(work, "*")); len(left) > 0 {
		t.Errorf("go's work directory is left: %v", left)
	}
	before, err := os.Stat(alive) // not its content: a test killed while it writes leaves it empty
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if after, _ := os.Stat(alive); !after.ModTime().Equal(before.ModTime()) {
		t.Error("the test binary is still running")
	}
}

func TestCancelReturnsAnErrorAndNoReport(t *testing.T) {
	t.Parallel()
	root := module(t, map[string][2]string{"slow": {"time", "func TestA(t *testing.T) { time.Sleep(time.Hour) }"}})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if r, err := Run(ctx, root, planFor("slow.TestA"), Options{}); err == nil || r != nil || time.Since(start) > 20*time.Second {
		t.Fatalf("report %v, error %v after %s", r, err, time.Since(start))
	}
}

func TestReportStaysWithinItsLimit(t *testing.T) {
	const n = 400
	long := strings.Repeat("é\n", 5_000)
	p := planFor()
	p.Result = plan.HasGaps
	r := newReport(p, false)
	for i := range n {
		dir := fmt.Sprintf("p%03d", i)
		p := planFor(dir+".TestA", dir+".TestB")
		p.Targeted.Tests[0].Path = make([]plan.Function, 50)
		j := jobsOf(p, false)[0]
		var c clip
		c.add(long)
		r.add(j, result{failed: true, run: &PkgRun{Failed: true, Results: map[string]Outcome{"TestA": Fail, "TestS": Skip}, Output: map[string]string{"TestA": c.String()}}}, false, time.Minute)
		r.add(job{dir: dir}, result{failed: true, other: c.String()}, false, time.Minute)
	}
	r.changed = []string{strings.Repeat("n", 4_000)}
	r.finish(time.Second)
	if !strings.Contains(r.Reason, "(nnn") || len(r.Reason) > 2*maxText {
		t.Errorf("reason: %s", r.Reason)
	}
	js, err := r.JSON()
	if err != nil || !json.Valid(js) || len(js) > ReportLimit {
		t.Fatalf("JSON %d bytes, text %d bytes, limit %d (%v)", len(js), len(r.Text()), ReportLimit, err)
	}
	if got := len(r.Failures) + len(r.MoreFailures) + r.FailuresOmitted; r.Failed != n || got != n || len(r.Failures) == 0 {
		t.Errorf("%d failures accounted for, want %d", got, n)
	}
	if len(r.MorePackages) == 0 || len(r.Packages)+len(r.MorePackages)+r.PackagesOmitted != n || len(r.NotRunTests)+r.NotRunOmitted != n || len(r.SkippedTests)+r.SkippedOmitted != n {
		t.Errorf("packages %d+%d, not run %d+%d, skipped %d+%d, want %d each", len(r.Packages), r.PackagesOmitted, len(r.NotRunTests), r.NotRunOmitted, len(r.SkippedTests), r.SkippedOmitted, n)
	}
}

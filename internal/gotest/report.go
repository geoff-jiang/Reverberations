package gotest

import (
	"bytes"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/brief"
	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// Result values of a run. NoChanges is plan.NoChanges.
const (
	Passed     = "passed"      // every planned test has a result, none failed, at least one passed; the plan may still have gaps
	Failed     = "failed"      // a test failed, or a package did not build or failed as a whole
	Incomplete = "incomplete"  // none failed, but a planned test did not run to its end, all were skipped, or the code changed meanwhile
	NothingRun = "nothing_run" // something changed and the plan names no test to run
)

// ReportLimit is the most bytes a report takes as JSON, the form agents get, for
// the same reason as plan.SummaryLimit. The text indents every line of output,
// so it can be longer.
const ReportLimit = 24_000

// How the limit is shared out, in bytes of indented JSON.
const (
	failuresBudget = 10_000
	packagesBudget = 4_000
	moreBudget     = 1_500
	notRunBudget   = 2_000
	skippedBudget  = 1_000
	gapsBudget     = 2_500
	maxText        = 300 // bytes of one reason or name
	maxFrames      = 12  // of a call path
)

// Report says what a run did. Every list that is cut says how many entries are
// missing.
type Report struct {
	SchemaVersion int           `json:"schema_version"`
	Result        string        `json:"result"`
	Reason        string        `json:"reason,omitempty"` // why nothing ran, or why the result is no verdict
	Compared      plan.Compared `json:"compared"`
	Module        string        `json:"module"`
	RunFrom       string        `json:"run_from"` // directory of every command, relative to the repository root
	// Sandbox is the image of the container the tests ran in, "" when they ran
	// directly on this machine.
	Sandbox string `json:"sandbox,omitempty"`
	// Passed, Failed and Skipped count the top-level tests that ran; NotRun counts
	// targeted tests that have no result.
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
	NotRun  int `json:"not_run"`

	Failures []Failure `json:"failures"`
	// MoreFailures names the failing tests whose details did not fit.
	MoreFailures    []string         `json:"more_failures"`
	FailuresOmitted int              `json:"failures_omitted"` // failing tests that are not even named
	Packages        []PackageFailure `json:"failed_packages"`
	// MorePackages names the failed packages whose details did not fit.
	MorePackages    []string     `json:"more_failed_packages"`
	PackagesOmitted int          `json:"failed_packages_omitted"`
	NotRunTests     []TestReason `json:"not_run_tests"`
	NotRunOmitted   int          `json:"not_run_omitted"`
	SkippedTests    []string     `json:"skipped_tests"`
	SkippedOmitted  int          `json:"skipped_omitted"`

	// BroaderNotRun counts packages of the broader tier that were left out.
	BroaderNotRun int `json:"broader_packages_not_run"`
	// Gaps are the plan's: tests may be missing from it, so a pass is no proof.
	Gaps       plan.SummaryGaps `json:"gaps"`
	Notes      int              `json:"notes"`
	DurationMS int64            `json:"duration_ms"`

	failures []Failure
	packages []PackageFailure
	notRun   []TestReason
	skipped  []string
	changed  []string // see Options.Changed
}

// Failure is a failing test with what connects it to the change.
type Failure struct {
	Test    string `json:"test"`
	Package string `json:"package"`
	Where   string `json:"where,omitempty"` // file:line of the test
	// Path runs from the test to the changed code, one "function file:line" each.
	// A test that only the broader tier reaches has none; Evidence says why its
	// package was run.
	Path     []string `json:"path,omitempty"`
	Evidence string   `json:"evidence,omitempty"`
	Problem  string   `json:"problem,omitempty"` // when the test started and never finished
	Output   string   `json:"output"`
	Command  string   `json:"command"` // runs this test alone
}

// PackageFailure is a package that failed without a failing test: it does not
// build, or TestMain, init or the exit code failed it.
type PackageFailure struct {
	Package string `json:"package"`
	Problem string `json:"problem"`
	Output  string `json:"output"`
	Command string `json:"command"`
}

// TestReason is a planned test without a result.
type TestReason struct {
	Test   string `json:"test"`
	Reason string `json:"reason"`
}

func newReport(p *plan.Plan, broader bool) *Report {
	s := p.Summary()
	r := &Report{SchemaVersion: plan.SchemaVersion, Compared: s.Compared, Module: s.Module, RunFrom: s.RunFrom, Notes: s.Notes.Total}
	r.Gaps.Total = len(p.Gaps)
	r.Gaps.Items, r.Gaps.Omitted = brief.Fit(s.Gaps.Items, gapsBudget)
	r.Gaps.Omitted += s.Gaps.Omitted
	if !broader {
		targeted := map[string]bool{}
		for _, c := range p.Targeted.Commands {
			targeted[argDir(c.Argv)] = true
		}
		for _, e := range p.Broader.Packages {
			if !targeted[argDir(e.Argv)] {
				r.BroaderNotRun++
			}
		}
	}
	switch {
	case p.Result == plan.NoChanges:
		r.Result = plan.NoChanges
	case len(p.Targeted.Commands) == 0 && !(broader && len(p.Broader.Packages) > 0):
		r.Result, r.Reason = NothingRun, "no targeted test: "+brief.Cut(p.Targeted.Reason, 2*maxText)
		if r.BroaderNotRun > 0 {
			r.Reason += fmt.Sprintf(". %d package(s) are connected to the change by imports; run them with the broader tier", r.BroaderNotRun)
		}
	}
	return r
}

// add files what one command did. stopped says that the time limit was reached
// before the command ended (or before it started).
func (r *Report) add(j job, res result, stopped bool, limit time.Duration) {
	pkg := importPath(r.Module, j.dir)
	command := shortCommand(j)
	run := res.run
	if run == nil {
		run = &PkgRun{}
	}
	before := len(r.failures) + len(r.packages)

	outcomes := maps.Clone(run.Results)
	if outcomes == nil {
		outcomes = map[string]Outcome{}
	}
	for _, name := range run.InFlight {
		if _, ok := outcomes[name]; !ok && !stopped {
			outcomes[name] = Fail
		}
	}
	for _, name := range slices.Sorted(maps.Keys(outcomes)) {
		switch outcomes[name] {
		case Pass:
			r.Passed++
		case Skip:
			r.Skipped++
			r.skipped = append(r.skipped, pkg+"."+name)
		case Fail:
			r.Failed++
			f := Failure{Test: name, Package: pkg, Output: strings.TrimRight(run.Output[name], "\n"), Command: testCommand(j.dir, name)}
			if _, finished := run.Results[name]; !finished {
				f.Problem = "started and never finished: the test process ended (os.Exit, a crash in another goroutine, or go test's own time limit)"
				if f.Output == "" {
					f.Output = strings.TrimRight(run.PkgOutput, "\n")
				}
			}
			if ts := j.tests[name]; len(ts) > 0 {
				f.Where = ts[0].Where()
				for _, t := range ts[1:] { // go test does not say which of them failed
					f.Where += " or " + t.Where()
				}
				f.Path = frames(ts[0].Path)
			} else {
				f.Evidence = brief.Cut(j.evidence, 2*maxText)
			}
			r.failures = append(r.failures, f)
		}
	}

	problem, output := "", run.PkgOutput
	named := len(r.failures)+len(r.packages) > before
	switch {
	case run.BuildFailed:
		if problem, output = "does not build", run.BuildOutput; output == "" {
			output = res.other
		}
	case run.Failed && !named:
		problem = "failed although no test that ran did (TestMain, an init function, or the exit code)"
	case res.failed && !named && !stopped:
		problem = "go test failed without a result"
		if output == "" || res.run == nil {
			output = res.other
		}
	}
	if problem != "" {
		r.packages = append(r.packages, PackageFailure{Package: pkg, Problem: problem, Output: strings.TrimSpace(output), Command: command})
	}

	for _, name := range j.planned {
		if _, ok := outcomes[name]; ok {
			continue
		}
		why := "go test did not run it, so it may be excluded from this build"
		switch {
		case problem == "does not build" || problem != "" && res.run == nil:
			why = "its package could not be tested, see the failed packages"
		case stopped && slices.Contains(run.InFlight, name):
			why = fmt.Sprintf("it was still running when the time limit (%s) was reached", limit)
		case stopped:
			why = fmt.Sprintf("the time limit (%s) was reached first", limit)
		case run.Failed:
			why = "its package stopped before it ran"
		}
		r.notRun = append(r.notRun, TestReason{pkg + "." + name, why})
	}
	if stopped && j.whole && problem == "" { // tests without a plan entry are missing too
		r.notRun = append(r.notRun, TestReason{pkg + " (whole package)", fmt.Sprintf("the time limit (%s) was reached first", limit)})
	}
}

// finish sets the result and cuts the lists to size.
func (r *Report) finish(took time.Duration) {
	r.DurationMS = took.Milliseconds()
	r.NotRun = len(r.notRun)
	if r.Result == "" {
		switch {
		case len(r.failures)+len(r.packages) > 0:
			r.Result = Failed
		case r.NotRun > 0:
			r.Result, r.Reason = Incomplete, "no test failed, but not every planned test ran to its end"
		case r.Passed == 0:
			r.Result, r.Reason = Incomplete, "no test failed, but none passed either: every test was skipped, or the packages have none"
		default:
			r.Result = Passed
		}
	}
	if len(r.changed) > 0 {
		names, more := brief.Fit(r.changed, maxText)
		if len(names) == 0 {
			names, more = []string{brief.Cut(r.changed[0], maxText)}, more-1
		}
		why := "the code changed after the plan was made (" + strings.Join(names, ", ")
		if more > 0 {
			why += fmt.Sprintf(", and %d more", more)
		}
		why += "), so this result is not about the code as it is now: run again"
		if r.Result == Failed {
			r.Reason = why
		} else {
			r.Result, r.Reason = Incomplete, why
		}
	}
	// Tests with a call path to the change come first: they say the most.
	slices.SortStableFunc(r.failures, func(a, b Failure) int { return min(len(b.Path), 1) - min(len(a.Path), 1) })
	r.Failures = []Failure{}
	budget := failuresBudget
	var rest []string
	for _, f := range r.failures {
		if one, _ := brief.Fit([]Failure{f}, budget); len(one) == 1 {
			b, _ := brief.Marshal(f, "      ")
			budget -= len(b) + 8
			r.Failures = append(r.Failures, f)
		} else {
			rest = append(rest, f.Package+"."+f.Test)
		}
	}
	r.MoreFailures, r.FailuresOmitted = brief.Fit(rest, moreBudget)
	r.Packages = []PackageFailure{}
	budget, rest = packagesBudget, nil
	for _, p := range r.packages {
		if one, _ := brief.Fit([]PackageFailure{p}, budget); len(one) == 1 {
			b, _ := brief.Marshal(p, "      ")
			budget -= len(b) + 8
			r.Packages = append(r.Packages, p)
		} else {
			rest = append(rest, p.Package+": "+p.Problem)
		}
	}
	r.MorePackages, r.PackagesOmitted = brief.Fit(rest, moreBudget)
	r.NotRunTests, r.NotRunOmitted = brief.Fit(r.notRun, notRunBudget)
	r.SkippedTests, r.SkippedOmitted = brief.Fit(r.skipped, skippedBudget)
}

func importPath(module, dir string) string {
	if dir == "." {
		return module
	}
	return path.Join(module, dir)
}

func testCommand(dir, name string) string {
	return plan.TestCommand(pkgArg(dir), name)
}

// shortCommand is the command of a whole package: the planned one can name
// hundreds of tests.
func shortCommand(j job) string { return plan.TestCommand(pkgArg(j.dir), "") }

// frames renders a call path. Of a long one the middle is left out: its ends are
// the test and the change.
func frames(fs []plan.Function) []string {
	var out []string
	for i, f := range fs {
		if len(fs) > maxFrames && i == maxFrames/2 {
			out = append(out, fmt.Sprintf("... %d more frame(s)", len(fs)-maxFrames))
		}
		if len(fs) <= maxFrames || i < maxFrames/2 || i >= len(fs)-maxFrames/2 {
			out = append(out, f.Qualified()+" "+f.Where())
		}
	}
	return out
}

// JSON renders the report as indented JSON with a trailing newline.
func (r *Report) JSON() ([]byte, error) {
	b, err := brief.Marshal(r, "")
	return append(b, '\n'), err
}

// Text renders the report for people.
func (r *Report) Text() []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "Reverberations run\nCompared: %s (%s) with %s\nModule: %s\n\n", r.Compared.Base, r.Compared.BaseCommit, r.Compared.Head, r.Module)
	counts := fmt.Sprintf("%d passed, %d failed, %d skipped, %d not run", r.Passed, r.Failed, r.Skipped, r.NotRun)
	switch r.Result {
	case plan.NoChanges:
		b.WriteString("Result: no changes between the compared inputs, so nothing was run\n")
		return b.Bytes()
	case NothingRun:
		fmt.Fprintf(&b, "Result: nothing was run. %s\n", r.Reason)
	case Incomplete:
		fmt.Fprintf(&b, "Result: NO VERDICT, %s. %s\n", counts, r.Reason)
	case Failed:
		fmt.Fprintf(&b, "Result: FAILED, %s", counts)
		if n := len(r.Packages) + len(r.MorePackages) + r.PackagesOmitted; n > 0 {
			fmt.Fprintf(&b, "; %d package(s) failed as a whole", n)
		}
		b.WriteString("\n")
		if r.Reason != "" {
			fmt.Fprintf(&b, "But %s.\n", r.Reason)
		}
	default:
		fmt.Fprintf(&b, "Result: passed, %s\n", counts)
	}
	if r.Sandbox != "" {
		fmt.Fprintf(&b, "Ran in Docker (%s): no network, read-only checkout. A test that needs either fails there.\n", r.Sandbox)
	}
	more := func(n int, what string) {
		if n > 0 {
			fmt.Fprintf(&b, "  ... and %d more %s not shown\n", n, what)
		}
	}
	for _, f := range r.Failures {
		fmt.Fprintf(&b, "\nFAIL %s.%s  %s\n", f.Package, f.Test, f.Where)
		if f.Problem != "" {
			fmt.Fprintf(&b, "  %s\n", f.Problem)
		}
		indent(&b, f.Output)
		if len(f.Path) == 1 {
			b.WriteString("  The test itself changed.\n")
		} else if len(f.Path) > 1 {
			b.WriteString("  From the test to your change:\n")
			for _, s := range f.Path[1:] {
				fmt.Fprintf(&b, "    -> %s\n", s)
			}
		} else if f.Evidence != "" {
			fmt.Fprintf(&b, "  No call path to your change; its package was run because: %s\n", f.Evidence)
		}
		fmt.Fprintf(&b, "  Run it alone: %s\n", f.Command)
	}
	if len(r.MoreFailures)+r.FailuresOmitted > 0 {
		b.WriteString("\nMore failing tests:\n")
		for _, s := range r.MoreFailures {
			fmt.Fprintf(&b, "  %s\n", s)
		}
		more(r.FailuresOmitted, "failing test(s)")
	}
	for _, p := range r.Packages {
		fmt.Fprintf(&b, "\nFAIL package %s: %s\n", p.Package, p.Problem)
		indent(&b, p.Output)
		fmt.Fprintf(&b, "  Run it: %s\n", p.Command)
	}
	if len(r.MorePackages)+r.PackagesOmitted > 0 {
		b.WriteString("\nMore failed packages:\n")
		for _, s := range r.MorePackages {
			fmt.Fprintf(&b, "  %s\n", s)
		}
		more(r.PackagesOmitted, "failed package(s)")
	}
	if r.NotRun > 0 {
		fmt.Fprintf(&b, "\nPlanned but not run (%d):\n", r.NotRun)
		for _, t := range r.NotRunTests {
			fmt.Fprintf(&b, "  %s: %s\n", t.Test, t.Reason)
		}
		more(r.NotRunOmitted, "test(s)")
	}
	if r.Skipped > 0 {
		fmt.Fprintf(&b, "\nSkipped by the tests themselves (%d):\n", r.Skipped)
		for _, s := range r.SkippedTests {
			fmt.Fprintf(&b, "  %s\n", s)
		}
		more(r.SkippedOmitted, "test(s)")
	}
	if r.Gaps.Total > 0 {
		fmt.Fprintf(&b, "\nGaps in the plan (%d), so a test that matters may be missing from this run:\n", r.Gaps.Total)
		for _, g := range r.Gaps.Items {
			fmt.Fprintf(&b, "  %s: %s\n", g.Location(), g.Reason)
		}
		more(r.Gaps.Omitted, "gap(s)")
	}
	b.WriteString("\n")
	if r.Failed > 0 {
		b.WriteString("A failing test is connected to your change; whether the change broke it is not checked. It may have failed before.\n")
	}
	if r.BroaderNotRun > 0 && r.Result != NothingRun {
		fmt.Fprintf(&b, "Not run: %d package(s) that are connected by imports only (--broader runs them).\n", r.BroaderNotRun)
	}
	if r.Notes > 0 {
		fmt.Fprintf(&b, "The plan has %d note(s); `reverberations plan --summary` shows them.\n", r.Notes)
	}
	return b.Bytes()
}

func indent(b *bytes.Buffer, s string) {
	if s == "" {
		return
	}
	for _, l := range strings.Split(s, "\n") {
		fmt.Fprintf(b, "  | %s\n", l)
	}
}

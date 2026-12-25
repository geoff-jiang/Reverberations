package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

// The scoring logic below is pure: no Docker, no files, no clock. Its table
// tests carry hand-computed answers.

// Test is the unit of scoring: a package directory (relative to the analyzed
// module, "." for its root) and a top-level Test, Example or Fuzz function.
// Subtests count for their top-level test. Internal and external test packages
// of one directory share one `go test` package, so they share one Dir.
type Test struct {
	Dir  string `json:"dir"`
	Name string `json:"name"`
}

func (t Test) String() string { return t.Dir + "::" + t.Name }

func sortTests(ts []Test) {
	sort.Slice(ts, func(i, j int) bool {
		if ts[i].Dir != ts[j].Dir {
			return ts[i].Dir < ts[j].Dir
		}
		return ts[i].Name < ts[j].Name
	})
}

// Outcome of one test in one run.
type Outcome string

const (
	Pass Outcome = "pass"
	Fail Outcome = "fail"
	Skip Outcome = "skip"
)

// PkgRun is what one `go test -json` run reported for one package directory.
type PkgRun struct {
	Failed   bool               // the package line said fail (any reason)
	Results  map[string]Outcome // top-level test -> outcome; a failed subtest fails its parent
	InFlight []string           // top-level tests that had started and were neither paused nor finished at the end
}

type event struct{ Action, Package, Test string }

// ParseTestJSON reads `go test -json` output. A line {"Action":"sep"} ends a
// segment (used when tests are rerun one by one in a single container);
// without it there is one segment. Lines that are not JSON are ignored.
// module is the module path; package paths become directories relative to it.
func ParseTestJSON(r io.Reader, module string) ([]map[string]*PkgRun, error) {
	var segs []map[string]*PkgRun
	var cur map[string]*PkgRun
	states := map[string]map[string]string{} // dir -> full test name -> running|paused|done
	subFail := map[string]map[string]bool{}  // dir -> top-level tests with a failed subtest
	finish := func() {
		if cur == nil {
			return
		}
		for dir, run := range cur {
			for name, st := range states[dir] {
				if st == "running" {
					run.InFlight = appendUnique(run.InFlight, top(name))
				}
			}
			for name := range subFail[dir] {
				run.Results[name] = Fail
			}
			sort.Strings(run.InFlight)
		}
		segs = append(segs, cur)
		cur, states, subFail = nil, map[string]map[string]string{}, map[string]map[string]bool{}
	}
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		line = bytes.TrimSpace(line)
		if len(line) > 0 && line[0] == '{' {
			var e event
			if json.Unmarshal(line, &e) == nil {
				if e.Action == "sep" { // ends a segment, even an empty one
					if cur == nil {
						cur = map[string]*PkgRun{}
					}
					finish()
				} else if e.Package != "" {
					if cur == nil {
						cur = map[string]*PkgRun{}
					}
					dir := pkgDir(e.Package, module)
					run := cur[dir]
					if run == nil {
						run = &PkgRun{Results: map[string]Outcome{}}
						cur[dir] = run
						states[dir], subFail[dir] = map[string]string{}, map[string]bool{}
					}
					apply(run, states[dir], subFail[dir], e)
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				return segs, err
			}
			break
		}
	}
	finish()
	return segs, nil
}

func apply(run *PkgRun, state map[string]string, subFail map[string]bool, e event) {
	if e.Test == "" {
		switch e.Action {
		case "pass":
			run.Failed = false
		case "fail":
			run.Failed = true
		}
		return
	}
	switch e.Action {
	case "run", "cont":
		state[e.Test] = "running"
	case "pause":
		state[e.Test] = "paused"
	case "pass", "fail", "skip":
		state[e.Test] = "done"
		if !strings.Contains(e.Test, "/") {
			run.Results[e.Test] = Outcome(e.Action)
		} else if e.Action == "fail" {
			subFail[top(e.Test)] = true
		}
	}
}

func top(name string) string {
	if i := strings.Index(name, "/"); i >= 0 {
		return name[:i]
	}
	return name
}

func appendUnique(s []string, v string) []string {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

// pkgDir turns an import path into a directory relative to the module.
func pkgDir(pkg, module string) string {
	pkg = strings.TrimSuffix(pkg, "_test")
	switch {
	case pkg == module:
		return "."
	case strings.HasPrefix(pkg, module+"/"):
		return pkg[len(module)+1:]
	}
	return pkg
}

// Observe says which tests of the universe failed in a run of the suite.
//
//   - A test with a fail result fails. A test that had started when the package
//     panicked, called os.Exit or timed out is the culprit and fails too.
//   - A package that failed without any named failing test (TestMain, init, a
//     missing package line) fails as a whole: every one of its tests fails.
//   - A test without a result whose package stopped early is not observed. It is
//     never counted as a pass: the caller reruns it alone and passes the
//     outcome in reruns; without one it stays unobserved.
func Observe(universe []Test, runs map[string]*PkgRun, reruns map[Test]Outcome) (failing, unobserved []Test) {
	for _, t := range universe {
		run := runs[t.Dir]
		if run != nil {
			named := len(run.InFlight) > 0
			for _, o := range run.Results {
				named = named || o == Fail
			}
			if run.Failed && !named {
				failing = append(failing, t)
				continue
			}
			if o, ok := run.Results[t.Name]; ok {
				if o == Fail {
					failing = append(failing, t)
				}
				continue
			}
			if contains(run.InFlight, t.Name) {
				failing = append(failing, t)
				continue
			}
		}
		switch o, ok := reruns[t]; {
		case !ok:
			unobserved = append(unobserved, t)
		case o == Fail:
			failing = append(failing, t)
		}
	}
	sortTests(failing)
	sortTests(unobserved)
	return
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// SingleOutcome is the outcome of one test that was run alone (-run '^T$') and
// whether it was observed at all.
func SingleOutcome(run *PkgRun, name string) (Outcome, bool) {
	if run == nil {
		return "", false
	}
	if o, ok := run.Results[name]; ok {
		return o, true
	}
	if contains(run.InFlight, name) || run.Failed {
		return Fail, true
	}
	return "", false
}

// Plan is the part of a plan that scoring needs.
type Plan struct {
	Exit        int      // CLI exit code: 0 complete, 3 gaps, anything else no plan
	Targeted    []Test   // tests of the targeted tier
	BroaderDirs []string // package directories of the broader tier
	Gaps        int
	// Ripple holds, per ripple mode, the tests of the suite its commands run (see
	// RippleSelect); Failed names the modes whose analysis failed. A mode in neither
	// was not run.
	Ripple map[string]map[Test]bool
	Failed map[string]bool
}

// Approach names. The ripple modes are in ripple.go.
const (
	Targeted      = "targeted"
	WithBroader   = "targeted+broader"
	ChangedOnly   = "changed-packages"
	statusScored  = "scored"
	statusNoCatch = "uncaught"
	statusFailed  = "analysis_failed"
	statusUnsure  = "inconclusive"
)

// ApproachNames is the order in which approaches are reported.
var ApproachNames = []string{Targeted, WithBroader, ChangedOnly, RippleCHA, RippleRTA}

// usesCLI says whether an approach is made from the plan of the CLI (exit 1 or 2: no plan).
func usesCLI(name string) bool { return name == Targeted || name == WithBroader }

// Select returns, per approach, the tests of the universe it selects.
// changedDirs are the directories of the files the breakage edited.
func Select(p Plan, universe []Test, changedDirs []string) map[string]map[Test]bool {
	inUniverse := map[Test]bool{}
	for _, t := range universe {
		inUniverse[t] = true
	}
	sel := map[string]map[Test]bool{Targeted: {}, WithBroader: {}, ChangedOnly: {}}
	for name, r := range p.Ripple {
		sel[name] = map[Test]bool{}
		for t := range r {
			if inUniverse[t] {
				sel[name][t] = true
			}
		}
	}
	for _, t := range p.Targeted {
		if inUniverse[t] {
			sel[Targeted][t] = true
			sel[WithBroader][t] = true
		}
	}
	for _, t := range universe {
		if contains(p.BroaderDirs, t.Dir) {
			sel[WithBroader][t] = true
		}
		if contains(changedDirs, t.Dir) {
			sel[ChangedOnly][t] = true
		}
	}
	return sel
}

// ApproachScore is one approach's result on one breakage.
type ApproachScore struct {
	Selected int      `json:"selected"`
	Share    float64  `json:"share"`  // selected / size of the universe
	Missed   []string `json:"missed"` // failing tests not selected
}

// BreakageScore is the verdict on one breakage.
type BreakageScore struct {
	// Status: scored (some test failed), uncaught (none did: counted, left out of the
	// miss rate), analysis_failed (the CLI exited 1 or 2: no plan, reported separately,
	// never a miss-free result) or inconclusive (the suite did not finish).
	Status      string                   `json:"status"`
	Failing     int                      `json:"failing"`
	Unobserved  int                      `json:"not_observed"`
	Gaps        int                      `json:"gaps"`
	Failed      []string                 `json:"failed_analyses,omitempty"` // approaches that have no selection: their analysis failed
	Approaches  map[string]ApproachScore `json:"approaches,omitempty"`
	missedTests map[string][]Test
}

// ScoreBreakage scores one breakage. inconclusive means the suite run itself timed out.
// An approach whose analysis failed (the CLI's two, or a ripple mode) is left out
// of Approaches and named in Failed; the others are still scored.
func ScoreBreakage(p Plan, universe, failing, unobserved []Test, changedDirs []string, inconclusive bool) BreakageScore {
	s := BreakageScore{Failing: len(failing), Unobserved: len(unobserved), Gaps: p.Gaps}
	cliFailed := p.Exit != 0 && p.Exit != 3
	switch {
	case inconclusive:
		s.Status = statusUnsure
		return s
	case cliFailed:
		s.Status = statusFailed
	case len(failing) == 0:
		s.Status = statusNoCatch
	default:
		s.Status = statusScored
	}
	s.Approaches = map[string]ApproachScore{}
	s.missedTests = map[string][]Test{}
	for _, name := range ApproachNames {
		if (cliFailed && usesCLI(name)) || p.Failed[name] {
			s.Failed = append(s.Failed, name)
		}
	}
	for name, sel := range Select(p, universe, changedDirs) {
		if contains(s.Failed, name) {
			continue
		}
		a := ApproachScore{Selected: len(sel), Missed: []string{}}
		if len(universe) > 0 {
			a.Share = float64(len(sel)) / float64(len(universe))
		}
		for _, t := range failing {
			if !sel[t] {
				a.Missed = append(a.Missed, t.String())
				s.missedTests[name] = append(s.missedTests[name], t)
			}
		}
		s.Approaches[name] = a
	}
	return s
}

// ApproachTotals aggregates one approach over all breakages.
type ApproachTotals struct {
	Name              string  `json:"name"`
	Missed            int     `json:"missed_failures"`
	Failing           int     `json:"failing_tests"` // failing tests of the breakages scored for this approach
	MissShare         float64 `json:"missed_share"`
	BreakagesWithMiss int     `json:"breakages_with_miss"`
	Scored            int     `json:"scored_breakages"` // breakages with a failing test and a selection from this approach
	Selections        int     `json:"with_selection"`   // breakages with a selection (scored or uncaught): the base of the shares
	AnalysisFailed    int     `json:"analysis_failed"`  // breakages where this approach's analysis failed
	FailedFailing     int     `json:"analysis_failed_failing_tests"`
	SelectedMedian    float64 `json:"selected_share_median"`
	SelectedMean      float64 `json:"selected_share_mean"`
	HasPlan           bool    `json:"has_plan"`           // the CLI: its plan reports gaps. Others have none, so no "unexplained"
	Unexplained       int     `json:"unexplained_misses"` // misses in plans that reported no gap
}

// Totals aggregates a whole run.
type Totals struct {
	Breakages             int              `json:"breakages"`
	Scored                int              `json:"scored"`
	Uncaught              int              `json:"uncaught"`
	AnalysisFailed        int              `json:"analysis_failed"`               // the CLI's
	AnalysisFailedFailing int              `json:"analysis_failed_failing_tests"` // failing tests of those breakages, unscored
	Inconclusive          int              `json:"inconclusive"`
	NotObserved           int              `json:"not_observed_tests"`
	Approaches            []ApproachTotals `json:"approaches"`
}

// Aggregate computes the metrics, per approach. The miss rate of an approach uses
// the breakages where a test failed and the approach has a selection; the share of
// the suite selected uses those and the uncaught ones (a selection exists for both);
// failed analyses and inconclusive runs are counted apart, never as hits.
func Aggregate(scores []BreakageScore) Totals {
	t := Totals{Breakages: len(scores)}
	acc := map[string]*ApproachTotals{}
	shares := map[string][]float64{}
	for _, name := range ApproachNames {
		acc[name] = &ApproachTotals{Name: name, HasPlan: usesCLI(name)}
	}
	for _, s := range scores {
		t.NotObserved += s.Unobserved
		switch s.Status {
		case statusFailed:
			t.AnalysisFailed++
			t.AnalysisFailedFailing += s.Failing
		case statusUnsure:
			t.Inconclusive++
			continue
		case statusNoCatch:
			t.Uncaught++
		case statusScored:
			t.Scored++
		}
		for _, name := range ApproachNames {
			at := acc[name]
			if contains(s.Failed, name) {
				at.AnalysisFailed++
				at.FailedFailing += s.Failing
				continue
			}
			a, ok := s.Approaches[name]
			if !ok {
				continue
			}
			at.Selections++
			shares[name] = append(shares[name], a.Share)
			if s.Failing == 0 {
				continue
			}
			at.Scored++
			at.Failing += s.Failing
			at.Missed += len(a.Missed)
			if len(a.Missed) > 0 {
				at.BreakagesWithMiss++
				if s.Gaps == 0 && at.HasPlan {
					at.Unexplained += len(a.Missed)
				}
			}
		}
	}
	for _, name := range ApproachNames {
		at := acc[name]
		if at.Selections == 0 && at.AnalysisFailed == 0 {
			continue // not run
		}
		if at.Failing > 0 {
			at.MissShare = float64(at.Missed) / float64(at.Failing)
		}
		at.SelectedMedian, at.SelectedMean = median(shares[name]), mean(shares[name])
		t.Approaches = append(t.Approaches, *at)
	}
	return t
}

func median(x []float64) float64 {
	if len(x) == 0 {
		return 0
	}
	y := append([]float64(nil), x...)
	sort.Float64s(y)
	if n := len(y); n%2 == 0 {
		return (y[n/2-1] + y[n/2]) / 2
	}
	return y[len(y)/2]
}

func mean(x []float64) float64 {
	if len(x) == 0 {
		return 0
	}
	var s float64
	for _, v := range x {
		s += v
	}
	return s / float64(len(x))
}

// Excluded is a test left out of the suite, and why.
type Excluded struct {
	Test   string `json:"test"`
	Reason string `json:"reason"`
}

// StableTests compares runs of the unchanged suite. A test is in the universe
// when it passed in every run; a test that failed, was not observed, skipped
// in some runs only, or skipped in all of them is excluded, with the reason.
func StableTests(runs []map[string]*PkgRun) (universe []Test, excluded []Excluded) {
	seen := map[Test]bool{}
	for _, r := range runs {
		for dir, p := range r {
			for name := range p.Results {
				seen[Test{dir, name}] = true
			}
		}
	}
	var all []Test
	for t := range seen {
		all = append(all, t)
	}
	sortTests(all)
	failed, unobs, skipped := map[Test]int{}, map[Test]int{}, map[Test]int{}
	for _, r := range runs {
		f, u := Observe(all, r, nil)
		for _, t := range f {
			failed[t]++
		}
		for _, t := range u {
			unobs[t]++
		}
		for _, t := range all {
			if p := r[t.Dir]; p != nil && p.Results[t.Name] == Skip {
				skipped[t]++
			}
		}
	}
	n := len(runs)
	for _, t := range all {
		switch {
		case failed[t] > 0:
			excluded = append(excluded, Excluded{t.String(), fmt.Sprintf("failed in %d of %d runs", failed[t], n)})
		case unobs[t] > 0:
			excluded = append(excluded, Excluded{t.String(), fmt.Sprintf("not observed in %d of %d runs", unobs[t], n)})
		case skipped[t] == n:
			excluded = append(excluded, Excluded{t.String(), "skipped in every run, so it cannot fail"})
		case skipped[t] > 0:
			excluded = append(excluded, Excluded{t.String(), fmt.Sprintf("changed result: skipped in %d of %d runs, passed in the others", skipped[t], n)})
		default:
			universe = append(universe, t)
		}
	}
	return
}

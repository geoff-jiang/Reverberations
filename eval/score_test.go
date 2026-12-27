package main

import (
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/gotest"
)

func tt(dir, name string) Test { return Test{dir, name} }

func ev(action, pkg, test string) string {
	s := `{"Action":"` + action + `","Package":"` + pkg + `"`
	if test != "" {
		s += `,"Test":"` + test + `"`
	}
	return s + "}\n"
}

func parse(t *testing.T, in string) []map[string]*gotest.PkgRun {
	t.Helper()
	segs, err := gotest.Parse(strings.NewReader(in), "m")
	if err != nil {
		t.Fatal(err)
	}
	return segs
}

// A panic in TestB stops package "m": TestC and TestD never run. A failed subtest
// fails TestS. Package m/third fails without naming a test (TestMain or init).
// TestE is paused, not running, when the package stops, so it is not the culprit.
const suiteEvents = `not json at all
` + `{"Action":"start","Package":"m"}` + "\n" +
	`{"Action":"run","Package":"m","Test":"TestA"}` + "\n" +
	`{"Action":"pass","Package":"m","Test":"TestA"}` + "\n" +
	`{"Action":"run","Package":"m","Test":"TestE"}` + "\n" +
	`{"Action":"pause","Package":"m","Test":"TestE"}` + "\n" +
	`{"Action":"run","Package":"m","Test":"TestB"}` + "\n" +
	`{"Action":"output","Package":"m","Test":"TestB","Output":"panic: boom\n"}` + "\n" +
	`{"Action":"fail","Package":"m"}` + "\n" +
	`{"Action":"run","Package":"m/sub","Test":"TestS"}` + "\n" +
	`{"Action":"run","Package":"m/sub","Test":"TestS/ok"}` + "\n" +
	`{"Action":"pass","Package":"m/sub","Test":"TestS/ok"}` + "\n" +
	`{"Action":"run","Package":"m/sub","Test":"TestS/bad"}` + "\n" +
	`{"Action":"fail","Package":"m/sub","Test":"TestS/bad"}` + "\n" +
	`{"Action":"run","Package":"m/sub","Test":"TestP"}` + "\n" +
	`{"Action":"run","Package":"m/sub","Test":"TestP/one"}` + "\n" +
	`{"Action":"pass","Package":"m/sub","Test":"TestP/one"}` + "\n" +
	`{"Action":"pass","Package":"m/sub","Test":"TestP"}` + "\n" +
	`{"Action":"fail","Package":"m/sub"}` + "\n" +
	`{"Action":"fail","Package":"m/third"}` + "\n"

func TestObservePanicSubtestAndPackageFailure(t *testing.T) {
	universe := []Test{
		tt(".", "TestA"), tt(".", "TestB"), tt(".", "TestC"), tt(".", "TestD"), tt(".", "TestE"),
		tt("sub", "TestS"), tt("sub", "TestP"),
		tt("third", "T1"), tt("third", "T2"),
		tt("clean", "TestZ"), // package absent from the run
	}
	segs := parse(t, suiteEvents)
	if len(segs) != 1 {
		t.Fatalf("segments = %d, want 1", len(segs))
	}
	run := segs[0]
	if got := run["."].InFlight; !reflect.DeepEqual(got, []string{"TestB"}) {
		t.Errorf("in flight = %v, want [TestB] (TestE is paused)", got)
	}
	// TestB panicked: failing. TestS: a subtest failed. third: whole package. TestP passes.
	// TestC, TestD, TestE never ran, and the whole "clean" package is missing: not observed.
	failing, unobserved := Observe(universe, run, nil)
	wantFail := []Test{tt(".", "TestB"), tt("sub", "TestS"), tt("third", "T1"), tt("third", "T2")}
	wantUnobs := []Test{tt(".", "TestC"), tt(".", "TestD"), tt(".", "TestE"), tt("clean", "TestZ")}
	if !reflect.DeepEqual(failing, wantFail) {
		t.Errorf("failing = %v, want %v", failing, wantFail)
	}
	if !reflect.DeepEqual(unobserved, wantUnobs) {
		t.Errorf("unobserved = %v, want %v", unobserved, wantUnobs)
	}
	// Rerun alone: TestD fails, the others pass, TestE was never rerun.
	reruns := map[Test]gotest.Outcome{tt(".", "TestC"): gotest.Pass, tt(".", "TestD"): gotest.Fail, tt("clean", "TestZ"): gotest.Skip}
	failing, unobserved = Observe(universe, run, reruns)
	wantFail = []Test{tt(".", "TestB"), tt(".", "TestD"), tt("sub", "TestS"), tt("third", "T1"), tt("third", "T2")}
	if !reflect.DeepEqual(failing, wantFail) || !reflect.DeepEqual(unobserved, []Test{tt(".", "TestE")}) {
		t.Errorf("after rerun: failing = %v, unobserved = %v", failing, unobserved)
	}
}

func TestObserveTestMainAfterPassingTests(t *testing.T) {
	// Every test passed, but the package failed with no test named: TestMain's exit code.
	// That fails the whole package.
	in := ev("run", "m", "TestA") + ev("pass", "m", "TestA") + ev("fail", "m", "")
	failing, _ := Observe([]Test{tt(".", "TestA")}, parse(t, in)[0], nil)
	if len(failing) != 1 {
		t.Errorf("failing = %v, want TestA", failing)
	}
}

// universe: "." T1-T4, a T5-T7, b T8-T10. Failing: .::T2, a::T5, b::T9.
var (
	universe = []Test{tt(".", "T1"), tt(".", "T2"), tt(".", "T3"), tt(".", "T4"),
		tt("a", "T5"), tt("a", "T6"), tt("a", "T7"), tt("b", "T8"), tt("b", "T9"), tt("b", "T10")}
	failing3 = []Test{tt(".", "T2"), tt("a", "T5"), tt("b", "T9")}
)

func TestScoreBreakage(t *testing.T) {
	cases := []struct {
		name         string
		plan         Plan
		failing      []Test
		changed      []string
		inconclusive bool
		status       string
		want         map[string]ApproachScore
		failedNames  []string // approaches that must be named as failed (besides those of a failed CLI)
	}{
		{
			name:    "exit 0, no gap",
			plan:    Plan{Exit: 0, Targeted: []Test{tt(".", "T2"), tt("a", "T5")}, BroaderDirs: []string{"."}},
			failing: failing3, changed: []string{"."}, status: "scored",
			want: map[string]ApproachScore{
				Targeted:    {Selected: 2, Share: .2, Missed: []string{"b::T9"}},
				WithBroader: {Selected: 5, Share: .5, Missed: []string{"b::T9"}},
				ChangedOnly: {Selected: 4, Share: .4, Missed: []string{"a::T5", "b::T9"}},
			},
		},
		{
			name:    "exit 3 is still scored",
			plan:    Plan{Exit: 3, Gaps: 1, Targeted: []Test{tt(".", "T2")}, BroaderDirs: []string{".", "a"}},
			failing: failing3, changed: []string{"a"}, status: "scored",
			want: map[string]ApproachScore{
				Targeted:    {Selected: 1, Share: .1, Missed: []string{"a::T5", "b::T9"}},
				WithBroader: {Selected: 7, Share: .7, Missed: []string{"b::T9"}},
				ChangedOnly: {Selected: 3, Share: .3, Missed: []string{".::T2", "b::T9"}},
			},
		},
		{
			name: "a targeted test outside the universe selects nothing",
			plan: Plan{Exit: 0, Targeted: []Test{tt(".", "Flaky")}}, failing: []Test{tt("b", "T8")}, changed: []string{"b"}, status: "scored",
			want: map[string]ApproachScore{
				Targeted:    {Selected: 0, Share: 0, Missed: []string{"b::T8"}},
				WithBroader: {Selected: 0, Share: 0, Missed: []string{"b::T8"}},
				ChangedOnly: {Selected: 3, Share: .3, Missed: []string{}},
			},
		},
		{
			name: "no test fails: uncaught", plan: Plan{Exit: 0, BroaderDirs: []string{"."}}, changed: []string{"."}, status: "uncaught",
			want: map[string]ApproachScore{
				Targeted:    {Selected: 0, Share: 0, Missed: []string{}},
				WithBroader: {Selected: 4, Share: .4, Missed: []string{}},
				ChangedOnly: {Selected: 4, Share: .4, Missed: []string{}},
			},
		},
		// the CLI's two approaches have no plan; changed-packages needs none and is still scored
		{name: "exit 1 is a failed analysis", plan: Plan{Exit: 1}, failing: failing3, status: "analysis_failed",
			want: map[string]ApproachScore{ChangedOnly: {Selected: 0, Share: 0, Missed: []string{".::T2", "a::T5", "b::T9"}}}},
		{name: "exit 2 is a failed analysis", plan: Plan{Exit: 2}, failing: failing3, changed: []string{"a"}, status: "analysis_failed",
			want: map[string]ApproachScore{ChangedOnly: {Selected: 3, Share: .3, Missed: []string{".::T2", "b::T9"}}}},
		{
			name: "ripple modes are scored by the tests they select; a failed mode has no selection",
			plan: Plan{Exit: 0,
				Ripple: map[string]map[Test]bool{RippleCHA: {tt(".", "T2"): true, tt("a", "T5"): true, tt("b", "NotInSuite"): true}},
				Failed: map[string]bool{RippleRTA: true}},
			failing: failing3, changed: []string{"."}, status: "scored",
			want:        map[string]ApproachScore{RippleCHA: {Selected: 2, Share: .2, Missed: []string{"b::T9"}}},
			failedNames: []string{RippleRTA},
		},
		{name: "suite timed out", plan: Plan{Exit: 0}, failing: failing3, inconclusive: true, status: "inconclusive"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := ScoreBreakage(c.plan, universe, c.failing, nil, c.changed, c.inconclusive)
			if s.Status != c.status {
				t.Fatalf("status = %s, want %s", s.Status, c.status)
			}
			if len(c.want) == 0 && len(s.Approaches) != 0 {
				t.Fatalf("approaches = %v, want none", s.Approaches)
			}
			for _, name := range c.failedNames {
				if _, ok := s.Approaches[name]; ok || !contains(s.Failed, name) {
					t.Errorf("%s should have no score and be named in Failed %v; approaches %v", name, s.Failed, s.Approaches)
				}
			}
			for name, w := range c.want {
				got := s.Approaches[name]
				if got.Selected != w.Selected || math.Abs(got.Share-w.Share) > 1e-9 || !reflect.DeepEqual(got.Missed, w.Missed) {
					t.Errorf("%s = %+v, want %+v", name, got, w)
				}
			}
		})
	}
}

func TestAggregate(t *testing.T) {
	s1 := ScoreBreakage(Plan{Exit: 0, Targeted: []Test{tt(".", "T2"), tt("a", "T5")}, BroaderDirs: []string{"."}}, universe, failing3, nil, []string{"."}, false)
	s2 := ScoreBreakage(Plan{Exit: 3, Gaps: 1, Targeted: []Test{tt(".", "T2")}, BroaderDirs: []string{".", "a"}}, universe, failing3, nil, []string{"a"}, false)
	s3 := ScoreBreakage(Plan{Exit: 1}, universe, failing3, []Test{tt("b", "T8")}, []string{"."}, false)
	s4 := ScoreBreakage(Plan{Exit: 0, BroaderDirs: []string{"."}}, universe, nil, nil, []string{"."}, false)
	s5 := ScoreBreakage(Plan{Exit: 0}, universe, failing3, nil, []string{"."}, true)
	tot := Aggregate([]BreakageScore{s1, s2, s3, s4, s5})
	if tot.Breakages != 5 || tot.Scored != 2 || tot.Uncaught != 1 || tot.AnalysisFailed != 1 || tot.AnalysisFailedFailing != 3 || tot.Inconclusive != 1 || tot.NotObserved != 1 {
		t.Fatalf("counts = %+v", tot)
	}
	want := map[string]ApproachTotals{
		// failing 3+3; missed 1+2; both breakages miss; plan 1 had no gap, plan 2 had one.
		Targeted: {Missed: 3, Failing: 6, MissShare: .5, BreakagesWithMiss: 2, Scored: 2, Selections: 3, AnalysisFailed: 1, FailedFailing: 3, SelectedMedian: .1, SelectedMean: .1, HasPlan: true, Unexplained: 1},
		// missed 1+1; shares .5, .7, .4 (s4 is uncaught: a share, no failing test)
		WithBroader: {Missed: 2, Failing: 6, MissShare: 2.0 / 6, BreakagesWithMiss: 2, Scored: 2, Selections: 3, AnalysisFailed: 1, FailedFailing: 3, SelectedMedian: .5, SelectedMean: (.5 + .7 + .4) / 3, HasPlan: true, Unexplained: 1},
		// the failed CLI analysis (s3, "." changed) still counts here: missed 2+2+2 of 9; shares .4, .3, .4, .4; no plan, so nothing is unexplained
		ChangedOnly: {Missed: 6, Failing: 9, MissShare: 6.0 / 9, BreakagesWithMiss: 3, Scored: 3, Selections: 4, SelectedMedian: .4, SelectedMean: (.4 + .3 + .4 + .4) / 4},
	}
	if len(tot.Approaches) != 3 {
		t.Errorf("approaches that were not run are listed: %+v", tot.Approaches)
	}
	for _, a := range tot.Approaches {
		w := want[a.Name]
		w.Name = a.Name
		if a.Missed != w.Missed || a.Failing != w.Failing || a.BreakagesWithMiss != w.BreakagesWithMiss || a.HasPlan != w.HasPlan || a.Unexplained != w.Unexplained ||
			a.Scored != w.Scored || a.Selections != w.Selections || a.AnalysisFailed != w.AnalysisFailed || a.FailedFailing != w.FailedFailing ||
			math.Abs(a.MissShare-w.MissShare) > 1e-9 || math.Abs(a.SelectedMedian-w.SelectedMedian) > 1e-9 || math.Abs(a.SelectedMean-w.SelectedMean) > 1e-9 {
			t.Errorf("%s = %+v, want %+v", a.Name, a, w)
		}
	}
}

func TestMedian(t *testing.T) {
	for _, c := range []struct {
		in   []float64
		want float64
	}{{nil, 0}, {[]float64{3}, 3}, {[]float64{4, 1, 3}, 3}, {[]float64{4, 1, 3, 2}, 2.5}} {
		if got := median(c.in); got != c.want {
			t.Errorf("median(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestStableTests(t *testing.T) {
	run := func(res map[string]gotest.Outcome, failed bool) map[string]*gotest.PkgRun {
		return map[string]*gotest.PkgRun{".": {Failed: failed, Results: res}}
	}
	runs := []map[string]*gotest.PkgRun{
		run(map[string]gotest.Outcome{"Ok": gotest.Pass, "Flaky": gotest.Pass, "Sometimes": gotest.Skip, "Never": gotest.Skip, "Late": gotest.Pass}, false),
		run(map[string]gotest.Outcome{"Ok": gotest.Pass, "Flaky": gotest.Fail, "Sometimes": gotest.Pass, "Never": gotest.Skip, "Late": gotest.Pass}, true),
		run(map[string]gotest.Outcome{"Ok": gotest.Pass, "Flaky": gotest.Pass, "Sometimes": gotest.Pass, "Never": gotest.Skip}, false), // Late did not appear
	}
	universe, excluded := StableTests(runs)
	if want := []Test{tt(".", "Ok")}; !reflect.DeepEqual(universe, want) {
		t.Errorf("universe = %v, want %v", universe, want)
	}
	want := []Excluded{
		{".::Flaky", "failed in 1 of 3 runs"},
		{".::Late", "not observed in 1 of 3 runs"},
		{".::Never", "skipped in every run, so it cannot fail"},
		{".::Sometimes", "changed result: skipped in 1 of 3 runs, passed in the others"},
	}
	if !reflect.DeepEqual(excluded, want) {
		t.Errorf("excluded = %v, want %v", excluded, want)
	}
}

func TestSavedDeterminismBelongsToItsRun(t *testing.T) {
	e := &evaluator{anDir: t.TempDir()}
	smp := &Sampling{Breakages: []Breakage{{ID: 1}}}
	recs := []Record{{Breakage: Breakage{ID: 1}}}
	recs[0].PlanSHA256 = "aa"
	id := runID(smp, recs)
	if e.loadDeterminism(id) != nil {
		t.Fatal("found a check that was never saved")
	}
	if err := writeJSON(e.detPath(), &Determinism{Checked: true, SamplingIdentical: true, PlansChecked: 1, PlansIdentical: 1, RunID: id}); err != nil {
		t.Fatal(err)
	}
	if d := e.loadDeterminism(id); d == nil || d.PlansIdentical != 1 {
		t.Errorf("saved check not found: %+v", d)
	}
	// other plans, other breakages, or a file without an id: not reused
	recs[0].PlanSHA256 = "bb"
	if e.loadDeterminism(runID(smp, recs)) != nil {
		t.Error("reused a check made for other plans")
	}
	smp.Breakages[0].ID = 2
	if e.loadDeterminism(runID(smp, recs)) != nil {
		t.Error("reused a check made for other breakages")
	}
}

func TestConfirm(t *testing.T) {
	a, b, c := Test{"p", "TestA"}, Test{"p", "TestB"}, Test{"q", "TestC"}
	yes, no := Confirm([]Test{a, b, c}, map[Test]bool{a: true, c: true})
	if !reflect.DeepEqual(yes, []Test{a, c}) || !reflect.DeepEqual(no, []Test{b}) {
		t.Fatalf("confirmed %v, unconfirmed %v", yes, no)
	}
}

func TestShardsCoverEveryBreakageOnce(t *testing.T) {
	seen := map[int]int{}
	for _, v := range []string{"1/3", "2/3", "3/3"} {
		s, err := parseShard(v)
		if err != nil {
			t.Fatal(err)
		}
		for id := 1; id <= 10; id++ {
			if s.Has(id) {
				seen[id]++
			}
		}
	}
	for id := 1; id <= 10; id++ {
		if seen[id] != 1 {
			t.Errorf("breakage %d is in %d shards", id, seen[id])
		}
	}
	if all, err := parseShard(""); err != nil || !all.Has(7) {
		t.Errorf("no -shard must mean every breakage (%v)", err)
	}
	for _, v := range []string{"0/3", "4/3", "1", "a/b", "1/0"} {
		if _, err := parseShard(v); err == nil {
			t.Errorf("-shard %q accepted", v)
		}
	}
}

func TestWithoutMovesTestsToNotObserved(t *testing.T) {
	r := SuiteRecord{Failing: []string{".::TestA", ".::TestB"}, NotObserved: []string{".::TestC"}}
	got := r.without([]string{".::TestB"})
	if !reflect.DeepEqual(got.Failing, []string{".::TestA"}) || !reflect.DeepEqual(got.NotObserved, []string{".::TestC", ".::TestB"}) {
		t.Fatalf("%+v", got)
	}
	if same := r.without(nil); !reflect.DeepEqual(same, r) {
		t.Fatalf("nothing to move, but %+v", same)
	}
}

func TestOverallCountsAFailedAnalysisAsMissed(t *testing.T) {
	universe := []Test{{"p", "TestA"}, {"p", "TestB"}}
	hit := ScoreBreakage(Plan{Targeted: universe[:1]}, universe, universe[:1], nil, []string{"p"}, false)
	none := ScoreBreakage(Plan{Exit: 1}, universe, universe, nil, []string{"p"}, false)
	r := &Results{Totals: Aggregate([]BreakageScore{hit, none}), Breakages: []Record{{Score: hit}, {Score: none}}}
	var b strings.Builder
	overall(&b, []*Results{r})
	if want := "| targeted | 1 of 3 | 33.3% | 33.3% | 1 of 2 |"; !strings.Contains(b.String(), want) {
		t.Fatalf("want %q in\n%s", want, b.String())
	}
}

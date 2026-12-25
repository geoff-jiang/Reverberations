// Command eval measures how many failing tests the plan of `reverberations plan`
// misses on a real repository. It makes small deliberate breakages, plans each
// one with the built CLI (through its public interface only), runs the whole
// suite in Docker, and scores the plan. See "Evaluation" in SPEC.md.
//
//	go run ./eval -repo chi -seed 1 -n 30
//
// The evaluator is resumable: every stage and every finished breakage is saved
// in the work directory, and a second run continues where the first stopped.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"log"
	"os"
	"os/signal"
	"os/user"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"time"
)

type repoSpec struct{ Name, URL, Commit string }

// shortcut: only chi is known; #13 adds restic and GitHub CLI here, with the
// root-module subdirectory if it is not the repository root.
var repos = map[string]repoSpec{
	"chi": {"chi", "https://github.com/go-chi/chi.git", "7a71d40"},
}

const baselineRuns = 5

func main() { os.Exit(run()) }

func run() int {
	repoName := flag.String("repo", "chi", "repository to evaluate")
	seed := flag.Uint64("seed", 1, "seed for sampling the breakages")
	n := flag.Int("n", 30, "number of breakages")
	work := flag.String("work", "eval-work", "work directory (checkouts, caches, saved results)")
	out := flag.String("out", "eval/results", "directory for the results JSON and Markdown")
	verify := flag.Bool("verify", false, "also sample and plan a second time and compare (determinism)")
	flag.Parse()
	repo, ok := repos[*repoName]
	if !ok {
		log.Printf("unknown repo %q", *repoName)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.SetFlags(log.Ltime)
	if err := evaluate(ctx, repo, *seed, *n, *work, *out, *verify); err != nil {
		log.Printf("error: %v", err)
		return 1
	}
	return 0
}

// Breakage is one sampled, compiling breakage.
type Breakage struct {
	ID int `json:"id"`
	Candidate
	Diff string `json:"diff"`
}

// Meta ties a work directory to one run, so a resume never mixes two.
type Meta struct {
	Repo   string `json:"repo"`
	Commit string `json:"commit"`
	Seed   uint64 `json:"seed"`
	N      int    `json:"n"`
	Image  string `json:"image"`
}

type Baseline struct {
	Runs     int        `json:"runs"`
	Universe []Test     `json:"universe"`
	Excluded []Excluded `json:"excluded"`
	Seen     int        `json:"tests_seen"`
	Seconds  []float64  `json:"suite_seconds"`
}

type Sampling struct {
	Shares     map[string]int  `json:"shares"`
	Categories []CategoryStats `json:"categories"`
	Breakages  []Breakage      `json:"breakages"`
}

// PlanSummary is what is kept of a plan; the full JSON is in the work directory.
type PlanSummary struct {
	Result              string   `json:"result"`
	ChangedFunctions    []string `json:"changed_functions"`
	ChangedDeclarations []string `json:"changed_declarations"`
	TargetedTests       int      `json:"targeted_tests"`
	TargetedReason      string   `json:"targeted_reason,omitempty"`
	TargetedDirs        []string `json:"targeted_dirs"`
	BroaderDirs         []string `json:"broader_dirs"`
	Gaps                []string `json:"gaps"`
	Recommendations     []string `json:"recommendations"`
}

type SuiteInfo struct {
	Seconds  float64 `json:"seconds"`
	TimedOut bool    `json:"timed_out,omitempty"`
	Reruns   int     `json:"tests_rerun_alone"` // not observed in the full run, then run one by one
}

// Record is everything about one breakage; it is the saved unit of progress.
type Record struct {
	Breakage
	Analysis    CLIRun        `json:"analysis"`
	PlanSHA256  string        `json:"plan_sha256"`
	Plan        *PlanSummary  `json:"plan,omitempty"`
	Suite       SuiteInfo     `json:"suite"`
	Failing     []string      `json:"failing_tests"`
	NotObserved []string      `json:"not_observed_tests"`
	Score       BreakageScore `json:"score"`
}

func evaluate(ctx context.Context, repo repoSpec, seed uint64, n int, work, outDir string, verify bool) error {
	e, err := setup(ctx, repo, work)
	if err != nil {
		return err
	}
	defer func() {
		if err := (&evaluator{ctx: context.Background(), src: e.src}).restore(); err != nil {
			log.Printf("restoring the checkout: %v", err)
		}
	}()
	meta := Meta{repo.Name, e.commit, seed, n, image}
	var old Meta
	if readJSON(filepath.Join(work, "meta.json"), &old) == nil && old != meta {
		return fmt.Errorf("%s holds another run (%+v); use another -work", work, old)
	}
	if err := writeJSON(filepath.Join(work, "meta.json"), meta); err != nil {
		return err
	}

	log.Printf("fetching modules (the only step with network)")
	if r, err := e.docker(15*time.Minute, true, "go", "mod", "download"); err != nil || r.Exit != 0 || r.TimedOut {
		return fmt.Errorf("go mod download failed: %v exit %d %s", err, r.Exit, tail(r.Stderr, 800))
	}

	base, err := e.baseline()
	if err != nil {
		return err
	}
	log.Printf("baseline: %d tests stable, %d excluded", len(base.Universe), len(base.Excluded))

	smp, err := e.sampling(n, seed)
	if err != nil {
		return err
	}
	var recs []Record
	for _, b := range smp.Breakages {
		rec, err := e.measure(b, base.Universe)
		if err != nil {
			return err
		}
		recs = append(recs, rec)
	}
	var det *Determinism
	if verify {
		if det, err = e.determinism(n, seed, smp, recs); err != nil {
			return err
		}
	} else {
		det = e.loadDeterminism(runID(smp, recs))
	}
	res := e.results(meta, base, smp, recs, det)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	stem := filepath.Join(outDir, fmt.Sprintf("%s-seed%d", repo.Name, seed))
	if err := writeJSON(stem+".json", res); err != nil {
		return err
	}
	if err := os.WriteFile(stem+".md", []byte(markdown(res, loadCauses(stem+"-causes.json"))), 0o644); err != nil {
		return err
	}
	log.Printf("wrote %s.json and %s.md", stem, stem)
	return nil
}

// setup prepares the work directory: the checkout at the pinned commit, the
// built CLI and the cache directories.
func setup(ctx context.Context, repo repoSpec, work string) (*evaluator, error) {
	work, err := filepath.Abs(work)
	if err != nil {
		return nil, err
	}
	u, err := user.Current()
	if err != nil {
		return nil, err
	}
	w := filepath.Join(work, repo.Name)
	e := &evaluator{ctx: ctx, repo: repo, work: w, src: filepath.Join(w, "src"), rv: filepath.Join(w, "reverberations"),
		cache: filepath.Join(w, "gocache"), mod: filepath.Join(w, "gomod"), uid: u.Uid + ":" + u.Gid,
		// The machine is shared: the CLI and the go commands it starts use at most 8 CPUs.
		cliEnv: []string{"GOMAXPROCS=8"}}
	for _, d := range []string{e.cache, e.mod, filepath.Join(w, "results"), filepath.Join(w, "plans")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	if _, err := os.Stat(filepath.Join(e.src, ".git")); err != nil {
		log.Printf("cloning %s", repo.URL)
		if _, err := e.sh(w, "git", "clone", "-q", repo.URL, "src"); err != nil {
			return nil, err
		}
	}
	if _, err := e.sh(e.src, "git", "checkout", "-q", "--detach", repo.Commit); err != nil {
		return nil, err
	}
	if err := e.restore(); err != nil {
		return nil, err
	}
	full, err := e.sh(e.src, "git", "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	e.commit = strings.TrimSpace(full)
	gomod, err := os.ReadFile(filepath.Join(e.src, "go.mod"))
	if err != nil {
		return nil, err
	}
	m := regexp.MustCompile(`(?m)^module\s+(\S+)`).FindSubmatch(gomod)
	if m == nil {
		return nil, fmt.Errorf("no module line in go.mod")
	}
	e.module = string(m[1])
	if _, err := os.Stat("cmd/reverberations"); err != nil {
		return nil, fmt.Errorf("run from the root of the Reverberations repository: %v", err)
	}
	if _, err := e.sh(".", "go", "build", "-o", e.rv, "./cmd/reverberations"); err != nil {
		return nil, err
	}
	if _, err := e.sh(".", "docker", "image", "inspect", image); err != nil {
		log.Printf("pulling %s", image)
		if _, err := e.sh(".", "docker", "pull", "-q", image); err != nil {
			return nil, err
		}
	}
	// The environment is recorded when the work directory starts, so a resumed or
	// regenerated report keeps the provenance of the runs it holds. The CLI must
	// not have changed since.
	cur, err := e.environment()
	if err != nil {
		return nil, err
	}
	e.info = cur
	var saved Environment
	if p := filepath.Join(w, "environment.json"); readJSON(p, &saved) == nil {
		if saved.ToolSource != cur.ToolSource {
			return nil, fmt.Errorf("the CLI changed since %s was started (source %s, now %s); use another -work", work, saved.ToolSource, cur.ToolSource)
		}
		e.info = saved
	} else if err := writeJSON(p, cur); err != nil {
		return nil, err
	}
	return e, nil
}

// Environment records what produced the results.
type Environment struct {
	ToolCommit    string   `json:"tool_commit"`
	ToolSource    string   `json:"tool_source_trees"` // git trees of cmd/ and internal/: what the CLI is made of
	ToolDirty     bool     `json:"tool_dirty"`        // uncommitted changes outside eval/
	ToolGo        string   `json:"go_version_host"`
	DockerImage   string   `json:"docker_image"`
	DockerImageID string   `json:"docker_image_id"`
	DockerGo      string   `json:"go_version_docker"`
	DockerLimits  string   `json:"docker_limits"`
	CLIEnv        []string `json:"cli_env"`
}

func (e *evaluator) environment() (Environment, error) {
	var env Environment
	c, err := e.sh(".", "git", "rev-parse", "HEAD")
	if err != nil {
		return env, err
	}
	env.ToolCommit = strings.TrimSpace(c)
	trees, err := e.sh(".", "git", "rev-parse", "HEAD:cmd", "HEAD:internal", "HEAD:go.mod")
	if err != nil {
		return env, err
	}
	env.ToolSource = strings.Join(strings.Fields(trees), " ")
	d, err := e.sh(".", "git", "status", "--porcelain", "--", ".", ":(exclude)eval")
	if err != nil {
		return env, err
	}
	env.ToolDirty = strings.TrimSpace(d) != ""
	g, _ := e.sh(".", "go", "version")
	env.ToolGo = strings.TrimSpace(g)
	id, _ := e.sh(".", "docker", "image", "inspect", "--format", "{{.Id}}", image)
	env.DockerImage, env.DockerImageID = image, strings.TrimSpace(id)
	r, err := e.docker(2*time.Minute, false, "go", "version")
	if err != nil {
		return env, err
	}
	env.DockerGo = strings.TrimSpace(string(r.Stdout))
	env.DockerLimits = fmt.Sprintf("--network none, user %s, --cpus %s, --memory %s, read-only root, source mounted read-only", e.uid, dockerCPUs, dockerMem)
	env.CLIEnv = e.cliEnv
	return env, nil
}

// baseline runs the unchanged suite several times and keeps the tests that pass every time.
func (e *evaluator) baseline() (*Baseline, error) {
	p := filepath.Join(e.work, "baseline.json")
	var b Baseline
	if readJSON(p, &b) == nil {
		return &b, nil
	}
	var runs []map[string]*PkgRun
	for i := 0; i < baselineRuns; i++ {
		start := time.Now()
		r, err := e.goTest(suiteLimit, "-json", "-timeout=10m")
		if err != nil {
			return nil, err
		}
		if r.TimedOut {
			return nil, fmt.Errorf("baseline run %d timed out", i+1)
		}
		segs, err := ParseTestJSON(strings.NewReader(string(r.Stdout)), e.module)
		if err != nil || len(segs) == 0 {
			return nil, fmt.Errorf("baseline run %d: no test results (%v) %s", i+1, err, tail(r.Stderr, 500))
		}
		runs = append(runs, segs[0])
		b.Seconds = append(b.Seconds, time.Since(start).Seconds())
		log.Printf("baseline run %d/%d done", i+1, baselineRuns)
	}
	b.Runs = baselineRuns
	b.Universe, b.Excluded = StableTests(runs)
	b.Seen = len(b.Universe) + len(b.Excluded)
	if len(b.Universe) == 0 {
		return nil, fmt.Errorf("no test passes in every baseline run")
	}
	return &b, writeJSON(p, b)
}

// sampling draws the breakages, or loads them when an earlier run drew them.
func (e *evaluator) sampling(n int, seed uint64) (*Sampling, error) {
	p := filepath.Join(e.work, "breakages.json")
	var s Sampling
	if readJSON(p, &s) == nil {
		return &s, nil
	}
	if err := e.drawSample(n, seed, &s); err != nil {
		return nil, err
	}
	return &s, writeJSON(p, s)
}

func (e *evaluator) drawSample(n int, seed uint64, s *Sampling) error {
	if err := e.restore(); err != nil {
		return err
	}
	files, err := SourceFiles(e.src)
	if err != nil {
		return err
	}
	cands, err := Enumerate(e.src, files)
	if err != nil {
		return err
	}
	log.Printf("%d candidate breakages in %d files", len(cands), len(files))
	diffs := map[Edit]string{}
	var fatal error
	accept := func(c Candidate) (reason string) {
		if fatal != nil || e.ctx.Err() != nil {
			return "aborted"
		}
		defer func() {
			if err := e.restore(); err != nil && fatal == nil {
				fatal = err
			}
		}()
		diff, err := e.apply(c)
		if err != nil {
			fatal = err
			return "error"
		}
		src, _ := os.ReadFile(filepath.Join(e.src, filepath.FromSlash(c.File)))
		if _, err := parser.ParseFile(token.NewFileSet(), c.File, src, 0); err != nil {
			return "does not parse"
		}
		reason, err = e.compiles()
		if err != nil {
			fatal = err
			return "error"
		}
		if reason == "" {
			diffs[c.Edit] = diff
		}
		log.Printf("  %-9s %-17s %s:%d: %s", c.Category, c.Operator, c.File, c.Line, map[bool]string{true: "accepted", false: "rejected: " + reason}[reason == ""])
		return reason
	}
	chosen, stats := Sample(cands, n, seed, accept)
	if fatal != nil {
		return fatal
	}
	if e.ctx.Err() != nil {
		return e.ctx.Err()
	}
	s.Shares, s.Categories = Shares(n), stats
	for i, c := range chosen {
		s.Breakages = append(s.Breakages, Breakage{ID: i + 1, Candidate: c, Diff: diffs[c.Edit]})
	}
	return nil
}

// measure applies one breakage, plans it, runs the suite and scores it. A
// finished breakage is saved and never run again.
func (e *evaluator) measure(b Breakage, universe []Test) (Record, error) {
	p := filepath.Join(e.work, "results", fmt.Sprintf("%03d.json", b.ID))
	var rec Record
	if readJSON(p, &rec) == nil {
		return rec, nil
	}
	if err := e.restore(); err != nil {
		return rec, err
	}
	defer e.restore()
	log.Printf("breakage %d: %s %s:%d", b.ID, b.Operator, b.File, b.Line)
	if _, err := e.apply(b.Candidate); err != nil {
		return rec, err
	}
	rec.Breakage = b
	plan, err := e.plan(&rec, "plans")
	if err != nil {
		return rec, err
	}
	start := time.Now()
	r, err := e.goTest(suiteLimit, "-json", "-timeout=10m")
	if err != nil {
		return rec, err
	}
	segs, err := ParseTestJSON(strings.NewReader(string(r.Stdout)), e.module)
	if err != nil {
		return rec, err
	}
	run := map[string]*PkgRun{}
	if len(segs) > 0 {
		run = segs[0]
	}
	failing, unobserved := Observe(universe, run, nil)
	rec.Suite.TimedOut = r.TimedOut
	if len(unobserved) > 0 && !r.TimedOut {
		// A panic, os.Exit or timeout stopped a package early: run what it never ran, one test at a time.
		rec.Suite.Reruns = len(unobserved)
		byDir := map[string][]string{}
		var dirs []string
		for _, t := range unobserved {
			if byDir[t.Dir] == nil {
				dirs = append(dirs, t.Dir)
			}
			byDir[t.Dir] = append(byDir[t.Dir], t.Name)
		}
		reruns := map[Test]Outcome{}
		for _, d := range dirs {
			got, err := e.rerun(d, byDir[d])
			if err != nil {
				return rec, err
			}
			for name, o := range got {
				reruns[Test{d, name}] = o
			}
		}
		failing, unobserved = Observe(universe, run, reruns)
	}
	rec.Suite.Seconds = time.Since(start).Seconds()
	rec.Failing, rec.NotObserved = names(failing), names(unobserved)
	rec.Score = ScoreBreakage(plan, universe, failing, unobserved, []string{dirOf(b.File)}, r.TimedOut)
	if err := e.restore(); err != nil {
		return rec, err
	}
	log.Printf("  exit %d, %d failing, %d not observed, status %s, cli %.1fs %dMB", rec.Analysis.Exit, len(failing), len(unobserved), rec.Score.Status, float64(rec.Analysis.WallMS)/1000, rec.Analysis.MaxRSSMB)
	return rec, writeJSON(p, rec)
}

func names(ts []Test) []string {
	out := []string{}
	for _, t := range ts {
		out = append(out, t.String())
	}
	return out
}

func dirOf(file string) string { return path.Dir(file) }

// plan runs the CLI on the working tree and fills the analysis fields of rec.
func (e *evaluator) plan(rec *Record, dir string) (Plan, error) {
	r, err := e.runCLI()
	if err != nil {
		return Plan{}, err
	}
	sum := sha256.Sum256(r.Stdout)
	rec.Analysis, rec.PlanSHA256 = r, hex.EncodeToString(sum[:])
	rec.Analysis.Stdout = nil
	if r.Exit != 0 && r.Exit != 3 {
		return Plan{Exit: r.Exit}, nil
	}
	if err := os.MkdirAll(filepath.Join(e.work, dir), 0o755); err != nil {
		return Plan{}, err
	}
	if err := os.WriteFile(filepath.Join(e.work, dir, fmt.Sprintf("%03d.json", rec.ID)), r.Stdout, 0o644); err != nil {
		return Plan{}, err
	}
	var pj planJSON
	if err := json.Unmarshal(r.Stdout, &pj); err != nil {
		return Plan{}, fmt.Errorf("the plan is not JSON (exit %d): %v", r.Exit, err)
	}
	p, sum2 := pj.toPlan(r.Exit)
	rec.Plan = &sum2
	return p, nil
}

// planJSON is the part of `reverberations plan --json` the evaluator reads.
type planJSON struct {
	Result           string `json:"result"`
	ChangedFunctions []struct {
		Package, Receiver, Name, File string
		Line                          int
		Removed                       bool
	} `json:"changed_functions"`
	ChangedDeclarations []struct {
		Kind, Package, Name, File string
		Removed                   bool
	} `json:"changed_declarations"`
	Targeted struct {
		Tests []struct {
			Name    string
			Argv    []string
			RunFrom string `json:"run_from"`
		}
		Reason string
	}
	Broader struct {
		Packages []struct {
			Argv    []string
			RunFrom string `json:"run_from"`
		}
	}
	Gaps []struct {
		File   string
		Line   int
		Reason string
		Kind   string
	}
	Recommendations []struct{ Kind string }
}

// runDir turns a recommended `go test <dir>` into a directory relative to the module.
// shortcut: the root module is at the repository root, so run_from is "." and
// directories need no re-basing; upgrade when a repository's module is in a subdirectory.
func runDir(runFrom string, argv []string) string {
	if len(argv) < 3 {
		return "?"
	}
	return path.Join(runFrom, argv[2])
}

func (pj *planJSON) toPlan(exit int) (Plan, PlanSummary) {
	p := Plan{Exit: exit, Gaps: len(pj.Gaps)}
	s := PlanSummary{Result: pj.Result, TargetedTests: len(pj.Targeted.Tests), TargetedReason: pj.Targeted.Reason,
		ChangedFunctions: []string{}, ChangedDeclarations: []string{}, TargetedDirs: []string{}, BroaderDirs: []string{}, Gaps: []string{}, Recommendations: []string{}}
	for _, f := range pj.ChangedFunctions {
		n := f.Package + "." + f.Name
		if f.Receiver != "" {
			n = f.Package + ".(" + f.Receiver + ")." + f.Name
		}
		s.ChangedFunctions = append(s.ChangedFunctions, fmt.Sprintf("%s (%s:%d)%s", n, f.File, f.Line, removed(f.Removed)))
	}
	for _, d := range pj.ChangedDeclarations {
		s.ChangedDeclarations = append(s.ChangedDeclarations, fmt.Sprintf("%s %s.%s (%s)%s", d.Kind, d.Package, d.Name, d.File, removed(d.Removed)))
	}
	seen := map[string]bool{}
	for _, t := range pj.Targeted.Tests {
		d := runDir(t.RunFrom, t.Argv)
		p.Targeted = append(p.Targeted, Test{d, t.Name})
		if !seen[d] {
			seen[d] = true
			s.TargetedDirs = append(s.TargetedDirs, d)
		}
	}
	for _, b := range pj.Broader.Packages {
		d := runDir(b.RunFrom, b.Argv)
		p.BroaderDirs = append(p.BroaderDirs, d)
		s.BroaderDirs = append(s.BroaderDirs, d)
	}
	for _, g := range pj.Gaps {
		loc := g.File
		if g.Line > 0 {
			loc = fmt.Sprintf("%s:%d", g.File, g.Line)
		}
		s.Gaps = append(s.Gaps, fmt.Sprintf("[%s] %s: %s", g.Kind, loc, g.Reason))
	}
	for _, r := range pj.Recommendations {
		s.Recommendations = append(s.Recommendations, r.Kind)
	}
	return p, s
}

func removed(b bool) string {
	if b {
		return " removed"
	}
	return ""
}

// Determinism is the outcome of -verify.
type Determinism struct {
	Checked            bool     `json:"checked"`
	SamplingIdentical  bool     `json:"sampling_identical"`
	PlansChecked       int      `json:"plans_checked"`
	PlansIdentical     int      `json:"plans_byte_identical"`
	Mismatches         []string `json:"mismatches,omitempty"`
	SamplingAttemptsOK bool     `json:"sampling_statistics_identical"`
	RunID              string   `json:"run_id"` // the breakages and plans that were checked; see runID
}

// runID identifies what a determinism check was about: the sampled breakages and
// the plan hash of each, so a saved check is never shown beside other results.
func runID(smp *Sampling, recs []Record) string {
	h := sha256.New()
	b, _ := json.Marshal(smp.Breakages)
	h.Write(b)
	for _, r := range recs {
		fmt.Fprintf(h, "\n%d %d %s", r.ID, r.Analysis.Exit, r.PlanSHA256)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// detPath is where both the writer and the reader of the check look.
func (e *evaluator) detPath() string { return filepath.Join(e.work, "determinism.json") }

// loadDeterminism returns the saved check if it was made for this run, else nil.
func (e *evaluator) loadDeterminism(id string) *Determinism {
	var d Determinism
	if readJSON(e.detPath(), &d) != nil || !d.Checked || d.RunID != id {
		return nil
	}
	return &d
}

// determinism samples a second time and plans every breakage a second time. The
// plan JSON carries no time or memory, so the plans must be equal byte for byte.
func (e *evaluator) determinism(n int, seed uint64, first *Sampling, recs []Record) (*Determinism, error) {
	d := &Determinism{Checked: true, RunID: runID(first, recs)}
	var again Sampling
	if err := e.drawSample(n, seed, &again); err != nil {
		return nil, err
	}
	d.SamplingIdentical = reflect.DeepEqual(first.Breakages, again.Breakages)
	d.SamplingAttemptsOK = reflect.DeepEqual(first.Categories, again.Categories)
	if !d.SamplingIdentical {
		d.Mismatches = append(d.Mismatches, "the second sampling chose other breakages")
	}
	for _, rec := range recs {
		if err := e.restore(); err != nil {
			return nil, err
		}
		if _, err := e.apply(rec.Candidate); err != nil {
			return nil, err
		}
		var again Record
		again.ID = rec.ID
		_, err := e.plan(&again, "plans-verify")
		if rerr := e.restore(); err == nil {
			err = rerr
		}
		if err != nil {
			return nil, err
		}
		d.PlansChecked++
		if again.Analysis.Exit == rec.Analysis.Exit && again.PlanSHA256 == rec.PlanSHA256 {
			d.PlansIdentical++
		} else {
			d.Mismatches = append(d.Mismatches, fmt.Sprintf("breakage %d: plan differs (exit %d vs %d)", rec.ID, rec.Analysis.Exit, again.Analysis.Exit))
		}
		log.Printf("determinism: breakage %d %s", rec.ID, map[bool]string{true: "identical", false: "DIFFERENT"}[again.PlanSHA256 == rec.PlanSHA256])
	}
	return d, writeJSON(e.detPath(), d)
}

func readJSON(p string, v any) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// writeJSON saves atomically, so an interruption never leaves a half-written file.
func writeJSON(p string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

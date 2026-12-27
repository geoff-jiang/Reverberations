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
	"maps"
	"os"
	"os/signal"
	"os/user"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/gotest"
)

type repoSpec struct{ Name, URL, Commit, Image string } // Image: Docker image by digest, "" for the default

// go1275 is golang:1.27.5-bookworm, by digest: the image of the repositories added for seed 2.
const go1275 = "golang@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e"

// The evaluated repositories (SPEC.md, "Evaluation"). Only the root module of each
// is analyzed; the module is at the repository root in all of them. The last seven
// were chosen by the rule in PROTOCOL.md.
var repos = map[string]repoSpec{
	"chi":    {"chi", "https://github.com/go-chi/chi.git", "7a71d40", ""},
	"restic": {"restic", "https://github.com/restic/restic.git", "c1812b9f", ""},
	// cli's go.mod needs Go 1.27.3, newer than the default image: golang:1.27.3-bookworm, by digest.
	"cli":        {"cli", "https://github.com/cli/cli.git", "0c8853fe5", "golang@sha256:dc0963f32053e4bc451d24d87e3892d42d01021b61f093e98eb95c0352bb84b0"},
	"hugo":       {"hugo", "https://github.com/gohugoio/hugo.git", "c5ff0aac72d41cb0aaab24631b0d6cadb5339c19", go1275},
	"gin":        {"gin", "https://github.com/gin-gonic/gin.git", "83c3daf63456e7c05774e27678c345cad2f11a8d", go1275},
	"fzf":        {"fzf", "https://github.com/junegunn/fzf.git", "ae162b02e8e309801f8ba8e57b8fd3f3f7412e0e", go1275},
	"lazygit":    {"lazygit", "https://github.com/jesseduffield/lazygit.git", "2edbc5edcdf0fe93cdb046454191a621ed71dcbb", go1275},
	"caddy":      {"caddy", "https://github.com/caddyserver/caddy.git", "5d7ae8cad6598afddddab8fe68dcae058d67b0d6", go1275},
	"act":        {"act", "https://github.com/nektos/act.git", "9ae6f10002ba61c3af7112d2a2df1458e22d872a", go1275},
	"prometheus": {"prometheus", "https://github.com/prometheus/prometheus.git", "e35825187246efe0da4728c9b1819c4392affcdc", go1275},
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
	stages := flag.String("stages", "suite,ripple,plan", "stages to run (comma list): verdicts = only the compile checks of one category (-shard K/4), saved in verdicts.json for a later sampling; sample = only the baseline and the sampling, which every run does first; suite = the unchanged-vs-broken test outcome of each breakage, ripple = the ripple selections, plan = the Reverberations plans. Results are written when all three are complete")
	verifyN := flag.Int("verify-n", 0, "with -verify: plan again only the first N breakages (0 = all)")
	shardArg := flag.String("shard", "", "measure only part K of N of the breakages, as K/N with K from 1 (empty = all); no results are written")
	summary := flag.String("summary", "", "write the combined tables of these repositories (comma list, e.g. chi,restic,cli) from the results in -out to standard output, and exit")
	render := flag.String("render", "", "write the Markdown of these repositories (comma list) again from the results JSON and the causes in -out, and exit")
	flag.Parse()
	if *render != "" {
		for _, name := range strings.Split(*render, ",") {
			stem := filepath.Join(*out, fmt.Sprintf("%s-seed%d", name, *seed))
			var r Results
			err := readJSON(stem+".json", &r)
			if err == nil {
				err = os.WriteFile(stem+".md", []byte(markdown(&r, loadCauses(stem+"-causes.json"))), 0o644)
			}
			if err != nil {
				log.Printf("error: %v", err)
				return 1
			}
		}
		return 0
	}
	if *summary != "" {
		text, err := summarize(*out, strings.Split(*summary, ","), *seed)
		if err != nil {
			log.Printf("error: %v", err)
			return 1
		}
		fmt.Print(text)
		return 0
	}
	repo, ok := repos[*repoName]
	if !ok {
		log.Printf("unknown repo %q", *repoName)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.SetFlags(log.Ldate | log.Ltime)
	st, err := parseStages(*stages)
	if err != nil {
		log.Printf("%v", err)
		return 2
	}
	sh, err := parseShard(*shardArg)
	if err != nil {
		log.Printf("%v", err)
		return 2
	}
	if err := evaluate(ctx, repo, *seed, *n, *work, *out, *verify, *verifyN, st, sh); err != nil {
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

// SuiteRecord is what the full suite said about one breakage. It does not depend
// on the CLI, so it stays valid when the CLI changes.
type SuiteRecord struct {
	Failing []string `json:"failing_tests"` // confirmed: see Unconfirmed
	// Unconfirmed tests failed in the full run but not when their packages ran twice more
	// on the same broken code. They are not counted as failing.
	Unconfirmed []string `json:"unconfirmed_tests,omitempty"`
	NotObserved []string `json:"not_observed_tests"`
	// FailsAlone tests are among NotObserved: see ControlRecord.
	FailsAlone []string  `json:"fails_alone_tests,omitempty"`
	Suite      SuiteInfo `json:"suite"`
}

// ControlRecord corrects a SuiteRecord. A test hidden by a panic is run alone, and
// some tests fail alone on the unchanged code too: that failure says nothing about
// the breakage, so such a test is not observed.
type ControlRecord struct {
	FailsAlone []string `json:"fails_alone_on_unchanged_code"`
}

// AnalysisRecord is the CLI's plan for one breakage. It is saved per version of
// the CLI (see analysisDir).
type AnalysisRecord struct {
	Analysis   CLIRun       `json:"analysis"`
	PlanSHA256 string       `json:"plan_sha256"`
	Plan       *PlanSummary `json:"plan,omitempty"`
}

// RippleFile is the saved ripple analysis of one breakage and one method; the
// selection (tests of the suite its commands run) is kept in the work directory only.
type RippleFile struct {
	RippleRun
	Selected []string `json:"selected,omitempty"`
}

// Record is everything about one breakage; it is assembled from the saved stages.
type Record struct {
	Breakage
	AnalysisRecord
	SuiteRecord
	Ripple map[string]*RippleRun `json:"ripple"`
	Score  BreakageScore         `json:"score"`
	// ScoreFirstRun counts every test that failed in the full run, confirmed or not;
	// nil when they are the same.
	ScoreFirstRun *BreakageScore `json:"score_first_run,omitempty"`
}

// Shard is part K of N of the breakages; the zero value is all of them.
type Shard struct{ K, N int }

// Has says whether a breakage belongs to the shard. Neighbouring ids go to
// different shards, so each gets a mix of categories.
func (s Shard) Has(id int) bool { return s.N == 0 || (id-1)%s.N == s.K-1 }

func parseShard(v string) (Shard, error) {
	if v == "" {
		return Shard{}, nil
	}
	k, n, _ := strings.Cut(v, "/")
	var s Shard
	var errK, errN error
	s.K, errK = strconv.Atoi(k)
	s.N, errN = strconv.Atoi(n)
	if errK != nil || errN != nil || s.N < 1 || s.K < 1 || s.K > s.N {
		return Shard{}, fmt.Errorf("-shard %q: want K/N with 1 <= K <= N", v)
	}
	return s, nil
}

// Stages says which stages of the evaluation run.
type Stages struct{ Suite, Ripple, Plan, Verdicts bool }

func (s Stages) All() bool { return s.Suite && s.Ripple && s.Plan }

func parseStages(list string) (Stages, error) {
	var s Stages
	for _, x := range strings.Split(list, ",") {
		switch strings.TrimSpace(x) {
		case "suite":
			s.Suite = true
		case "ripple":
			s.Ripple = true
		case "plan":
			s.Plan = true
		case "verdicts":
			s.Verdicts = true
		case "sample", "":
		default:
			return s, fmt.Errorf("unknown stage %q (suite, ripple, plan)", x)
		}
	}
	return s, nil
}

func evaluate(ctx context.Context, repo repoSpec, seed uint64, n int, work, outDir string, verify bool, verifyN int, st Stages, shard Shard) error {
	e, err := setup(ctx, repo, work)
	if err != nil {
		return err
	}
	defer func() {
		if err := (&evaluator{ctx: context.Background(), src: e.src}).restore(); err != nil {
			log.Printf("restoring the checkout: %v", err)
		}
	}()
	meta := Meta{repo.Name, e.commit, seed, n, e.image}
	var old Meta
	if readJSON(filepath.Join(e.work, "meta.json"), &old) == nil && old != meta {
		return fmt.Errorf("%s holds another run (%+v); use another -work", e.work, old)
	}
	if err := writeJSON(filepath.Join(e.work, "meta.json"), meta); err != nil {
		return err
	}

	log.Printf("fetching modules (the only step with network)")
	// GOPATH: the go command keeps its checksum database there, and the image's own is read-only.
	if r, err := e.docker(15*time.Minute, true, "env", "GOPATH=/tmp/gopath", "go", "mod", "download"); err != nil || r.Exit != 0 || r.TimedOut {
		return fmt.Errorf("go mod download failed: %v exit %d %s", err, r.Exit, tail(r.Stderr, 800))
	}

	base, err := e.baseline()
	if err != nil {
		return err
	}
	log.Printf("baseline: %d tests stable, %d excluded", len(base.Universe), len(base.Excluded))

	if st.Verdicts {
		if shard.N != len(Categories) {
			return fmt.Errorf("-stages verdicts needs -shard K/%d: one part per category", len(Categories))
		}
		return e.drawSample(n, seed, &Sampling{}, Categories[shard.K-1])
	}
	smp, err := e.sampling(n, seed)
	if err != nil {
		return err
	}
	for _, b := range smp.Breakages {
		if !shard.Has(b.ID) {
			continue
		}
		if err := e.measure(b, base.Universe, st); err != nil {
			return err
		}
	}
	if !st.All() || shard.N > 0 {
		log.Printf("stages %+v shard %+v done; results are written by a run of all stages without -shard", st, shard)
		return nil
	}
	recs, err := e.assemble(smp, base.Universe)
	if err != nil {
		return err
	}
	var det *Determinism
	if verify {
		if det, err = e.determinism(n, seed, verifyN, smp, recs); err != nil {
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
// built CLI and ripple, and the cache directories.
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
		cache: filepath.Join(w, "gocache"), mod: filepath.Join(w, "gomod"), tmp: filepath.Join(w, "gotmp"), hostCache: filepath.Join(w, "hostcache"), uid: u.Uid + ":" + u.Gid, image: defaultImage}
	if repo.Image != "" {
		e.image = repo.Image
	}
	// The machine is shared: the CLI, ripple and the go commands they start use at
	// most 8 CPUs. They run on the host without network, on the module cache the
	// container filled, with the go command's own configuration files ignored.
	e.cliEnv = []string{"GOMAXPROCS=8", "GOMODCACHE=" + e.mod, "GOPROXY=off", "GOTOOLCHAIN=local", "GOENV=off", "GOWORK=off", "GOFLAGS=", "GOCACHE=" + e.hostCache, "REVERBERATIONS_CACHE=off"}
	for _, d := range []string{e.cache, e.mod, e.tmp, e.hostCache, filepath.Join(w, "suites"), filepath.Join(w, "ripple")} {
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
	if err := e.setupRipple(filepath.Dir(w)); err != nil {
		return nil, err
	}
	if _, err := e.sh(".", "docker", "image", "inspect", e.image); err != nil {
		log.Printf("pulling %s", e.image)
		if _, err := e.sh(".", "docker", "pull", "-q", e.image); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// analysisDir holds the CLI's plans. It is named after the source of the CLI
// (cmd/, internal/ and go.mod as git trees), so a changed CLI starts a new
// directory and the plans of another version are never mixed in. The suite
// outcomes and ripple's selections do not depend on the CLI and are kept.
func (e *evaluator) analysisDir() (string, error) {
	if e.anDir != "" {
		return e.anDir, nil
	}
	cur, err := e.environment()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(cur.ToolSource))
	d := filepath.Join(e.work, "analyses", hex.EncodeToString(sum[:])[:12])
	e.anDir = d
	if err := os.MkdirAll(filepath.Join(d, "plans"), 0o755); err != nil {
		return "", err
	}
	// The environment is recorded when the directory starts, so a resumed or
	// regenerated report keeps the provenance of the runs it holds.
	p := filepath.Join(d, "environment.json")
	var saved Environment
	if readJSON(p, &saved) == nil {
		e.info = saved
	} else {
		e.info = cur
		if err := writeJSON(p, cur); err != nil {
			return "", err
		}
	}
	return d, nil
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
	RippleCommit  string   `json:"ripple_commit"`
	RippleFlags   string   `json:"ripple_flags"`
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
	id, _ := e.sh(".", "docker", "image", "inspect", "--format", "{{.Id}}", e.image)
	env.DockerImage, env.DockerImageID = e.image, strings.TrimSpace(id)
	r, err := e.docker(2*time.Minute, false, "go", "version")
	if err != nil {
		return env, err
	}
	env.DockerGo = strings.TrimSpace(string(r.Stdout))
	env.DockerLimits = fmt.Sprintf("--network none, user %s, --cpus %s, --memory %s, read-only root, source mounted read-only", e.uid, dockerCPUs, dockerMem)
	env.CLIEnv = e.cliEnv
	env.RippleCommit = rippleCommit
	var modes []string
	for _, m := range rippleModes {
		modes = append(modes, fmt.Sprintf("%s: ripple -json -method %s -depth %s", m.Approach, m.Method, rippleDepth))
	}
	env.RippleFlags = strings.Join(modes, "; ")
	return env, nil
}

// baseline runs the unchanged suite several times and keeps the tests that pass every time.
func (e *evaluator) baseline() (*Baseline, error) {
	p := filepath.Join(e.work, "baseline.json")
	var b Baseline
	if readJSON(p, &b) == nil {
		return &b, nil
	}
	var runs []map[string]*gotest.PkgRun
	for i := 0; i < baselineRuns; i++ {
		start := time.Now()
		r, err := e.goTest(suiteLimit, "-json", "-timeout=10m")
		if err != nil {
			return nil, err
		}
		if r.TimedOut {
			return nil, fmt.Errorf("baseline run %d timed out", i+1)
		}
		segs, err := gotest.Parse(strings.NewReader(string(r.Stdout)), e.module)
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
	if err := e.drawSample(n, seed, &s, ""); err != nil {
		return nil, err
	}
	return &s, writeJSON(p, s)
}

// Verdict is what the compile check said about one candidate.
type Verdict struct {
	Edit
	Reason string `json:"reason"` // "" when it was accepted
	Diff   string `json:"diff,omitempty"`
}

// drawSample samples the breakages. A verdict depends on the candidate alone, so
// verdicts saved by an earlier or a parallel run are used instead of a new check and
// the sample is the same. With only set, it checks just the candidates of that
// category; the sample drawn is then not a real one, the saved verdicts are the result.
func (e *evaluator) drawSample(n int, seed uint64, s *Sampling, only string) error {
	verdictsP := filepath.Join(e.work, "verdicts.json")
	var saved []Verdict
	_ = readJSON(verdictsP, &saved)
	known := map[Edit]Verdict{}
	for _, v := range saved {
		known[v.Edit] = v
	}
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
		if only != "" && c.Category != only {
			return ""
		}
		if v, ok := known[c.Edit]; ok {
			diffs[c.Edit] = v.Diff
			return v.Reason
		}
		defer func() {
			if fatal != nil || e.ctx.Err() != nil {
				return
			}
			v := Verdict{Edit: c.Edit, Reason: reason}
			if reason == "" {
				v.Diff = diffs[c.Edit]
			}
			known[c.Edit] = v
			saved = append(saved, v)
			fatal = writeJSON(verdictsP, saved)
		}()
		e.freeDisk()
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
		reason, err = e.compiles(dirOf(c.File))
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

// measure applies one breakage and runs the stages that are asked for and not
// yet saved: ripple, the CLI's plan, and the full suite. A finished stage is saved
// and never run again.
func (e *evaluator) measure(b Breakage, universe []Test, st Stages) error {
	dir, err := e.analysisDir()
	if err != nil {
		return err
	}
	suiteP := filepath.Join(e.work, "suites", fmt.Sprintf("%03d.json", b.ID))
	analysisP := filepath.Join(dir, fmt.Sprintf("%03d.json", b.ID))
	ripP := func(mode string) string {
		return filepath.Join(e.work, "ripple", fmt.Sprintf("%s-%03d.json", mode, b.ID))
	}
	missing := func(p string) bool { _, err := os.Stat(p); return err != nil }
	var modes []string
	if st.Ripple {
		for _, m := range rippleModes {
			if missing(ripP(m.Approach)) {
				modes = append(modes, m.Approach)
			}
		}
	}
	doPlan := st.Plan && missing(analysisP)
	doSuite := st.Suite && missing(suiteP)
	controlP := filepath.Join(e.work, "suites", fmt.Sprintf("%03d-control.json", b.ID))
	doControl := st.Suite && missing(controlP)
	if doControl && !doSuite {
		var rec SuiteRecord
		if err := readJSON(suiteP, &rec); err != nil {
			return err
		}
		doControl = rec.needsControl()
	}
	if len(modes) == 0 && !doPlan && !doSuite && !doControl {
		return nil
	}
	if err := e.restore(); err != nil {
		return err
	}
	defer e.restore()
	log.Printf("breakage %d: %s %s:%d", b.ID, b.Operator, b.File, b.Line)
	e.cur = b.ID
	e.freeDisk()
	if _, err := e.apply(b.Candidate); err != nil {
		return err
	}
	for _, m := range rippleModes {
		if !contains(modes, m.Approach) {
			continue
		}
		var r RippleRun
		var sel map[Test]bool
		for try := 1; ; try++ {
			var err error
			if r, sel, err = e.runRipple(m.Method, universe); err != nil {
				return err
			}
			if r.Exit != -1 || try == attempts { // -1: timed out or could not start
				break
			}
			log.Printf("  %s: %s, trying again (%d of %d)", m.Approach, r.Stderr, try+1, attempts)
		}
		f := RippleFile{RippleRun: r, Selected: names(sortedTests(sel))}
		f.Stdout = nil
		log.Printf("  %s: exit %d, %.1fs %dMB, %d tests selected, failure %q", m.Approach, r.Exit, float64(r.WallMS)/1000, r.MaxRSSMB, len(sel), r.Failure)
		if err := writeJSON(ripP(m.Approach), f); err != nil {
			return err
		}
	}
	if doPlan {
		rec := AnalysisRecord{}
		for try := 1; ; try++ {
			if _, err := e.plan(&rec, b.ID, dir); err != nil {
				return err
			}
			if rec.Analysis.Exit != -1 || try == attempts {
				break
			}
			log.Printf("  cli: %s, trying again (%d of %d)", rec.Analysis.Stderr, try+1, attempts)
		}
		log.Printf("  cli: exit %d, %.1fs %dMB", rec.Analysis.Exit, float64(rec.Analysis.WallMS)/1000, rec.Analysis.MaxRSSMB)
		if err := writeJSON(analysisP, rec); err != nil {
			return err
		}
	}
	if doSuite {
		var rec SuiteRecord
		for try := 1; ; try++ {
			var err error
			if rec, err = e.runSuite(universe); err != nil {
				return err
			}
			if !rec.Suite.TimedOut || try == attempts {
				break
			}
			log.Printf("  suite: timed out, trying again (%d of %d)", try+1, attempts)
		}
		log.Printf("  suite: %d failing, %d not observed, %.0fs", len(rec.Failing), len(rec.NotObserved), rec.Suite.Seconds)
		if err := writeJSON(suiteP, rec); err != nil {
			return err
		}
	}
	if doControl {
		var rec SuiteRecord
		if err := readJSON(suiteP, &rec); err != nil {
			return err
		}
		if rec.needsControl() {
			c, err := e.control(b, rec)
			if err != nil {
				return err
			}
			log.Printf("  control: %d failing only as they do alone on the unchanged code", len(c.FailsAlone))
			if err := writeJSON(controlP, c); err != nil {
				return err
			}
		}
	}
	return e.restore()
}

// without moves tests from the failing to the not observed.
func (r SuiteRecord) without(tests []string) SuiteRecord {
	var keep []string
	for _, t := range r.Failing {
		if !contains(tests, t) {
			keep = append(keep, t)
		}
	}
	if len(tests) > 0 {
		r.Failing, r.FailsAlone = append([]string{}, keep...), tests
		r.NotObserved = append(append([]string{}, r.NotObserved...), tests...)
	}
	return r
}

// needsControl: some test ran alone, and some test failed.
func (r SuiteRecord) needsControl() bool { return r.Suite.Reruns > 0 && len(r.Failing) > 0 }

// control finds the failing tests of a breakage that also fail alone on the
// unchanged code, and keeps those of them that did not fail together with their
// package: only being run alone made them fail. It leaves the breakage applied.
func (e *evaluator) control(b Breakage, rec SuiteRecord) (ControlRecord, error) {
	c := ControlRecord{FailsAlone: []string{}}
	if err := e.restore(); err != nil {
		return c, err
	}
	byDir := map[string][]string{}
	for _, t := range parseTests(rec.Failing) {
		byDir[t.Dir] = append(byDir[t.Dir], t.Name)
	}
	var suspects []Test
	var pkgs []string
	for _, d := range sortedKeys(byDir) {
		got, err := e.rerun(d, byDir[d])
		if err != nil {
			return c, err
		}
		n := len(suspects)
		for _, name := range byDir[d] {
			if got[name] == gotest.Fail {
				suspects = append(suspects, Test{d, name})
			}
		}
		if len(suspects) > n {
			pkgs = append(pkgs, pkgArg(d))
		}
	}
	if _, err := e.apply(b.Candidate); err != nil {
		return c, err
	}
	if len(suspects) == 0 {
		return c, nil
	}
	r, err := e.goTestPkgs(suiteLimit, pkgs, "-json", "-timeout=10m")
	if err != nil {
		return c, err
	}
	segs, err := gotest.Parse(strings.NewReader(string(r.Stdout)), e.module)
	if err != nil {
		return c, err
	}
	run := map[string]*gotest.PkgRun{}
	if len(segs) > 0 {
		run = segs[0]
	}
	failing, _ := Observe(suspects, run, nil)
	for _, t := range suspects {
		if !slices.Contains(failing, t) {
			c.FailsAlone = append(c.FailsAlone, t.String())
		}
	}
	return c, nil
}

func sortedKeys(m map[string][]string) []string {
	return slices.Sorted(maps.Keys(m))
}

func sortedTests(m map[Test]bool) []Test {
	var ts []Test
	for t := range m {
		ts = append(ts, t)
	}
	sortTests(ts)
	return ts
}

// runSuite runs the whole suite on the working tree and says which tests fail.
// The packages of the failing tests then run twice more on the same broken code,
// and a test counts as failing only if it fails again in one of them. The check
// knows nothing of any selection, so it treats every approach alike.
func (e *evaluator) runSuite(universe []Test) (SuiteRecord, error) {
	var rec SuiteRecord
	start := time.Now()
	run, err := e.observe(universe, "./...")
	if err != nil {
		return rec, err
	}
	rec.Suite = SuiteInfo{Seconds: time.Since(start).Seconds(), TimedOut: run.timedOut, Reruns: run.reruns}
	again := map[Test]bool{}
	if len(run.failing) > 0 && !run.timedOut {
		var pkgs []string
		for _, t := range run.failing {
			if p := pkgArg(t.Dir); !contains(pkgs, p) {
				pkgs = append(pkgs, p)
			}
		}
		for i := 0; i < confirmRuns; i++ {
			c, err := e.observe(run.failing, pkgs...)
			if err != nil {
				return rec, err
			}
			if c.timedOut { // says nothing: keep the first run's word
				for _, t := range run.failing {
					again[t] = true
				}
			}
			for _, t := range append(c.failing, c.unobserved...) {
				again[t] = true
			}
		}
	}
	failing, unconfirmed := Confirm(run.failing, again)
	if run.timedOut {
		failing, unconfirmed = run.failing, nil
	}
	rec.Failing, rec.NotObserved = names(failing), names(run.unobserved)
	if len(unconfirmed) > 0 {
		rec.Unconfirmed = names(unconfirmed)
	}
	return rec, nil
}

// observation is what one run said about some tests.
type observation struct {
	failing, unobserved []Test
	timedOut            bool
	reruns              int // tests that did not run because their package stopped early, then run one by one
}

// observe runs the packages on the working tree and says which of the tests fail.
func (e *evaluator) observe(tests []Test, pkgs ...string) (observation, error) {
	var o observation
	r, err := e.goTestPkgs(suiteLimit, pkgs, "-json", "-timeout=10m")
	if err != nil {
		return o, err
	}
	segs, err := gotest.Parse(strings.NewReader(string(r.Stdout)), e.module)
	if err != nil {
		return o, err
	}
	run := map[string]*gotest.PkgRun{}
	if len(segs) > 0 {
		run = segs[0]
	}
	o.timedOut = r.TimedOut
	o.failing, o.unobserved = Observe(tests, run, nil)
	if len(o.unobserved) == 0 || r.TimedOut {
		return o, nil
	}
	// A panic, os.Exit or timeout stopped a package early: run what it never ran, one test at a time.
	o.reruns = len(o.unobserved)
	byDir := map[string][]string{}
	var dirs []string
	for _, t := range o.unobserved {
		if byDir[t.Dir] == nil {
			dirs = append(dirs, t.Dir)
		}
		byDir[t.Dir] = append(byDir[t.Dir], t.Name)
	}
	reruns := map[Test]gotest.Outcome{}
	for _, d := range dirs {
		got, err := e.rerun(d, byDir[d])
		if err != nil {
			return o, err
		}
		for name, out := range got {
			reruns[Test{d, name}] = out
		}
	}
	o.failing, o.unobserved = Observe(tests, run, reruns)
	return o, nil
}

// assemble loads every saved stage and scores each breakage. Everything but
// the scoring comes from disk, so a changed CLI only needs new plans.
func (e *evaluator) assemble(smp *Sampling, universe []Test) ([]Record, error) {
	dir, err := e.analysisDir()
	if err != nil {
		return nil, err
	}
	var recs []Record
	for _, b := range smp.Breakages {
		rec := Record{Breakage: b, Ripple: map[string]*RippleRun{}}
		if err := readJSON(filepath.Join(dir, fmt.Sprintf("%03d.json", b.ID)), &rec.AnalysisRecord); err != nil {
			return nil, fmt.Errorf("breakage %d: no plan for this CLI: %v", b.ID, err)
		}
		if err := readJSON(filepath.Join(e.work, "suites", fmt.Sprintf("%03d.json", b.ID)), &rec.SuiteRecord); err != nil {
			return nil, fmt.Errorf("breakage %d: no suite outcome: %v", b.ID, err)
		}
		if rec.needsControl() {
			var c ControlRecord
			if err := readJSON(filepath.Join(e.work, "suites", fmt.Sprintf("%03d-control.json", b.ID)), &c); err != nil {
				return nil, fmt.Errorf("breakage %d: no control: %v", b.ID, err)
			}
			rec.SuiteRecord = rec.without(c.FailsAlone)
		}
		plan := Plan{Exit: rec.Analysis.Exit}
		if rec.Analysis.Exit == 0 || rec.Analysis.Exit == 3 {
			raw, err := os.ReadFile(filepath.Join(dir, "plans", fmt.Sprintf("%03d.json", b.ID)))
			if err != nil {
				return nil, err
			}
			var pj planJSON
			if err := json.Unmarshal(raw, &pj); err != nil {
				return nil, err
			}
			plan, _ = pj.toPlan(rec.Analysis.Exit)
		}
		plan.Ripple, plan.Failed = map[string]map[Test]bool{}, map[string]bool{}
		for _, m := range rippleModes {
			var f RippleFile
			if err := readJSON(filepath.Join(e.work, "ripple", fmt.Sprintf("%s-%03d.json", m.Approach, b.ID)), &f); err != nil {
				return nil, fmt.Errorf("breakage %d: no %s analysis: %v", b.ID, m.Approach, err)
			}
			rr := f.RippleRun
			rec.Ripple[m.Approach] = &rr
			if f.Failure != "" {
				plan.Failed[m.Approach] = true
				continue
			}
			sel := map[Test]bool{}
			for _, x := range f.Selected {
				sel[parseTest(x)] = true
			}
			plan.Ripple[m.Approach] = sel
		}
		score := func(failing []Test) BreakageScore {
			return ScoreBreakage(plan, universe, failing, parseTests(rec.NotObserved), []string{dirOf(b.File)}, rec.Suite.TimedOut)
		}
		rec.Score = score(parseTests(rec.Failing))
		if len(rec.Unconfirmed)+len(rec.FailsAlone) > 0 {
			first := append(parseTests(rec.Failing), parseTests(rec.Unconfirmed)...)
			first = append(first, parseTests(rec.FailsAlone)...)
			sortTests(first)
			raw := score(first)
			rec.ScoreFirstRun = &raw
		}
		recs = append(recs, rec)
	}
	return recs, nil
}

func parseTest(s string) Test {
	d, n, _ := strings.Cut(s, "::")
	return Test{d, n}
}

func parseTests(ss []string) []Test {
	var ts []Test
	for _, s := range ss {
		ts = append(ts, parseTest(s))
	}
	return ts
}

func names(ts []Test) []string {
	out := []string{}
	for _, t := range ts {
		out = append(out, t.String())
	}
	return out
}

func dirOf(file string) string { return path.Dir(file) }

// plan runs the CLI on the working tree, saves the plan under dir/plans and
// fills rec.
func (e *evaluator) plan(rec *AnalysisRecord, id int, dir string) (Plan, error) {
	r, err := e.runCLI()
	if err != nil {
		return Plan{}, err
	}
	rec.Analysis, rec.PlanSHA256 = r, planHash(r.Stdout)
	rec.Analysis.Stdout = nil
	if r.Exit != 0 && r.Exit != 3 {
		return Plan{Exit: r.Exit}, nil
	}
	if err := os.WriteFile(filepath.Join(dir, "plans", fmt.Sprintf("%03d.json", id)), r.Stdout, 0o644); err != nil {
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

// planHash identifies a plan. The plan carries its own analysis time
// (`analysis_ms`, top level), which differs from run to run; that one field is
// left out, so two plans that are the same hash the same.
func planHash(stdout []byte) string {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(stdout, &doc); err != nil {
		sum := sha256.Sum256(stdout) // not JSON: hash it as it is
		return hex.EncodeToString(sum[:])
	}
	delete(doc, "analysis_ms")
	b, _ := json.Marshal(doc) // keys sorted, so the same plan gives the same bytes
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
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
	SamplingChecked    bool     `json:"sampling_checked"` // false with -verify-n: sampling needs a compile check in Docker per candidate
	SamplingIdentical  bool     `json:"sampling_identical"`
	PlansChecked       int      `json:"plans_checked"`
	PlansTotal         int      `json:"plans_total"` // plans of the run; more than PlansChecked when -verify-n limited the check
	PlansIdentical     int      `json:"plans_identical"`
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

// detPath is where both the writer and the reader of the check look: with the
// plans it is about, so another version of the CLI never inherits it.
func (e *evaluator) detPath() string { return filepath.Join(e.anDir, "determinism.json") }

// loadDeterminism returns the saved check if it was made for this run, else nil.
func (e *evaluator) loadDeterminism(id string) *Determinism {
	var d Determinism
	if readJSON(e.detPath(), &d) != nil || !d.Checked || d.RunID != id {
		return nil
	}
	return &d
}

// determinism plans the first verifyN breakages (all when 0) a second time, and
// samples a second time unless verifyN limits the check. The plan hash leaves out
// the plan's own analysis time, so the plans must be the same.
func (e *evaluator) determinism(n int, seed uint64, verifyN int, first *Sampling, recs []Record) (*Determinism, error) {
	d := &Determinism{Checked: true, RunID: runID(first, recs), PlansTotal: len(recs)}
	if verifyN == 0 {
		var again Sampling
		if err := os.Remove(filepath.Join(e.work, "verdicts.json")); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if err := e.drawSample(n, seed, &again, ""); err != nil {
			return nil, err
		}
		d.SamplingChecked = true
		d.SamplingIdentical = reflect.DeepEqual(first.Breakages, again.Breakages)
		d.SamplingAttemptsOK = reflect.DeepEqual(first.Categories, again.Categories)
		if !d.SamplingIdentical {
			d.Mismatches = append(d.Mismatches, "the second sampling chose other breakages")
		}
	} else if verifyN < len(recs) {
		recs = recs[:verifyN]
	}
	vdir := filepath.Join(e.anDir, "verify")
	if err := os.MkdirAll(filepath.Join(vdir, "plans"), 0o755); err != nil {
		return nil, err
	}
	for _, rec := range recs {
		if err := e.restore(); err != nil {
			return nil, err
		}
		if _, err := e.apply(rec.Candidate); err != nil {
			return nil, err
		}
		var again AnalysisRecord
		_, err := e.plan(&again, rec.ID, vdir)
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

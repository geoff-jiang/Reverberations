package gotest

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/brief"
	"github.com/geoff-jiang/Reverberations/internal/plan"
	"github.com/geoff-jiang/Reverberations/internal/proc"
	"github.com/geoff-jiang/Reverberations/internal/sandbox"
	"github.com/geoff-jiang/Reverberations/internal/tmpdir"
)

// DefaultTimeout limits a whole run when the user sets nothing.
const DefaultTimeout = 10 * time.Minute

// Options of a run.
type Options struct {
	Broader bool          // run the packages of the broader tier too, whole
	Timeout time.Duration // for the whole run; 0 means DefaultTimeout
	// Progress is called when the tests start, with done 0, and after each
	// package that is done, which what names.
	Progress func(done, total int, what string)
	Docker   *sandbox.Docker // run the tests in a container; nil runs them directly on this machine
	// Changed names the files that are not what the plan was made from. It is
	// asked after the tests: a result for other code is no verdict.
	Changed func() ([]string, error)
}

// job is one package to test.
type job struct {
	argv     []string               // the plan's command for it
	dir      string                 // package directory relative to the module, "." for its root
	planned  []string               // targeted tests, which must each have a result
	whole    bool                   // a broader package: every test of it runs
	evidence string                 // why a broader package is in the plan
	tests    map[string][]plan.Test // the targeted tests of the package, by name; its external test package can have the same one
}

// Run runs the tests a plan names in the checkout at root (the repository
// root), and reports what happened. It runs no other test, but puts packages
// together in one command where it can, see batches. The commands get -json to
// read the results and -timeout so that opts.Timeout is the only limit. The
// error is only for a run that could not be made at all; failing tests are part
// of the report.
func Run(ctx context.Context, root string, p *plan.Plan, opts Options) (*Report, error) {
	limit := opts.Timeout
	if limit <= 0 {
		limit = DefaultTimeout
	}
	rep := newReport(p, opts.Broader)
	jobs := jobsOf(p, opts.Broader)
	dir := filepath.Join(root, filepath.FromSlash(p.RunFrom()))
	var box *sandbox.Box
	if opts.Docker != nil && len(jobs) > 0 {
		var pkgs []string
		for _, j := range jobs {
			pkgs = append(pkgs, pkgArg(j.dir))
		}
		var err error
		if box, err = opts.Docker.Start(ctx, root, dir, pkgs, limit); err != nil {
			return nil, err
		}
		defer box.Remove()
		rep.Sandbox = opts.Docker.Image
	}
	start := time.Now()
	// A killed go command leaves its work directory behind, so it gets one that
	// is removed here. GOTMPDIR does not change where tests put their own files.
	work, cleanup, err := tmpdir.Make(goTmpDir(dir), "reverberations-go-")
	if err != nil {
		return nil, err
	}
	defer cleanup()
	tctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	done := map[string]bool{}
	ended := func(pkg string) {
		if opts.Progress != nil && !done[pkg] {
			done[pkg] = true
			opts.Progress(len(done), len(jobs), pkgArg(pkg))
		}
	}
	if opts.Progress != nil && len(jobs) > 0 {
		opts.Progress(0, len(jobs), "running the tests")
	}
	results := make([]result, len(jobs))
	for todo := batches(dir, jobs); len(todo) > 0 && tctx.Err() == nil; {
		b := todo[0]
		todo = todo[1:]
		out := execute(tctx, dir, work, box, b.args(jobs), limit, p.Module, ended)
		if box != nil && out.failed && tctx.Err() == nil && out.err == nil {
			out.err = box.Problem()
		}
		if out.err != nil {
			return nil, out.err
		}
		blamed := false // some package is known to be why the command failed
		for _, i := range b.jobs {
			r := out.runs[jobs[i].dir]
			blamed = blamed || r == nil || r.Failed || !r.Ended
		}
		for _, i := range b.jobs {
			r := out.runs[jobs[i].dir]
			results[i] = result{run: r, failed: out.failed && (!blamed || r == nil || r.Failed || !r.Ended), other: out.about(importPath(p.Module, jobs[i].dir))}
			if r == nil && out.failed && len(b.jobs) > 1 {
				// Another package may have kept go test from getting to this one.
				todo = append(todo, batch{jobs: []int{i}})
			}
		}
	}
	if err := ctx.Err(); err != nil { // the caller gave up, not our limit
		return nil, err
	}
	for i, j := range jobs {
		res := results[i]
		rep.add(j, res, tctx.Err() != nil && (res.run == nil || !res.run.Ended), limit)
	}
	took := time.Since(start)
	if opts.Changed != nil {
		if rep.changed, err = opts.Changed(); err != nil { // the results are still worth showing
			rep.changed = []string{"or cannot be compared: " + err.Error()}
		}
	}
	rep.finish(took)
	return rep, nil
}

// goTmpDir is where the user wants the go command to work, "" for the default.
func goTmpDir(dir string) string {
	cmd := exec.Command("go", "env", "GOTMPDIR")
	cmd.Dir = dir
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

// jobsOf lists the commands to run. With the broader tier, a package that is in
// both tiers runs once, whole, which includes its targeted tests.
func jobsOf(p *plan.Plan, broader bool) []job {
	var jobs []job
	at := map[string]int{}
	for _, c := range p.Targeted.Commands {
		d := argDir(c.Argv)
		at[d] = len(jobs)
		jobs = append(jobs, job{argv: c.Argv, dir: d, planned: c.Tests, tests: map[string][]plan.Test{}})
	}
	for _, t := range p.Targeted.Tests {
		if i, ok := at[argDir(t.Argv)]; ok {
			jobs[i].tests[t.Name] = append(jobs[i].tests[t.Name], t)
		}
	}
	if broader {
		for _, e := range p.Broader.Packages {
			d := argDir(e.Argv)
			if i, ok := at[d]; ok {
				jobs[i].argv, jobs[i].whole, jobs[i].evidence = e.Argv, true, e.Reason
			} else {
				jobs = append(jobs, job{argv: e.Argv, dir: d, whole: true, evidence: e.Reason})
			}
		}
	}
	return jobs
}

// argDir is the package directory of a planned command, `go test ./dir ...`.
func argDir(argv []string) string {
	if d := strings.TrimPrefix(argv[2], "./"); d != "" {
		return d
	}
	return "."
}

func pkgArg(dir string) string {
	if dir == "." {
		return "."
	}
	return "./" + dir
}

// result is what a command said about one package.
type result struct {
	run    *PkgRun // nil when go test reported nothing about the package
	failed bool    // the command failed, and the package did or may have caused it
	other  string  // what the command printed about the package that is not a test event
}

// output is what one command said.
type output struct {
	runs           map[string]*PkgRun // by package directory
	failed         bool               // the exit status was not 0
	stdout, stderr rawLines           // what it printed that is not a test event
	err            error              // it could not be started
}

// about is what the command printed about pkg, or all of it when nothing there
// names pkg: the cause can be a package that pkg needs.
func (o *output) about(pkg string) string {
	var own, all string
	for _, raw := range []*rawLines{&o.stdout, &o.stderr} {
		for _, name := range raw.names {
			text := raw.text[name].String()
			all += text
			if name == pkg || name == pkg+"_test" {
				own += text
			}
		}
	}
	return strings.TrimSpace(cmp.Or(own, brief.Cut(all, 4*clipEnd)))
}

func execute(ctx context.Context, dir, work string, box *sandbox.Box, what []string, limit time.Duration, module string, ended func(dir string)) *output {
	args := slices.Concat([]string{"go", "test", "-json", "-timeout=" + limit.String()}, what)
	if box != nil { // killing this stops the docker command only; the caller removes the container
		args = box.Command(dir, args)
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOTMPDIR="+work)
	proc.OwnGroup(cmd)
	cmd.Cancel = func() error { return proc.KillGroup(cmd) }
	cmd.WaitDelay = 5 * time.Second // for a process that left the group and holds the output open
	res := &output{}
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, &res.stderr
	done := make(chan struct{})
	go func() {
		defer close(done)
		if segs, err := parse(io.TeeReader(pr, &res.stdout), module, ended); err == nil && len(segs) > 0 {
			res.runs = segs[0]
		}
		io.Copy(io.Discard, pr) // never block the command
	}()
	err := runRegistered(cmd)
	if ctx.Err() != nil && cmd.Process != nil {
		proc.WaitGroup(cmd)
	}
	pw.Close()
	<-done
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil, err == nil, errors.Is(err, exec.ErrWaitDelay):
	case errors.As(err, &ee):
	default:
		return &output{err: fmt.Errorf("running go test: %w", err)}
	}
	res.failed = err != nil
	return res
}

// rawLines keeps the lines of go test's output that are not JSON, by the
// package they are about: before Go 1.24 that is where build errors are. The go
// command starts them with a line "# example.com/pkg [example.com/pkg.test]",
// or "# [example.com/pkg]" for what go vet says.
type rawLines struct {
	part  []byte
	pkg   string // the last one named, "" before the first
	names []string
	text  map[string]*clip
}

func (r *rawLines) Write(b []byte) (int, error) {
	r.part = append(r.part, b...)
	for {
		i := bytes.IndexByte(r.part, '\n')
		if i < 0 {
			return len(b), nil
		}
		line := string(r.part[:i+1])
		r.part = r.part[i+1:]
		if line[0] == '{' {
			continue
		}
		if f := strings.Fields(line); len(f) > 1 && f[0] == "#" {
			r.pkg = strings.Trim(f[1], "[]")
		}
		if r.text[r.pkg] == nil {
			r.names = append(r.names, r.pkg)
		}
		if r.text == nil {
			r.text = map[string]*clip{}
		}
		add(r.text, r.pkg, line)
	}
}

// running holds the started commands, so that a signal handler can stop them:
// they are in process groups of their own and do not see the terminal's Ctrl-C.
var running = struct {
	sync.Mutex
	cmds    map[*exec.Cmd]bool
	stopped bool
}{cmds: map[*exec.Cmd]bool{}}

func runRegistered(cmd *exec.Cmd) error {
	running.Lock()
	if running.stopped {
		running.Unlock()
		return errors.New("the program is stopping")
	}
	err := cmd.Start()
	if err == nil {
		running.cmds[cmd] = true
	}
	running.Unlock()
	if err != nil {
		return err
	}
	err = cmd.Wait()
	running.Lock()
	delete(running.cmds, cmd)
	stopped := running.stopped
	running.Unlock()
	if stopped { // Stop killed it: the program is exiting, and must not report that as a failed test
		select {}
	}
	return err
}

// Stop kills every running test command, waits a moment for them to be gone,
// removes the containers, and lets no other start. It is for a program that is about to exit: a Run
// that is going on never returns.
func Stop() {
	defer sandbox.RemoveAll()
	running.Lock()
	running.stopped = true
	for _, cmd := range slices.Collect(maps.Keys(running.cmds)) {
		proc.KillGroup(cmd)
	}
	left := len(running.cmds)
	running.Unlock()
	for range 100 {
		if left == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
		running.Lock()
		left = len(running.cmds)
		running.Unlock()
	}
}

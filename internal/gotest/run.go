package gotest

import (
	"bytes"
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

	"github.com/geoff-jiang/Reverberations/internal/plan"
	"github.com/geoff-jiang/Reverberations/internal/proc"
	"github.com/geoff-jiang/Reverberations/internal/sandbox"
	"github.com/geoff-jiang/Reverberations/internal/tmpdir"
)

// DefaultTimeout limits a whole run when the user sets nothing.
const DefaultTimeout = 10 * time.Minute

// Options of a run.
type Options struct {
	Broader  bool          // run the packages of the broader tier too, whole
	Timeout  time.Duration // for the whole run; 0 means DefaultTimeout
	Progress func(done, total int, what string)
	Docker   *sandbox.Docker // run the tests in a container; nil runs them directly on this machine
	// Changed names the files that are not what the plan was made from. It is
	// asked after the tests: a result for other code is no verdict.
	Changed func() ([]string, error)
}

// job is one go test command of the plan.
type job struct {
	argv     []string
	dir      string                 // package directory relative to the module, "." for its root
	planned  []string               // targeted tests, which must each have a result
	whole    bool                   // a broader package: every test of it runs
	evidence string                 // why a broader package is in the plan
	tests    map[string][]plan.Test // the targeted tests of the package, by name; its external test package can have the same one
}

// Run runs the tests a plan names, one package at a time, in the checkout at
// root (the repository root), and reports what happened. It runs nothing but
// the plan's own commands, with -json to read the results and -timeout so that
// opts.Timeout is the only limit. The error is only for a run that could not
// be made at all; failing tests are part of the report.
//
// shortcut: packages run one after the other, start several at once when the
// tests, rather than the analysis, are what takes long.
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
	for i, j := range jobs {
		if opts.Progress != nil {
			opts.Progress(i, len(jobs), "go test "+pkgArg(j.dir))
		}
		var res result
		if tctx.Err() == nil {
			res = execute(tctx, dir, work, box, j.argv, limit, p.Module)
			if box != nil && res.failed && tctx.Err() == nil && res.err == nil {
				res.err = box.Problem()
			}
			if res.err != nil {
				return nil, res.err
			}
		}
		if err := ctx.Err(); err != nil { // the caller gave up, not our limit
			return nil, err
		}
		rep.add(j, res, tctx.Err() != nil, limit)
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

// result is what one command said.
type result struct {
	run    *PkgRun // nil when go test reported nothing about the package
	failed bool    // the command's exit status was not 0
	other  string  // what it printed that is not a test event
	err    error   // it could not be started
}

func execute(ctx context.Context, dir, work string, box *sandbox.Box, argv []string, limit time.Duration, module string) result {
	args := slices.Concat([]string{argv[0], "test", "-json", "-timeout=" + limit.String()}, argv[2:])
	if box != nil { // killing this stops the docker command only; the caller removes the container
		args = box.Command(dir, args)
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOTMPDIR="+work)
	proc.OwnGroup(cmd)
	cmd.Cancel = func() error { return proc.KillGroup(cmd) }
	cmd.WaitDelay = 5 * time.Second // for a process that left the group and holds the output open
	var other clip
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = writerFunc(func(b []byte) { other.add(string(b)) })
	type parsed struct {
		segs []map[string]*PkgRun
		err  error
	}
	done := make(chan parsed, 1)
	var raw rawLines
	go func() {
		segs, err := Parse(io.TeeReader(pr, &raw), module)
		io.Copy(io.Discard, pr) // never block the command
		done <- parsed{segs, err}
	}()
	err := runRegistered(cmd)
	pw.Close()
	out := <-done
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil, err == nil, errors.Is(err, exec.ErrWaitDelay):
	case errors.As(err, &ee):
	default:
		return result{err: fmt.Errorf("running go test: %w", err)}
	}
	res := result{failed: err != nil}
	res.other = strings.TrimSpace(raw.text.String() + other.String())
	if out.err == nil && len(out.segs) > 0 {
		res.run = out.segs[0][argDir(argv)]
	}
	return res
}

type writerFunc func([]byte)

func (f writerFunc) Write(b []byte) (int, error) { f(b); return len(b), nil }

// rawLines keeps the lines of go test's output that are not JSON: before Go
// 1.24 that is where build errors are.
type rawLines struct {
	part []byte
	text clip
}

func (r *rawLines) Write(b []byte) (int, error) {
	r.part = append(r.part, b...)
	for {
		i := bytes.IndexByte(r.part, '\n')
		if i < 0 {
			return len(b), nil
		}
		if line := r.part[:i+1]; line[0] != '{' {
			r.text.add(string(line))
		}
		r.part = r.part[i+1:]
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

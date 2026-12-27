package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/gotest"
	"github.com/geoff-jiang/Reverberations/internal/sandbox"
)

// Everything third-party runs here, in Docker. The CLI under test runs on the
// host: it compiles the analyzed module to read its types but never runs it.
const (
	// golang:1.26-bookworm, pinned by digest.
	defaultImage = "golang@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0"
	dockerCPUs   = "4"
	dockerMem    = "6g"
	suiteLimit   = 40 * time.Minute // docker time limit for one full suite run
	cliLimit     = 90 * time.Minute // limit for one analysis, the CLI's or ripple's
	// A run that hits one of these limits is an infrastructure failure (the machine is shared and
	// was heavily loaded): it is run again, up to this many times in all, and never counted as a hit or a miss.
	attempts = 3
	// A failing test must fail again in one of this many reruns of its package; see runSuite.
	confirmRuns = 2
)

type evaluator struct {
	ctx       context.Context
	repo      repoSpec
	work      string // everything this run writes
	src       string // clean checkout of the repository
	rv        string // the built CLI
	cache     string // go build cache for the containers
	mod       string // module cache for the containers
	tmp       string // the go command's work directory in the containers: too big for a tmpfs in a large module
	hostCache string // go build cache for the analyses on the host
	module    string // module path of the root module
	commit    string // full hash of the pinned commit
	info      Environment
	cliEnv    []string
	ripple    string    // the built ripple
	cur       int       // the breakage being measured
	nested    *[]string // directories of the nested modules, once known
	anDir     string    // the analyses of this version of the CLI, see analysisDir
	image     string    // Docker image of this repository's tests
	uid       string
	seq       atomic.Int64
}

// sh runs a command and returns its stdout.
func (e *evaluator) sh(dir string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(e.ctx, name, args...)
	cmd.Dir = dir
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s %s: %v\n%s", name, strings.Join(args, " "), err, tail(errb.String(), 1500))
	}
	return out.String(), nil
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

// dockerResult is one container run.
type dockerResult struct {
	Stdout   []byte
	Stderr   string
	Exit     int
	TimedOut bool
}

// docker runs argv in a throwaway container: the checkout is mounted read-only,
// the only writable places are the two cache directories inside the work
// directory and a tmpfs, the user is not root, and with network false the
// container has no network (only loopback).
func (e *evaluator) docker(timeout time.Duration, network bool, argv ...string) (dockerResult, error) {
	name := fmt.Sprintf("rv-eval-%d-%d", os.Getpid(), e.seq.Add(1))
	args := append([]string{"run", "--rm", "--name", name}, sandbox.Lockdown(e.uid, dockerCPUs, dockerMem)...)
	args = append(args, "--tmpfs", "/tmp:rw,exec,size=2g",
		"-e", "HOME=/tmp", "-e", "GOCACHE=/cache", "-e", "GOMODCACHE=/gomod", "-e", "GOTOOLCHAIN=local", "-e", "GOTMPDIR=/gotmp", "-e", "GOWORK=off", // the root module alone, as SPEC.md says
		"-v", e.src+":/src:ro", "-v", e.cache+":/cache", "-v", e.mod+":/gomod", "-v", e.tmp+":/gotmp", "-w", "/src")
	if network {
		args = append(args, "--network", "bridge")
	} else {
		args = append(args, "--network", "none", "-e", "GOPROXY=off")
	}
	args = append(args, e.image)
	args = append(args, argv...)
	ctx, cancel := context.WithTimeout(e.ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Cancel = func() error { // killing the client does not stop the container
		_ = exec.Command("docker", "rm", "-f", name).Run()
		return cmd.Process.Kill()
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	r := dockerResult{Stdout: out.Bytes(), Stderr: errb.String()}
	if e.ctx.Err() != nil {
		return r, e.ctx.Err()
	}
	if ctx.Err() != nil {
		r.TimedOut = true
		if left, err := filepath.Glob(filepath.Join(e.tmp, "*")); err == nil { // the killed go command's
			for _, d := range left {
				_ = os.RemoveAll(d)
			}
		}
		return r, nil
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		r.Exit = ee.ExitCode()
		if r.Exit >= 125 { // docker itself failed
			return r, fmt.Errorf("docker run: exit %d: %s", r.Exit, tail(r.Stderr, 1500))
		}
	default:
		return r, err
	}
	return r, nil
}

// minFreeDisk is what one breakage of a large module may write to the build caches, with room to spare.
const minFreeDisk = 10 << 30

// freeDisk empties the two build caches when the disk runs low: every breakage
// adds its own copy of the packages that depend on the edited one. The next build
// is slower, nothing else changes.
func (e *evaluator) freeDisk() {
	var st syscall.Statfs_t
	if err := syscall.Statfs(e.work, &st); err != nil || st.Bavail*uint64(st.Bsize) >= minFreeDisk {
		return
	}
	log.Printf("low disk: emptying the build caches")
	for _, d := range []string{e.cache, e.hostCache} {
		if err := os.RemoveAll(d); err != nil {
			log.Printf("  %v", err)
		}
		if err := os.MkdirAll(d, 0o755); err != nil {
			log.Printf("  %v", err)
		}
	}
}

// goTest runs `go test` on the whole module in a container.
func (e *evaluator) goTest(timeout time.Duration, flags ...string) (dockerResult, error) {
	return e.goTestPkgs(timeout, []string{"./..."}, flags...)
}

// goTestPkgs runs `go test` on some packages in a container.
func (e *evaluator) goTestPkgs(timeout time.Duration, pkgs []string, flags ...string) (dockerResult, error) {
	argv := append([]string{"go", "test", "-count=1", "-vet=off"}, flags...)
	return e.docker(timeout, false, append(argv, pkgs...)...)
}

// pkgArg names a package directory of the module for the go command.
func pkgArg(dir string) string {
	if dir == "." {
		return "."
	}
	return "./" + dir
}

// compiles reports whether every package and test binary of the module builds
// and starts (-run '^$' runs no test, but TestMain and init still run). The
// reason is "" when it does.
func (e *evaluator) compiles(dir string) (string, error) {
	// Most rejected candidates already break the edited package, which is much cheaper to find.
	if r, err := e.docker(30*time.Minute, false, "go", "list", "-export", "-f", "ok", pkgArg(dir)); err != nil {
		return "", err
	} else if !r.TimedOut && r.Exit != 0 {
		return "does not compile", nil
	}
	r, err := e.goTest(30*time.Minute, "-timeout=5m", "-run", "^$")
	switch {
	case err != nil:
		return "", err
	case r.TimedOut:
		return "compile check timed out", nil
	case r.Exit == 0:
		return "", nil
	case strings.Contains(string(r.Stdout)+r.Stderr, "build failed") || strings.Contains(string(r.Stdout)+r.Stderr, "setup failed") || strings.Contains(string(r.Stdout)+r.Stderr, "\n# "):
		return "does not compile", nil
	}
	return "tests do not start", nil
}

// rerun runs the given tests of one directory one at a time, in one container,
// and returns one segment per test, in order.
func (e *evaluator) rerun(dir string, names []string) (map[string]gotest.Outcome, error) {
	pkg := pkgArg(dir)
	script := `pkg=$1; shift; for t in "$@"; do go test -json -count=1 -vet=off -timeout 120s -run "^${t}\$" "$pkg"; echo '{"Action":"sep"}'; done`
	r, err := e.docker(suiteLimit, false, append([]string{"sh", "-c", script, "sh", pkg}, names...)...)
	if err != nil {
		return nil, err
	}
	segs, err := gotest.Parse(bytes.NewReader(r.Stdout), e.module)
	if err != nil {
		return nil, err
	}
	out := map[string]gotest.Outcome{}
	for i, name := range names {
		if i < len(segs) {
			if o, ok := gotest.Single(segs[i][dir], name); ok {
				out[name] = o
			}
		}
	}
	return out, nil
}

// --- the CLI ----------------------------------------------------------------

// CLIRun is one run of `reverberations plan --json` on the working tree.
type CLIRun struct {
	Exit     int    `json:"exit_code"`
	WallMS   int64  `json:"wall_ms"`
	UserMS   int64  `json:"user_ms"`
	SysMS    int64  `json:"sys_ms"`
	MaxRSSMB int64  `json:"max_rss_mb"` // the process and its waited-for children (go list ...), the largest one
	Stderr   string `json:"stderr,omitempty"`
	Stdout   []byte `json:"-"`
}

// lockAnalysis serializes the analyses (the CLI's and ripple's) of every evaluator
// that shares this work root: each needs several GB, and a second one running
// beside it would also disturb the time it is measured by. Waiting for the lock is
// not part of the time. The lock is released when the returned function is called.
func (e *evaluator) lockAnalysis() (func(), error) {
	f, err := os.OpenFile(filepath.Join(filepath.Dir(e.work), ".analysis.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil // closing the file releases the lock
}

func (e *evaluator) runCLI() (CLIRun, error) {
	unlock, err := e.lockAnalysis()
	if err != nil {
		return CLIRun{}, err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(e.ctx, cliLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.rv, "plan", "--json")
	cmd.Dir = e.src
	cmd.Env = append(os.Environ(), e.cliEnv...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	err = cmd.Run()
	r := CLIRun{WallMS: time.Since(start).Milliseconds(), Stdout: out.Bytes(), Stderr: tail(errb.String(), 1000)}
	if e.ctx.Err() != nil {
		return r, e.ctx.Err()
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee) && ee.ExitCode() >= 0:
		r.Exit = ee.ExitCode()
	default:
		r.Exit = -1 // timed out or could not start: a failed analysis
		r.Stderr = tail(err.Error()+" "+r.Stderr, 1000)
	}
	if ps := cmd.ProcessState; ps != nil {
		r.UserMS, r.SysMS = ps.UserTime().Milliseconds(), ps.SystemTime().Milliseconds()
		if ru, ok := ps.SysUsage().(*syscall.Rusage); ok {
			r.MaxRSSMB = ru.Maxrss / 1024 // kilobytes on Linux
		}
	}
	return r, nil
}

// --- the checkout ------------------------------------------------------------

func (e *evaluator) restore() error {
	if _, err := e.sh(e.src, "git", "checkout", "-q", "--", "."); err != nil {
		return err
	}
	if _, err := e.sh(e.src, "git", "clean", "-fdxq"); err != nil {
		return err
	}
	out, err := e.sh(e.src, "git", "status", "--porcelain")
	if err != nil || strings.TrimSpace(out) != "" {
		return fmt.Errorf("checkout is not clean after restore: %v %s", err, out)
	}
	return nil
}

// apply writes the breakage into the (clean) checkout and returns the diff.
func (e *evaluator) apply(c Candidate) (string, error) {
	p := filepath.Join(e.src, filepath.FromSlash(c.File))
	src, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	if c.End > len(src) {
		return "", fmt.Errorf("%s: edit is outside the file", c.File)
	}
	if err := os.WriteFile(p, c.Apply(src), 0o644); err != nil {
		return "", err
	}
	return e.sh(e.src, "git", "diff", "--no-color")
}

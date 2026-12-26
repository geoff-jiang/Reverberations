// Package testrepo builds temporary Git repositories and runs the public
// reverberations binary against them. Test packages must call Main from TestMain.
package testrepo

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

var binPath string

// Main builds the CLI once, runs the package's tests, then removes the binary.
func Main(m *testing.M) {
	dir, err := os.MkdirTemp("", "reverberations-bin-")
	if err != nil {
		panic(err)
	}
	_, file, _, _ := runtime.Caller(0)
	bin := filepath.Join(dir, "reverberations")
	build := exec.Command("go", "build", "-o", bin, "./cmd/reverberations")
	build.Dir = filepath.Join(filepath.Dir(file), "..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		os.RemoveAll(dir)
		panic("building CLI: " + err.Error() + "\n" + string(out))
	}
	binPath = bin
	os.Setenv("REVERBERATIONS_CACHE", "off") // tests of saved plans name a directory of their own
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// Result is the outcome of one CLI run.
type Result struct {
	Stdout, Stderr string
	Code           int
}

// Repo is a temporary Git repository with a deterministic, user-config-free environment.
type Repo struct {
	t   *testing.T
	Dir string
}

func env() []string {
	return append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_TERMINAL_PROMPT=0")
}

// New creates an empty repository (no commits yet) on branch main.
func New(t *testing.T) *Repo {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &Repo{t: t, Dir: dir}
	r.Git("init", "-q", "-b", "main")
	return r
}

// Write creates or replaces a file (and its directories) relative to the repo root.
func (r *Repo) Write(rel, content string) {
	r.t.Helper()
	p := filepath.Join(r.Dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// Remove deletes a file relative to the repo root.
func (r *Repo) Remove(rel string) {
	r.t.Helper()
	if err := os.Remove(filepath.Join(r.Dir, filepath.FromSlash(rel))); err != nil {
		r.t.Fatal(err)
	}
}

// Git runs git in the repo and fails the test on error.
func (r *Repo) Git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = r.Dir, env()
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// Commit stages everything and commits it.
func (r *Repo) Commit(msg string) {
	r.t.Helper()
	r.Git("add", "-A")
	r.Git("commit", "-q", "-m", msg)
}

// Run executes the CLI from the repo root.
func (r *Repo) Run(args ...string) Result { r.t.Helper(); return RunIn(r.t, r.Dir, args...) }

// Command prepares the CLI to run from the repo root with extra environment
// entries, for tests that need to signal or inspect the running process.
func (r *Repo) Command(extraEnv []string, args ...string) *exec.Cmd {
	r.t.Helper()
	if binPath == "" {
		r.t.Fatal("testrepo.Main must be called from TestMain")
	}
	cmd := exec.Command(binPath, args...)
	cmd.Dir, cmd.Env = r.Dir, append(env(), extraEnv...)
	return cmd
}

// RunSub executes the CLI from a subdirectory (slash path) of the repo.
func (r *Repo) RunSub(sub string, args ...string) Result {
	r.t.Helper()
	return RunIn(r.t, filepath.Join(r.Dir, filepath.FromSlash(sub)), args...)
}

// RunIn executes the CLI in any directory.
func RunIn(t *testing.T, dir string, args ...string) Result {
	t.Helper()
	if binPath == "" {
		t.Fatal("testrepo.Main must be called from TestMain")
	}
	cmd := exec.Command(binPath, args...)
	cmd.Dir, cmd.Env = dir, env()
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	res := Result{Stdout: so.String(), Stderr: se.String()}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		res.Code = ee.ExitCode()
	default:
		t.Fatal(err)
	}
	return res
}

// Snapshot captures everything a read-only command must not change: the index
// bytes, refs, and every working-tree file's content.
func (r *Repo) Snapshot() string {
	r.t.Helper()
	var b strings.Builder
	idx, _ := os.ReadFile(filepath.Join(r.Dir, ".git", "index"))
	b.WriteString("index:" + string(idx) + "\n")
	b.WriteString(r.Git("for-each-ref"))
	head, _ := os.ReadFile(filepath.Join(r.Dir, ".git", "HEAD"))
	b.Write(head)
	filepath.WalkDir(r.Dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || (d.IsDir() && d.Name() == ".git") {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			c, _ := os.ReadFile(p)
			b.WriteString(p + ":" + string(c) + "\n")
		}
		return nil
	})
	return b.String()
}

// Proxy writes a module proxy for one module version to a temporary directory
// and returns its file:// URL, for GOPROXY. files maps paths inside the module
// to content and must include go.mod.
func Proxy(t *testing.T, module, version string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	v := filepath.Join(dir, filepath.FromSlash(module), "@v")
	if err := os.MkdirAll(v, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(name, content string) {
		if err := os.WriteFile(filepath.Join(v, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("list", version+"\n")
	put(version+".info", `{"Version":"`+version+`","Time":"2020-01-01T00:00:00Z"}`)
	put(version+".mod", files["go.mod"])
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	for name, content := range files {
		w, err := zw.Create(module + "@" + version + "/" + name)
		if err == nil {
			_, err = w.Write([]byte(content))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	put(version+".zip", zb.String())
	return "file://" + filepath.ToSlash(dir)
}

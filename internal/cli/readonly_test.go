package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

// runWith runs the CLI in the repository's subdirectory sub with extra
// environment entries and a private, empty TMPDIR, which it returns.
func runWith(t *testing.T, r *testrepo.Repo, sub string, env []string, args ...string) (res testrepo.Result, tmp string) {
	t.Helper()
	tmp = t.TempDir()
	cmd := r.Command(append(env, "TMPDIR="+tmp), args...)
	cmd.Dir = filepath.Join(r.Dir, sub)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	return testrepo.Result{Stdout: so.String(), Stderr: se.String(), Code: cmd.ProcessState.ExitCode()}, tmp
}

// goIn runs the go command for test setup.
func goIn(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// A module that replaces ex.com/dep with a directory but has no require line:
// `go list` with -mod=mod would add one.
func replaceWithoutRequire(t *testing.T) *testrepo.Repo {
	r := testrepo.New(t)
	r.Write("dep/go.mod", "module ex.com/dep\n\ngo 1.25\n")
	r.Write("dep/d.go", "package dep\n\nfunc D() int { return 1 }\n")
	r.Write("m/go.mod", "module ex.com/m\n\ngo 1.25\n\nreplace ex.com/dep => ../dep\n")
	r.Write("m/m.go", "package m\n\nimport \"ex.com/dep\"\n\nfunc F() int { return dep.D() }\n")
	r.Write("m/m_test.go", "package m\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { F() }\n")
	r.Commit("init")
	r.Write("m/m.go", "package m\n\nimport \"ex.com/dep\"\n\nfunc F() int { return dep.D() + 1 }\n")
	return r
}

func TestGoModIsNeverWrittenWhateverGoflagsSay(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(t *testing.T) []string{
		"GOFLAGS in the environment": func(t *testing.T) []string { return []string{"GOFLAGS=-mod=mod"} },
		"GOFLAGS from go env -w": func(t *testing.T) []string {
			file := filepath.Join(t.TempDir(), "env")
			if err := os.WriteFile(file, []byte("GOFLAGS=-mod=mod\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return []string{"GOENV=" + file, "GOFLAGS="}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := replaceWithoutRequire(t)
			before := r.Snapshot()
			res, tmp := runWith(t, r, "m", setup(t), "plan")
			if r.Snapshot() != before {
				t.Fatalf("the plan changed the repository (go.mod?)\nstdout: %s\nstderr: %s", res.Stdout, res.Stderr)
			}
			// The module cannot load without the require line: that is a gap, not a silent repair.
			if res.Code != 3 || !strings.Contains(res.Stdout, "ex.com/dep") {
				t.Fatalf("want a gap naming ex.com/dep (exit 3), got exit %d\nstdout: %s\nstderr: %s", res.Code, res.Stdout, res.Stderr)
			}
			assertEmptyDir(t, tmp)
		})
	}
}

// -modfile in GOFLAGS must keep working: only -mod=mod is replaced.
func TestOtherGoflagsSurviveWhenModModeIsDropped(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("dep/go.mod", "module ex.com/dep\n\ngo 1.25\n")
	r.Write("dep/d.go", "package dep\n\nfunc D() int { return 1 }\n")
	r.Write("m/go.mod", "module ex.com/m\n\ngo 1.25\n")
	// Only alt.mod knows the dependency, so the module loads only if -modfile is honored.
	r.Write("m/alt.mod", "module ex.com/m\n\ngo 1.25\n\nrequire ex.com/dep v0.0.0\n\nreplace ex.com/dep => ../dep\n")
	r.Write("m/m.go", "package m\n\nimport \"ex.com/dep\"\n\nfunc F() int { return dep.D() }\n")
	r.Write("m/m_test.go", "package m\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { F() }\n")
	r.Commit("init")
	r.Write("m/m.go", "package m\n\nimport \"ex.com/dep\"\n\nfunc F() int { return dep.D() + 1 }\n")
	before := r.Snapshot()
	res, tmp := runWith(t, r, "m", []string{"GOFLAGS=-mod=mod -modfile=alt.mod"}, "plan")
	if res.Code != 0 || !strings.Contains(res.Stdout, "m.TestF") || r.Snapshot() != before {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", res.Code, res.Stdout, res.Stderr)
	}
	assertEmptyDir(t, tmp)
}

// -mod=vendor is the default of a module with a vendor directory, and must stay.
func TestVendoredModuleLoadsWithoutNetworkOrModuleCache(t *testing.T) {
	t.Parallel()
	proxy := testrepo.Proxy(t, "ex.com/lib", "v1.0.0", map[string]string{
		"go.mod": "module ex.com/lib\n\ngo 1.20\n", "lib.go": "package lib\n\nfunc L() int { return 1 }\n"})
	r := testrepo.New(t)
	r.Write("go.mod", "module ex.com/m\n\ngo 1.25\n\nrequire ex.com/lib v1.0.0\n")
	r.Write("m.go", "package m\n\nimport \"ex.com/lib\"\n\nfunc F() int { return lib.L() }\n")
	r.Write("m_test.go", "package m\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { F() }\n")
	setup := []string{"GOPROXY=" + proxy, "GOSUMDB=off", "GOFLAGS=-modcacherw", "GOMODCACHE=" + t.TempDir()}
	goIn(t, r.Dir, setup, "mod", "tidy")
	goIn(t, r.Dir, setup, "mod", "vendor")
	r.Commit("init")
	r.Write("m.go", "package m\n\nimport \"ex.com/lib\"\n\nfunc F() int { return lib.L() + 1 }\n")
	before := r.Snapshot()
	res, tmp := runWith(t, r, ".", []string{"GOPROXY=off", "GOFLAGS=-mod=vendor", "GOMODCACHE=" + t.TempDir()}, "plan")
	if res.Code != 0 || !strings.Contains(res.Stdout, "m.TestF") || r.Snapshot() != before {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", res.Code, res.Stdout, res.Stderr)
	}
	assertEmptyDir(t, tmp)
}

// In workspace mode go writes the hashes it needs to go.work.sum, even when
// -mod is readonly; the plan must not touch it.
func TestWorkspaceHashesAreNotWrittenToTheUsersFiles(t *testing.T) {
	t.Parallel()
	proxy := testrepo.Proxy(t, "ex.com/lib", "v1.0.0", map[string]string{
		"go.mod": "module ex.com/lib\n\ngo 1.20\n", "lib.go": "package lib\n\nfunc L() int { return 1 }\n"})
	r := testrepo.New(t)
	r.Write("go.work", "go 1.25\n\nuse ./a\n\nuse (\n\t"+filepath.ToSlash(r.Dir)+"/b // absolute\n)\n")
	r.Write("b/go.mod", "module ex.com/b\n\ngo 1.25\n")
	r.Write("a/go.mod", "module ex.com/a\n\ngo 1.25\n\nrequire ex.com/lib v1.0.0\n")
	r.Write("a/a.go", "package a\n\nimport \"ex.com/lib\"\n\nfunc F() int { return lib.L() }\n")
	r.Write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { F() }\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nimport \"ex.com/lib\"\n\nfunc F() int { return lib.L() + 1 }\n")
	before := r.Snapshot()
	// -modcacherw must survive: the module cache the plan fills stays writable.
	cache := t.TempDir()
	env := []string{"GOPROXY=" + proxy, "GOSUMDB=off", "GOFLAGS=-modcacherw", "GOMODCACHE=" + cache}
	res, tmp := runWith(t, r, "a", env, "plan", "--json")
	if st, err := os.Stat(filepath.Join(cache, "ex.com", "lib@v1.0.0")); err != nil || st.Mode().Perm()&0o200 == 0 {
		t.Errorf("-modcacherw was lost: %v, %v", st, err)
	}
	if r.Snapshot() != before {
		t.Fatalf("the plan changed the repository (go.work.sum?)\nstdout: %s\nstderr: %s", res.Stdout, res.Stderr)
	}
	var p struct {
		Targeted struct {
			Tests []struct{ Name string }
		}
	}
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil || len(p.Targeted.Tests) != 1 || p.Targeted.Tests[0].Name != "TestF" {
		t.Fatalf("workspace not analyzed (%v), exit %d\nstdout: %s\nstderr: %s", err, res.Code, res.Stdout, res.Stderr)
	}
	assertEmptyDir(t, tmp)
}

// A run that fails, in or after the workspace copy is made, leaves nothing in
// the temporary directory and nothing in the repository.
func TestFailedRunsLeaveNothingBehind(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		work, mod string
	}{
		"unparsable go.work":      {"go 1.25\n\nuse (\n", goMod},
		"go.work names no module": {"go 1.25\n\nuse ./missing\n", goMod},
		"module outside go.work":  {"go 1.25\n\nuse ./other\n", goMod},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := testrepo.New(t)
			r.Write("go.work", c.work)
			r.Write("go.mod", c.mod)
			r.Write("other/go.mod", "module example.com/other\n\ngo 1.25\n")
			r.Write("a/a.go", "package a\n\nfunc F() int { return 1 }\n")
			r.Commit("init")
			r.Write("a/a.go", "package a\n\nfunc F() int { return 2 }\n")
			before := r.Snapshot()
			res, tmp := runWith(t, r, ".", []string{"GOFLAGS="}, "plan")
			if res.Code == 0 {
				t.Fatalf("expected a gap or a failure:\n%s", res.Stdout)
			}
			t.Logf("exit %d, stderr %q", res.Code, res.Stderr)
			if r.Snapshot() != before {
				t.Error("the repository changed")
			}
			assertEmptyDir(t, tmp)
		})
	}
}

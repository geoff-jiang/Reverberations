package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/gotest"
	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

func TestRunReportsTheFailingTestWithItsPathToTheChange(t *testing.T) {
	t.Parallel()
	r := demo(t)
	before := r.Snapshot()
	res := r.Run("run", "--json")
	var rep gotest.Report
	if err := json.Unmarshal([]byte(res.Stdout), &rep); err != nil {
		t.Fatalf("%v\n%s\n%s", err, res.Stdout, res.Stderr)
	}
	if res.Code != 4 || rep.Result != gotest.Failed || rep.Passed != 1 || rep.Failed != 1 || len(rep.Failures) != 1 {
		t.Fatalf("exit %d\n%s", res.Code, res.Stdout)
	}
	f := rep.Failures[0]
	path := strings.Join(f.Path, " > ")
	if f.Test != "TestPayTenPercentOff" || f.Package != "example.com/shop/checkout" || !strings.Contains(f.Output, "Pay(335) = 301, want 302") ||
		path != "example.com/shop/checkout.TestPayTenPercentOff checkout/checkout_test.go:5 > example.com/shop/checkout.Pay checkout/checkout.go:5 > example.com/shop/invoice.Total invoice/invoice.go:5 > example.com/shop/pricing.Discount pricing/pricing.go:4" {
		t.Errorf("%+v", f)
	}
	if out, err := sh(t, r.Dir, f.Command); err == nil || !strings.Contains(out, "TestPayTenPercentOff") {
		t.Errorf("%q does not reproduce the failure: %v\n%s", f.Command, err, out)
	}
	if r.Snapshot() != before {
		t.Error("the checkout changed")
	}
	text := r.RunSub("pricing", "run") // from anywhere in the module
	if text.Code != 4 || !strings.Contains(text.Stdout, "    -> example.com/shop/pricing.Discount pricing/pricing.go:4\n") {
		t.Errorf("exit %d\n%s", text.Code, text.Stdout)
	}
}

func TestRunExitCodes(t *testing.T) {
	t.Parallel()
	small := func(t *testing.T, test string) *testrepo.Repo {
		r := testrepo.New(t)
		r.Write("sub/go.mod", goMod) // the module is not at the repository root
		r.Write("sub/a/a.go", "package a\n\nfunc A() int { return 1 }\n")
		r.Write("sub/a/a_test.go", "package a\n\nimport \"testing\"\n\n"+test+"\n")
		r.Write("sub/b/b.go", "package b\n\nfunc B() int { return 1 }\n")
		r.Commit("init")
		return r
	}
	const passing = "func TestA(t *testing.T) { A() }"
	for _, c := range []struct {
		name, test, file, content string
		code                      int
		says                      string
	}{
		{"nothing changed", passing, "", "", 0, "nothing was run"},
		{"passed", passing, "sub/a/a.go", "package a\n\nfunc A() int { return 2 }\n", 0, "Result: passed, 1 passed"},
		{"only a data file changed", passing, "sub/a/data.csv", "x", 5, "data.csv"},
		{"no test reaches the change", passing, "sub/b/b.go", "package b\n\nfunc B() int { return 2 }\n", 5, "nothing was run. no targeted test"},
		{"the change does not compile", passing, "sub/a/a.go", "package a\n\nfunc A() int { return \"2\" }\n", 5, "Gaps in the plan"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := small(t, c.test)
			if c.file != "" {
				r.Write(c.file, c.content)
			}
			res := r.RunSub("sub", "run")
			if res.Code != c.code || !strings.Contains(res.Stdout, c.says) {
				t.Errorf("exit %d, want %d and %q\n%s%s", res.Code, c.code, c.says, res.Stdout, res.Stderr)
			}
		})
	}
	t.Run("passed, gaps", func(t *testing.T) {
		t.Parallel()
		r := small(t, passing)
		r.Write("sub/a/a.go", "package a\n\nfunc A() int { return 2 }\n")
		r.Write("sub/a/data.csv", "x")
		if res := r.RunSub("sub", "run"); res.Code != 3 || !strings.Contains(res.Stdout, "Result: passed") || !strings.Contains(res.Stdout, "Gaps in the plan (1)") {
			t.Errorf("exit %d\n%s", res.Code, res.Stdout)
		}
	})
	t.Run("usage", func(t *testing.T) {
		t.Parallel()
		r := small(t, passing)
		for _, args := range [][]string{{"run", "--head", "HEAD"}, {"run", "--timeout", "0s"}, {"run", "TestA"}, {"walk"}} {
			if res := r.RunSub("sub", args...); res.Code != 2 || res.Stdout != "" {
				t.Errorf("%v: exit %d, stdout %q", args, res.Code, res.Stdout)
			}
		}
	})
}

// endless is a module whose changed code is tested by a test that never ends
// and keeps writing the time to the file alive.
func endless(t *testing.T) (r *testrepo.Repo, alive string) {
	t.Helper()
	r = testrepo.New(t)
	alive = filepath.Join(t.TempDir(), "alive")
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nfunc A() int { return 1 }\n")
	r.Write("a/a_test.go", "package a\n\nimport (\n\t\"os\"\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestA(t *testing.T) {\n\tA()\n\tfor {\n\t\tos.WriteFile("+`"`+filepath.ToSlash(alive)+`"`+", []byte(time.Now().String()), 0o644)\n\t\ttime.Sleep(20 * time.Millisecond)\n\t}\n}\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nfunc A() int { return 2 }\n")
	return r, alive
}

// started waits until the endless test is running.
func started(t *testing.T, alive string) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(alive); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the test never started")
		}
	}
}

// ended fails unless the endless test stops within a few seconds.
func ended(t *testing.T, alive string) {
	t.Helper()
	for range 25 { // by its time: a test killed while it writes leaves the file empty
		before, err := os.Stat(alive)
		time.Sleep(200 * time.Millisecond)
		if after, _ := os.Stat(alive); err == nil && after.ModTime().Equal(before.ModTime()) {
			return
		}
	}
	t.Error("the test binary is still running")
}

// Ctrl-C goes to the command only: it must stop the test binary it started. So
// must every other way to end the command from outside.
func TestInterruptingRunStopsTheTests(t *testing.T) {
	t.Parallel()
	for sig, code := range map[syscall.Signal]int{syscall.SIGINT: 130, syscall.SIGTERM: 143, syscall.SIGHUP: 129, syscall.SIGQUIT: 131} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()
			r, alive := endless(t)
			tmp := t.TempDir()
			cmd := r.Command([]string{"TMPDIR=" + tmp}, "run")
			var out bytes.Buffer
			cmd.Stdout = &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer cmd.Process.Kill()
			started(t, alive)
			cmd.Process.Signal(sig)
			cmd.Wait()
			if got := cmd.ProcessState.ExitCode(); got != code || out.Len() > 0 {
				t.Errorf("exit %d, want %d, stdout %q", got, code, out.String())
			}
			ended(t, alive)
			if left := files(tmp); len(left) > 0 {
				t.Errorf("temporary files left: %v", left)
			}
		})
	}
}

// As with `reverberations run 2>&1 | head -1`: nobody reads the rest.
func TestClosedOutputEndsTheRun(t *testing.T) {
	t.Parallel()
	r, _ := endless(t)
	tmp := t.TempDir()
	cmd := r.Command([]string{"TMPDIR=" + tmp}, "run")
	out, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = cmd.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	if _, err := out.Read(make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
	out.Close()
	cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != 141 {
		t.Errorf("exit %d", code)
	}
	if left := files(tmp); len(left) > 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

// selfEditing is a module whose passing test changes another package, as a
// person or an agent may do while the tests are running.
func selfEditing(t *testing.T) *testrepo.Repo {
	t.Helper()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nfunc A() int { return 1 }\n")
	r.Write("a/a_test.go", "package a\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestA(t *testing.T) {\n\tA()\n\tos.WriteFile(\"../c/c.go\", []byte(\"package c\\n\\nfunc C() int { return 2 }\\n\"), 0o644)\n}\n")
	r.Write("c/c.go", "package c\n\nfunc C() int { return 1 }\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nfunc A() int { return 2 }\n")
	return r
}

func TestAnEditDuringTheRunIsNoPass(t *testing.T) {
	t.Parallel()
	r := selfEditing(t)
	before := r.Snapshot()
	if r.Run("plan"); r.Snapshot() != before {
		t.Error("plan ran the test")
	}
	if res := r.Run("run"); res.Code != 5 || !strings.Contains(res.Stdout, "NO VERDICT, 1 passed") || !strings.Contains(res.Stdout, "the code changed after the plan was made (c/c.go)") {
		t.Errorf("exit %d\n%s%s", res.Code, res.Stdout, res.Stderr)
	}
	if res := r.Run("run"); res.Code != 0 { // now it is part of the plan, and writing the same again is no change
		t.Errorf("exit %d\n%s%s", res.Code, res.Stdout, res.Stderr)
	}
}

// The same code in another state for Git, and files that cannot be read, are no
// reason to withhold a verdict.
func TestWhatIsNoEditDuringTheRun(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(t *testing.T, r *testrepo.Repo){
		"a file replaces a directory": func(t *testing.T, r *testrepo.Repo) {
			if err := os.RemoveAll(filepath.Join(r.Dir, "data")); err != nil {
				t.Fatal(err)
			}
			r.Write("data", "now a file\n")
		},
		"unreadable file": func(t *testing.T, r *testrepo.Repo) {
			r.Write("secret.txt", "x\n")
			if err := os.Chmod(filepath.Join(r.Dir, "secret.txt"), 0); err != nil {
				t.Fatal(err)
			}
		},
		"a new file is staged": func(t *testing.T, r *testrepo.Repo) {
			r.Write("a/extra.go", "package a\n")
			r.Write("a/a_test.go", "package a\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestA(t *testing.T) {\n\tA()\n\tif out, err := exec.Command(\"git\", \"add\", \"extra.go\").CombinedOutput(); err != nil {\n\t\tt.Fatalf(\"%s\", out)\n\t}\n}\n")
		},
		"its own output": func(*testing.T, *testrepo.Repo) {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := testrepo.New(t)
			r.Write("go.mod", goMod)
			r.Write("data/a.txt", "x\n")
			r.Write("a/a.go", "package a\n\nfunc A() int { return 1 }\n")
			r.Write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { A() }\n")
			r.Commit("init")
			r.Write("a/a.go", "package a\n\nfunc A() int { return 2 }\n")
			prepare(t, r)
			out, err := os.Create(filepath.Join(r.Dir, "out.txt")) // as `run > out.txt 2>&1` does
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			cmd := r.Command(nil, "run")
			cmd.Stdout, cmd.Stderr = out, out
			cmd.Run()
			if text, _ := os.ReadFile(out.Name()); !strings.Contains(string(text), "Result: passed, 1 passed") {
				t.Errorf("exit %d\n%s", cmd.ProcessState.ExitCode(), text)
			}
		})
	}
}

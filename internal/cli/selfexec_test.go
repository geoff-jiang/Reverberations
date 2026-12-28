package cli_test

import (
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

// editedTargets edits file and returns "Test: path" for every targeted test.
func editedTargets(t *testing.T, r *testrepo.Repo, file, from, to string) map[string]string {
	t.Helper()
	edit(t, r, file, from, to)
	p, _ := targetedOf(t, r)
	out := map[string]string{}
	for _, x := range p.Targeted.Tests {
		names := make([]string, len(x.Path))
		for i, f := range x.Path {
			names[i] = f.Name
		}
		out[x.Name] = strings.Join(names, ">")
	}
	return out
}

// A test that starts its own test program runs what TestMain runs in there, as
// in Prometheus, where TestMain calls main when it finds a flag. The other
// tests of the package are not tied to it.
func TestTestThatStartsItsOwnProgramReachesTestMain(t *testing.T) {
	t.Parallel()
	const testMain = `
func TestMain(m *testing.M) {
	if os.Getenv("RUN_MAIN") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestOther(t *testing.T) {}
`
	for name, c := range map[string]struct{ test, path string }{
		"os.Args in a variable": {`
var self = os.Args[0]

func TestRun(t *testing.T) { exec.Command(self).Run() }
`, "TestRun>self>TestMain>main>greet"},
		"os.Args in the test": {`
func TestRun(t *testing.T) { exec.Command(os.Args[0]).Run() }
`, "TestRun>TestMain>main>greet"},
		"os.Executable in a helper": {`
func start() { exe, _ := os.Executable(); exec.Command(exe).Run() }

func TestRun(t *testing.T) { start() }
`, "TestRun>start>TestMain>main>greet"},
		"the Linux name of the program": {`
func TestRun(t *testing.T) { exec.Command("/proc/self/exe").Run() }
`, "TestRun>TestMain>main>greet"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := testrepo.New(t)
			r.Write("go.mod", goMod)
			r.Write("main.go", "package main\n\nfunc greet() string { return \"hello\" }\n\nfunc main() { println(greet()) }\n")
			r.Write("main_test.go", "package main\n\nimport (\n\t\"os\"\n\t\"os/exec\"\n\t\"testing\"\n)\n"+c.test+testMain)
			// Another package's TestMain has nothing to do with it.
			r.Write("lib/lib_test.go", "package lib\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(m.Run()) }\n\nfunc TestLib(t *testing.T) { _ = os.Args[0] }\n")
			r.Commit("init")
			got := editedTargets(t, r, "main.go", `"hello"`, `"bye"`)
			if len(got) != 1 || got["TestRun"] != c.path {
				t.Fatalf("got %v, want only %s", got, c.path)
			}
		})
	}
}

// exec.Command(os.Args[0], "-test.run=^TestHelper$") runs another test, which
// does its work only in that process.
func TestTestThatStartsAnotherTestReachesIt(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a.go", "package shop\n\nfunc greet() string { return \"hello\" }\n")
	r.Write("a_test.go", `package shop

import (
	"os"
	"os/exec"
	"testing"
)

func TestHelper(t *testing.T) {
	if os.Getenv("HELPER") != "" {
		println(greet())
	}
}

func TestParent(t *testing.T) { exec.Command(os.Args[0], "-test.run=^TestHelper$").Run() }

func TestOther(t *testing.T) { exec.Command(os.Args[0], "-test.run=^TestNone$").Run() }
`)
	r.Commit("init")
	got := editedTargets(t, r, "a.go", `"hello"`, `"bye"`)
	if len(got) != 2 || got["TestHelper"] == "" || got["TestParent"] != "TestParent>TestHelper>greet" {
		t.Fatalf("got %v", got)
	}
	r.Commit("change")
	got = editedTargets(t, r, "a_test.go", `"HELPER"`, `"HELP"`)
	if len(got) != 2 || !strings.HasPrefix(got["TestParent"], "TestParent>TestHelper") {
		t.Fatalf("got %v", got)
	}
}

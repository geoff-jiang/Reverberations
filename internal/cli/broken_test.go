package cli_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

type gapsPlan struct {
	Gaps []struct {
		File   string
		Line   int
		Reason string
	}
	Limits []string
}

func gapsOf(t *testing.T, r *testrepo.Repo) (gapsPlan, testrepo.Result) {
	t.Helper()
	res := r.Run("plan", "--json")
	var p gapsPlan
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil {
		t.Fatalf("bad JSON: %v\n%s\n%s", err, res.Stdout, res.Stderr)
	}
	return p, res
}

// A type error in a dependency leaves the analyzed package without type
// information although its own error list is empty.
func TestTypeErrorInDependencyIsAGapNamingRootCauseAndAffectedPackages(t *testing.T) {
	t.Parallel()
	ext := t.TempDir() // outside the repository, like the module cache
	if err := os.WriteFile(filepath.Join(ext, "go.mod"), []byte("module example.com/ext\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ext, "ext.go"), []byte("package ext\n\nfunc X() int { return \"no\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := testrepo.New(t)
	r.Write("go.mod", goMod+"\nrequire (\n\texample.com/dep v0.0.0\n\texample.com/ext v0.0.0\n)\n\nreplace example.com/dep => ./dep\n\nreplace example.com/ext => "+ext+"\n")
	r.Write("dep/go.mod", "module example.com/dep\n\ngo 1.25\n")
	r.Write("dep/dep.go", "package dep\n\nfunc D() int { return \"no\" }\n")
	src := "package a\n\nimport (\n\t\"example.com/dep\"\n\t\"example.com/ext\"\n)\n\nfunc F() int { return dep.D() + ext.X() }\n\nfunc G() int { return 1 }\n"
	r.Write("a/a.go", src)
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(src, "return 1", "return 2", 1))
	p, res := gapsOf(t, r)
	if res.Code != 3 {
		t.Fatalf("exit %d, want 3\n%s", res.Code, res.Stdout)
	}
	var depGap, extGap, affected bool
	for _, g := range p.Gaps {
		if strings.Contains(g.Reason, ext) || strings.HasPrefix(g.File, "/") {
			t.Errorf("absolute path in gap: %+v", g)
		}
		switch {
		case g.File == "dep/dep.go" && g.Line == 3:
			depGap = true
		case g.File == "example.com/ext":
			extGap = true
		case strings.Contains(g.Reason, "no usable type information") && strings.Contains(g.Reason, "example.com/shop/a"):
			affected = true
		}
	}
	if !depGap || !extGap || !affected {
		t.Fatalf("dep %v ext %v affected %v: %+v", depGap, extGap, affected, p.Gaps)
	}
}

func TestToolBuiltWithOlderGoThanModuleSelectsIsOneClearProblem(t *testing.T) {
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	// Reports a newer selected toolchain; everything else goes to the real go.
	script := "#!/bin/sh\nif [ \"$1 $2 $3\" = \"env GOROOT GOVERSION\" ]; then printf '/nonexistent\\ngo1.99.0\\n'; exit 0; fi\nexec " + realGo + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nfunc F() int { return 1 }\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nfunc F() int { return 2 }\n")
	p, res := gapsOf(t, r)
	if res.Code != 3 || len(p.Gaps) != 1 {
		t.Fatalf("want exactly one gap and exit 3, got exit %d: %+v", res.Code, p.Gaps)
	}
	for _, want := range []string{"built with go1.", "selects go1.99.0", "Rebuild the tool with go1.99.0"} {
		if !strings.Contains(p.Gaps[0].Reason, want) {
			t.Errorf("reason lacks %q: %s", want, p.Gaps[0].Reason)
		}
	}
}

func TestUnavailableToolchainIsClear(t *testing.T) {
	t.Setenv("GOTOOLCHAIN", "local")
	r := testrepo.New(t)
	r.Write("go.mod", "module example.com/shop\n\ngo 1.99\n")
	r.Write("a/a.go", "package a\n\nfunc F() int { return 1 }\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nfunc F() int { return 2 }\n")
	p, res := gapsOf(t, r)
	if res.Code != 3 || len(p.Gaps) != 1 {
		t.Fatalf("want exactly one gap and exit 3, got exit %d: %+v", res.Code, p.Gaps)
	}
	g := p.Gaps[0].Reason
	if !strings.Contains(g, "go.mod requires go >= 1.99") || !strings.Contains(g, "GOTOOLCHAIN=auto") || strings.Contains(g, "exit status") {
		t.Errorf("unclear: %s", g)
	}
}

func TestStandingLimitsAreSeparateFromGapsAndExitCode(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nfunc F() int { return 1 }\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nfunc F() int { return 2 }\n")
	p, res := gapsOf(t, r)
	if res.Code != 0 || len(p.Gaps) != 0 || len(p.Limits) == 0 || !strings.Contains(strings.Join(p.Limits, "|"), "reflection") {
		t.Fatalf("exit %d gaps %+v limits %v", res.Code, p.Gaps, p.Limits)
	}
	if text := r.Run("plan").Stdout; !strings.Contains(text, "Standing limits") || !strings.Contains(text, "reflection") {
		t.Fatalf("text lacks limits:\n%s", text)
	}
}

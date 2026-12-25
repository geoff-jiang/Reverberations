package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

var analysisTime = regexp.MustCompile(`(?m)^  "analysis_ms": [0-9]+,?\n`)

// withoutAnalysisTime removes the one field of the JSON that differs between
// runs, so that the rest can be compared byte for byte.
func withoutAnalysisTime(s string) string { return analysisTime.ReplaceAllString(s, "") }

func TestJSONHasAnalysisTimeAndItIsTheOnlyFieldThatDiffersBetweenRuns(t *testing.T) {
	t.Parallel()
	r := shop(t)
	r.Write("pricing/pricing.go", strings.Replace(pricing, "func Round(x int) int { return x }", "func Round(x int) int { return x + 1 }", 1))
	var runs [2]map[string]any
	var raw [2]string
	for i := range runs {
		res := r.Run("plan", "--json")
		if err := json.Unmarshal([]byte(res.Stdout), &runs[i]); err != nil {
			t.Fatalf("bad JSON: %v\n%s", err, res.Stdout)
		}
		raw[i] = res.Stdout
		ms, ok := runs[i]["analysis_ms"].(float64)
		if !ok || ms != float64(int64(ms)) || ms < 0 {
			t.Fatalf("analysis_ms must be a non-negative integer, got %v (%T)", runs[i]["analysis_ms"], runs[i]["analysis_ms"])
		}
		delete(runs[i], "analysis_ms")
	}
	if !reflect.DeepEqual(runs[0], runs[1]) || withoutAnalysisTime(raw[0]) != withoutAnalysisTime(raw[1]) || strings.Contains(withoutAnalysisTime(raw[0]), "analysis_ms") {
		t.Fatalf("runs differ in more than analysis_ms:\n%s\n%s", raw[0], raw[1])
	}
	if strings.Contains(r.Run("plan").Stdout, "analysis_ms") {
		t.Fatal("the text must not carry the time")
	}
}

func TestNestedModuleProblemsNameTheFileFromTheRepositoryRoot(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("svc/go.mod", "module example.com/svc\n\ngo 1.99\n")
	r.Write("svc/a/a.go", "package a\n\nfunc F() int { return 1 }\n")
	r.Commit("init")
	r.Write("svc/a/a.go", "package a\n\nfunc F() int { return 2 }\n")
	res, _ := runWith(t, r, "svc", []string{"GOTOOLCHAIN=local"}, "plan", "--json")
	var out struct {
		Gaps []struct{ File, Reason string }
	}
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil || len(out.Gaps) != 1 {
		t.Fatalf("want one gap (%v): %s\n%s", err, res.Stdout, res.Stderr)
	}
	if out.Gaps[0].File != "svc/go.mod" {
		t.Fatalf("gap names %q, want svc/go.mod", out.Gaps[0].File)
	}
}

// Several declarations of one name in one file, such as var _ = f(), tie on
// package, name, kind and file: they must come out by line, whatever the sort
// algorithm does with ties. The changed ones (head lines, 4 apart) and the
// removed ones (base lines, 2 apart) interleave.
func TestOrderingIsTotalForDeclarationsThatShareAName(t *testing.T) {
	t.Parallel()
	const prelude = "package a\n\nfunc f(i int) int { return i }\n\n"
	base, head := prelude, prelude
	for i := 0; i < 40; i++ {
		base += fmt.Sprintf("var _ = f(%d)\n\n", i)
	}
	for i := 0; i < 20; i++ {
		head += fmt.Sprintf("var _ = f(%d)\n\n\n\n", i+1000)
	}
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", base)
	r.Commit("init")
	r.Write("a/a.go", head)
	res := r.Run("plan", "--json")
	var out struct {
		Decls []struct {
			Line    int
			Removed bool
		} `json:"changed_declarations"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil || len(out.Decls) != 40 {
		t.Fatalf("want 40 declarations (%v), got %d", err, len(out.Decls))
	}
	for i := 1; i < len(out.Decls); i++ {
		a, b := out.Decls[i-1], out.Decls[i]
		if b.Line < a.Line || b.Line == a.Line && a.Removed && !b.Removed {
			t.Fatalf("entry %d (line %d, removed %v) after line %d (removed %v): ties are not ordered by line", i, b.Line, b.Removed, a.Line, a.Removed)
		}
	}
}

// When go list cannot say which files are embedded, a non-Go file's gap says
// the check failed, so the reader knows why "not a Go file" may be wrong.
func TestFailedEmbedCheckIsSaidInTheGap(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod+"\nbogus line\n") // go env reads it, go list rejects it
	r.Write("a/a.go", "package a\n\nimport _ \"embed\"\n\n//go:embed data.txt\nvar D string\n")
	r.Write("a/data.txt", "x\n")
	r.Commit("init")
	r.Write("a/data.txt", "y\n")
	res := r.Run("plan", "--json")
	var out struct {
		Gaps []struct{ File, Reason string }
	}
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil || len(out.Gaps) != 1 || out.Gaps[0].File != "a/data.txt" {
		t.Fatalf("want one gap at a/data.txt (%v): %s\n%s", err, res.Stdout, res.Stderr)
	}
	if g := out.Gaps[0].Reason; !strings.Contains(g, "//go:embed") || !strings.Contains(g, "failed") || !strings.Contains(g, "bogus") {
		t.Fatalf("the reason does not say that the embed check failed: %s", g)
	}
}

func TestFailedWriteToStandardOutputIsReported(t *testing.T) {
	t.Parallel()
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip("no /dev/full")
	}
	defer full.Close()
	r := shop(t)
	var se strings.Builder
	cmd := r.Command(nil, "plan")
	cmd.Stdout, cmd.Stderr = full, &se
	err = cmd.Run()
	if cmd.ProcessState.ExitCode() != 1 || !strings.Contains(se.String(), "standard output") {
		t.Fatalf("exit %d (%v), stderr %q: want exit 1 and a message naming standard output", cmd.ProcessState.ExitCode(), err, se.String())
	}
}

func TestStandingLimitsNameTheModuleBoundary(t *testing.T) {
	t.Parallel()
	r := shop(t)
	r.Write("pricing/pricing.go", strings.Replace(pricing, "func Round(x int) int { return x }", "func Round(x int) int { return x + 1 }", 1))
	res := r.Run("plan", "--json")
	var out struct{ Limits []string }
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatal(err)
	}
	want := "only tests of the analyzed module are considered; tests of other modules that depend on it are not"
	if !slices.Contains(out.Limits, want) || !strings.Contains(r.Run("plan").Stdout, "  "+want+"\n") {
		t.Fatalf("limit %q missing: %v", want, out.Limits)
	}
}

package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

func TestMain(m *testing.M) { testrepo.Main(m) }

const goMod = "module example.com/shop\n\ngo 1.25\n"

const pricing = `package pricing

type Calc struct{}

func Round(x int) int { return x }

func (c *Calc) Round(x int) int { return x }
`

func shop(t *testing.T) *testrepo.Repo {
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("pricing/pricing.go", pricing)
	r.Commit("init")
	return r
}

func TestUnstagedEditListsMethodWithReceiver(t *testing.T) {
	t.Parallel()
	r := shop(t)
	r.Write("pricing/pricing.go", strings.Replace(pricing, "(c *Calc) Round(x int) int { return x }", "(c *Calc) Round(x int) int { return x + 1 }", 1))
	res := r.Run("plan")
	if res.Code != 0 {
		t.Fatalf("code %d, stderr %q", res.Code, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "example.com/shop/pricing.(*Calc).Round  pricing/pricing.go:7") {
		t.Fatalf("method not listed:\n%s", res.Stdout)
	}
	if strings.Contains(res.Stdout, "pricing.Round") {
		t.Fatalf("same-named plain function leaked in:\n%s", res.Stdout)
	}
}

type jsonPlan struct {
	SchemaVersion int    `json:"schema_version"`
	Result        string `json:"result"`
	Compared      struct {
		Base       string `json:"base"`
		BaseCommit string `json:"base_commit"`
		Head       string `json:"head"`
	} `json:"compared"`
	Module    string `json:"module"`
	Functions []struct {
		Package, Receiver, Name, File string
		Line                          int
		Removed                       bool
	} `json:"changed_functions"`
	Declarations []struct {
		Kind, Package, Name, File string
		Line                      int
		Removed                   bool
	} `json:"changed_declarations"`
	Gaps []struct {
		File   string
		Line   int
		Reason string
	} `json:"gaps"`
}

func planJSON(t *testing.T, r *testrepo.Repo, args ...string) (jsonPlan, testrepo.Result) {
	t.Helper()
	res := r.Run(append([]string{"plan", "--json"}, args...)...)
	var p jsonPlan
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil {
		t.Fatalf("bad JSON: %v\nstdout: %s\nstderr: %s", err, res.Stdout, res.Stderr)
	}
	return p, res
}

func qualified(pkg, recv, name string) string {
	if recv == "" {
		return pkg + "." + name
	}
	return pkg + ".(" + recv + ")." + name
}

// assertSamePlan checks that the text output lists exactly what the JSON lists.
func assertSamePlan(t *testing.T, r *testrepo.Repo) jsonPlan {
	t.Helper()
	p, jres := planJSON(t, r)
	tres := r.Run("plan")
	if tres.Code != jres.Code {
		t.Fatalf("exit codes differ: text %d json %d", tres.Code, jres.Code)
	}
	var want []string
	for _, f := range p.Functions {
		want = append(want, fmt.Sprintf("  %s  %s:%d%s", qualified(f.Package, f.Receiver, f.Name), f.File, f.Line, removedNote(f.Removed)))
	}
	for _, d := range p.Declarations {
		want = append(want, fmt.Sprintf("  %s %s.%s  %s:%d%s", d.Kind, d.Package, d.Name, d.File, d.Line, removedNote(d.Removed)))
	}
	for _, g := range p.Gaps {
		loc := g.File
		if g.Line != 0 {
			loc = fmt.Sprintf("%s:%d", g.File, g.Line)
		}
		want = append(want, fmt.Sprintf("  %s: %s", loc, g.Reason))
	}
	var got []string
	listing, _, _ := strings.Cut(tres.Stdout, "\nStanding limits")
	listing, _, _ = strings.Cut(listing, "\nRecommendations")
	for _, l := range strings.Split(listing, "\n") {
		if strings.HasPrefix(l, "  ") {
			got = append(got, l)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("text and JSON disagree\ntext:\n%s\njson-derived:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(tres.Stdout, fmt.Sprintf("%d changed function(s)", len(p.Functions))) {
		t.Fatalf("text summary count wrong:\n%s", tres.Stdout)
	}
	return p
}

func removedNote(removed bool) string {
	if removed {
		return "  (removed; file and line are in the base version)"
	}
	return ""
}

func names(p jsonPlan) []string {
	var out []string
	for _, f := range p.Functions {
		out = append(out, qualified(f.Package, f.Receiver, f.Name))
	}
	return out
}

func TestStagedUnstagedAndUntrackedAreAllIncluded(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nfunc Staged() int { return 1 }\n\nfunc Unstaged() int { return 1 }\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nfunc Staged() int { return 2 }\n\nfunc Unstaged() int { return 1 }\n")
	r.Git("add", "a/a.go")
	r.Write("a/a.go", "package a\n\nfunc Staged() int { return 2 }\n\nfunc Unstaged() int { return 2 }\n")
	r.Write("b/new.go", "package b\n\nfunc Fresh() {}\n")
	p := assertSamePlan(t, r)
	got := strings.Join(names(p), ",")
	want := "example.com/shop/a.Staged,example.com/shop/a.Unstaged,example.com/shop/b.Fresh"
	if got != want || p.Result != "complete" {
		t.Fatalf("got %s (%s), want %s", got, p.Result, want)
	}
}

func TestSameNamedFunctionsStayDistinct(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	a := "package a\n\ntype T struct{}\n\ntype U struct{}\n\nfunc Run() int { return 1 }\n\nfunc (T) Run() int { return 1 }\n\nfunc (*U) Run() int { return 1 }\n"
	r.Write("a/a.go", a)
	r.Write("b/b.go", "package b\n\nfunc Run() int { return 1 }\n")
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(a, "func (T) Run() int { return 1 }", "func (T) Run() int { return 2 }", 1))
	if p := assertSamePlan(t, r); strings.Join(names(p), ",") != "example.com/shop/a.(T).Run" {
		t.Fatalf("got %v", names(p))
	}
	r.Write("b/b.go", "package b\n\nfunc Run() int { return 2 }\n")
	if p := assertSamePlan(t, r); strings.Join(names(p), ",") != "example.com/shop/a.(T).Run,example.com/shop/b.Run" {
		t.Fatalf("got %v", names(p))
	}
}

func TestSeveralEditsInOneFileAreIndependent(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	src := "package a\n\nconst Rate = 1\n\nfunc One() int { return 1 }\n\nfunc Two() int { return 1 }\n\nfunc Three() int { return 1 }\n"
	r.Write("a/a.go", src)
	r.Commit("init")
	r.Write("a/a.go", strings.NewReplacer("Rate = 1", "Rate = 2", "func One() int { return 1 }", "func One() int { return 9 }", "func Three() int { return 1 }", "func Three() int { return 9 }").Replace(src))
	p := assertSamePlan(t, r)
	if got := strings.Join(names(p), ","); got != "example.com/shop/a.One,example.com/shop/a.Three" {
		t.Fatalf("got %s", got)
	}
	if len(p.Gaps) != 0 || len(p.Declarations) != 1 || p.Declarations[0].Name != "Rate" || p.Declarations[0].Line != 3 || p.Result != "complete" {
		t.Fatalf("constant edit must be a changed declaration at line 3, not a gap: %+v", p)
	}
	if res := r.Run("plan"); res.Code != 0 {
		t.Fatalf("exit %d, want 0", res.Code)
	}
}

func TestPureDeletionBesideFunctionEditReportsBothFunctions(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	src := "package a\n\nfunc One() int {\n\tx := 1\n\tx += 5\n\treturn x\n}\n\nfunc Two() int { return 1 }\n"
	r.Write("a/a.go", src)
	r.Commit("init")
	r.Write("a/a.go", strings.NewReplacer("\tx += 5\n", "", "func Two() int { return 1 }", "func Two() int { return 2 }").Replace(src))
	p := assertSamePlan(t, r)
	if got := strings.Join(names(p), ","); got != "example.com/shop/a.One,example.com/shop/a.Two" || len(p.Gaps) != 0 {
		t.Fatalf("got %s gaps %+v", got, p.Gaps)
	}
	// A line deletion with nothing else changing is a changed function too.
	r.Git("checkout", "--", "a/a.go")
	r.Write("a/a.go", strings.Replace(src, "\tx += 5\n", "", 1))
	if p, res := planJSON(t, r); res.Code != 0 || strings.Join(names(p), ",") != "example.com/shop/a.One" || p.Functions[0].Line != 3 || len(p.Gaps) != 0 {
		t.Fatalf("deletion-only: code %d %+v", res.Code, p)
	}
}

func TestRemovedFunctionBesideNeighbouringEditIsNamedNotAGap(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nconst K = 1\n\nfunc Gone() {}\n\nfunc Stay() int { return 1 }\n")
	r.Commit("init")
	// One hunk: Gone is removed and Stay is edited right below it.
	r.Write("a/a.go", "package a\n\nconst K = 1\n\nfunc Stay() int { return 2 }\n")
	p := assertSamePlan(t, r)
	if len(p.Gaps) != 0 || strings.Join(names(p), ",") != "example.com/shop/a.Gone,example.com/shop/a.Stay" || !p.Functions[0].Removed || p.Functions[0].Line != 5 || p.Functions[1].Removed {
		t.Fatalf("removal hidden by neighbouring edit: %+v", p)
	}
	// A const replaced by a function in one hunk: the const is removed, the function is new.
	r.Git("checkout", "--", "a/a.go")
	r.Write("a/a.go", "package a\n\nfunc K() int { return 1 }\n\nfunc Gone() {}\n\nfunc Stay() int { return 1 }\n")
	p = assertSamePlan(t, r)
	if len(p.Gaps) != 0 || strings.Join(names(p), ",") != "example.com/shop/a.K" || len(p.Declarations) != 1 || !p.Declarations[0].Removed || p.Declarations[0].Kind != "const" || p.Declarations[0].Name != "K" {
		t.Fatalf("replaced const hidden: %+v", p)
	}
}

func TestOtherChangesAreGaps(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n")
	r.Write("a/data.txt", "x\n")
	r.Write("a/gone.go", "package a\n\nfunc G() {}\n")
	r.Write("a/win_windows.go", "package a\n")
	r.Write("sub/go.mod", "module example.com/other\n\ngo 1.25\n")
	r.Commit("init")
	r.Write("a/data.txt", "y\n")
	r.Write("go.mod", goMod+"\nrequire example.com/x v1.0.0\n")
	r.Remove("a/gone.go")
	r.Write("a/win_windows.go", "package a\n\nfunc W() {}\n")
	r.Write("sub/x.go", "package sub\n\nfunc X() {}\n")
	r.Write("a/broken.go", "package a\n\nfunc (\n")
	p, res := planJSON(t, r)
	// gone.go was deleted: its function is removed, which is traced rather than a gap.
	if res.Code != 3 || len(p.Functions) != 1 || p.Functions[0].Name != "G" || !p.Functions[0].Removed {
		t.Fatalf("code %d functions %v", res.Code, names(p))
	}
	reasons := map[string]string{}
	for _, g := range p.Gaps {
		reasons[g.File] += g.Reason + "; "
	}
	for file, frag := range map[string]string{
		"a/data.txt": "not a Go file", "go.mod": "go.mod changed",
		"a/win_windows.go": "build configuration", "sub/x.go": "nested module", "a/broken.go": "cannot parse",
	} {
		if !strings.Contains(reasons[file], frag) {
			t.Errorf("%s: reason %q lacks %q", file, reasons[file], frag)
		}
	}
	assertSamePlan(t, r)
}

func TestEmptyDiffIsExplicitAndExitsZero(t *testing.T) {
	t.Parallel()
	r := shop(t)
	res := r.Run("plan")
	if res.Code != 0 || !strings.Contains(res.Stdout, "no changes") {
		t.Fatalf("code %d\n%s", res.Code, res.Stdout)
	}
	p, _ := planJSON(t, r)
	if p.Result != "no_changes" || p.Functions == nil || len(p.Gaps) != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestPlanStatesWhatWasCompared(t *testing.T) {
	t.Parallel()
	r := shop(t)
	head := strings.TrimSpace(r.Git("rev-parse", "HEAD"))
	p, _ := planJSON(t, r)
	if p.SchemaVersion != 1 || p.Compared.Base != "HEAD" || p.Compared.BaseCommit != head || p.Compared.Head != "working tree" || p.Module != "example.com/shop" {
		t.Fatalf("%+v", p)
	}
	if out := r.Run("plan").Stdout; !strings.Contains(out, "Compared: HEAD ("+head+") with working tree") {
		t.Fatalf("text:\n%s", out)
	}
}

func TestFailuresExitDifferentlyFromGaps(t *testing.T) {
	t.Parallel()
	notRepo := testrepo.RunIn(t, t.TempDir(), "plan")
	if notRepo.Code != 1 || notRepo.Stdout != "" || !strings.Contains(notRepo.Stderr, "Git repository") {
		t.Fatalf("outside git: %+v", notRepo)
	}
	r := testrepo.New(t)
	r.Write("README.md", "x\n")
	r.Commit("init")
	if res := r.Run("plan"); res.Code != 1 || res.Stdout != "" || !strings.Contains(res.Stderr, "Go module") {
		t.Fatalf("no go.mod: %+v", res)
	}
	empty := testrepo.New(t)
	empty.Write("go.mod", goMod)
	if res := empty.Run("plan"); res.Code != 1 || res.Stdout != "" || !strings.Contains(res.Stderr, "no commits") {
		t.Fatalf("no commits: %+v", res)
	}
	if res := r.Run("plan", "--bogus"); res.Code != 2 || res.Stdout != "" {
		t.Fatalf("bad flag: %+v", res)
	}
	if res := r.Run(); res.Code != 2 || res.Stdout != "" {
		t.Fatalf("no subcommand: %+v", res)
	}
}

func TestOnlyThePlanGoesToStdout(t *testing.T) {
	t.Parallel()
	r := shop(t)
	r.Write("pricing/pricing.go", strings.Replace(pricing, "func Round(x int) int { return x }", "func Round(x int) int { return x * 2 }", 1))
	res := r.Run("plan", "--json")
	if res.Stderr != "" || !json.Valid([]byte(res.Stdout)) {
		t.Fatalf("stdout must be exactly JSON, stderr empty: %+v", res)
	}
}

func TestRepeatableAndReadOnly(t *testing.T) {
	t.Parallel()
	r := shop(t)
	r.Write("pricing/pricing.go", strings.Replace(pricing, "{ return x }", "{ return x + 1 }", 1))
	r.Write("new.go", "package shop\n\nfunc N() {}\n")
	r.Write("pricing/stage.go", "package pricing\n")
	r.Git("add", "pricing/stage.go")
	// Make the index stat-dirty: git diff would rewrite it to refresh the entry.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(r.Dir, "go.mod"), old, old); err != nil {
		t.Fatal(err)
	}
	status := r.Git("--no-optional-locks", "status", "--porcelain")
	before := r.Snapshot()
	first := r.Run("plan")
	for i := 0; i < 3; i++ {
		if again := r.Run("plan"); again != first {
			t.Fatalf("output changed between runs:\n%+v\n%+v", first, again)
		}
	}
	if r.Snapshot() != before || r.Git("--no-optional-locks", "status", "--porcelain") != status {
		t.Fatal("repository changed")
	}
}

func TestAwkwardPathsAndUserGitConfig(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("mods/app/go.mod", "module example.com/app\n\ngo 1.25\n")
	r.Write("mods/app/my+pkg/ünï code.go", "package mypkg\n\nfunc Calc() int { return 1 }\n")
	r.Write("mods/app/main.go", "package main\n\nfunc main() {}\n")
	r.Write("README.md", "hi\n")
	r.Commit("init")
	r.Git("config", "diff.noprefix", "true")
	r.Git("config", "diff.mnemonicPrefix", "true")
	r.Git("config", "color.ui", "always")
	r.Git("config", "diff.external", "echo")
	r.Git("config", "diff.renames", "copies")
	r.Git("config", "diff.context", "9")
	r.Git("config", "core.quotepath", "true")
	r.Write("mods/app/my+pkg/ünï code.go", "package mypkg\n\nfunc Calc() int { return 2 }\n")
	r.Write("mods/app/main.go", "package main\n\nfunc main() { _ = 1 }\n")
	r.Write("README.md", "changed\n")
	for _, sub := range []string{"", "mods", "mods/app", "mods/app/my+pkg"} {
		res := r.RunSub(sub, "plan", "--json")
		if sub == "" || sub == "mods" {
			// no go.mod at or above these directories
			if res.Code != 1 {
				t.Fatalf("%q: want failure, got %+v", sub, res)
			}
			continue
		}
		var p jsonPlan
		if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil {
			t.Fatalf("%q: %v\n%+v", sub, err, res)
		}
		got := strings.Join(names(p), ",")
		want := "example.com/app.main,example.com/app/my+pkg.Calc"
		if got != want {
			t.Fatalf("%q: got %s want %s\n%s", sub, got, want, res.Stderr)
		}
		if res.Code != 3 || len(p.Gaps) != 1 || p.Gaps[0].File != "README.md" || p.Gaps[0].Reason != "outside the analyzed module" {
			t.Fatalf("%q: outside-module change must be a gap: %+v", sub, p.Gaps)
		}
		if p.Functions[1].File != "mods/app/my+pkg/ünï code.go" {
			t.Fatalf("file path mangled: %q", p.Functions[1].File)
		}
	}
}

func TestChangesOutsideEditedLinesAreNeverSilent(t *testing.T) {
	t.Parallel()
	src := "package a\n\nimport \"text/template\"\n\nfunc F() string {\n\treturn `x\ny`\n}\n\nvar T = template.New\n"
	for name, c := range map[string]struct{ old, new, attrs, wantGap, wantFn, wantDecl string }{
		"import swapped":           {"text/template", "html/template", "", "", "", "T"}, // T uses template without a changed line
		"package renamed":          {"package a", "package z", "", "package renamed", "", ""},
		"blank line in raw string": {"`x\n", "`x\n\n", "", "", "example.com/shop/a.F", ""},
		"binary attribute":         {"return `x", "return `w", "*.go binary\n", "", "example.com/shop/a.F", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := testrepo.New(t)
			r.Write("go.mod", goMod)
			r.Write("a/a.go", src)
			if c.attrs != "" {
				r.Write(".gitattributes", c.attrs)
			}
			r.Commit("init")
			r.Write("a/a.go", strings.Replace(src, c.old, c.new, 1))
			p := assertSamePlan(t, r)
			if got := strings.Join(names(p), ","); got != c.wantFn {
				t.Errorf("functions %q, want %q", got, c.wantFn)
			}
			if c.wantDecl != "" && (len(p.Declarations) != 1 || p.Declarations[0].Name != c.wantDecl) {
				t.Errorf("declarations %+v, want %s", p.Declarations, c.wantDecl)
			}
			if c.wantGap == "" && len(p.Gaps) != 0 || c.wantGap != "" && (len(p.Gaps) != 1 || !strings.Contains(p.Gaps[0].Reason, c.wantGap)) {
				t.Errorf("gaps %+v, want %q", p.Gaps, c.wantGap)
			}
		})
	}
}

package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

const (
	rvPricing  = "package pricing\n\nfunc Round(x int) int { return x }\n\nfunc Other(x int) int { return x }\n"
	rvCheckout = "package checkout\n\nimport \"example.com/shop/pricing\"\n\nfunc Total(x int) int { return pricing.Round(x) }\n"
	rvTest     = "package checkout\n\nimport \"testing\"\n\nfunc TestTotal(t *testing.T) { _ = Total(1) }\n"
)

// rvRepo has commits c1 (base) and c2 (Round edited); it returns their ids.
func rvRepo(t *testing.T) (r *testrepo.Repo, c1, c2 string) {
	r = testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("pricing/pricing.go", rvPricing)
	r.Write("checkout/checkout.go", rvCheckout)
	r.Write("checkout/checkout_test.go", rvTest)
	r.Commit("c1")
	c1 = strings.TrimSpace(r.Git("rev-parse", "HEAD"))
	r.Write("pricing/pricing.go", strings.Replace(rvPricing, "Round(x int) int { return x }", "Round(x int) int { return x + 1 }", 1))
	r.Commit("c2")
	c2 = strings.TrimSpace(r.Git("rev-parse", "HEAD"))
	return
}

type rvPlan struct {
	Module   string
	Compared struct {
		Base       string
		BaseCommit string `json:"base_commit"`
		Head       string
		HeadCommit string `json:"head_commit"`
	}
	Changed  []struct{ Name string } `json:"changed_functions"`
	Targeted struct{ Tests []struct{ Name string } }
	Gaps     []struct{ File, Reason string }
}

func rvJSON(t *testing.T, r *testrepo.Repo, args ...string) (rvPlan, testrepo.Result) {
	t.Helper()
	res := r.Run(append([]string{"plan", "--json"}, args...)...)
	var p rvPlan
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil {
		t.Fatalf("bad JSON: %v\nstdout %s\nstderr %s", err, res.Stdout, res.Stderr)
	}
	return p, res
}

func changedNames(p rvPlan) string {
	var n []string
	for _, c := range p.Changed {
		n = append(n, c.Name)
	}
	return strings.Join(n, ",")
}

func TestBaseComparesWithWorkingTreeAndHeadComparesTwoCommits(t *testing.T) {
	r, c1, c2 := rvRepo(t)
	// uncommitted and untracked work must only count when the working tree is compared
	r.Write("pricing/pricing.go", strings.Replace(rvPricing, "Round(x int) int { return x }", "Round(x int) int { return x + 1 }", 1)+"\nfunc Round2() int { return 1 }\n")
	r.Write("pricing/untracked.go", "package pricing\n\nfunc Fresh() int { return 1 }\n")
	p, res := rvJSON(t, r, "--base", c1)
	if p.Compared.Base != c1 || p.Compared.BaseCommit != c1 || p.Compared.Head != "working tree" || p.Compared.HeadCommit != "" {
		t.Fatalf("compared %+v", p.Compared)
	}
	if got := changedNames(p); got != "Fresh,Round,Round2" {
		t.Fatalf("working-tree comparison changed %q\n%s", got, res.Stdout)
	}
	p, res = rvJSON(t, r, "--base", "HEAD~1", "--head", "main")
	if p.Compared.Base != "HEAD~1" || p.Compared.BaseCommit != c1 || p.Compared.Head != "main" || p.Compared.HeadCommit != c2 {
		t.Fatalf("compared %+v", p.Compared)
	}
	if got := changedNames(p); got != "Round" {
		t.Fatalf("two-commit comparison changed %q (uncommitted work must be ignored)\n%s", got, res.Stdout)
	}
	if res.Code != 0 || len(p.Targeted.Tests) != 1 || p.Targeted.Tests[0].Name != "TestTotal" {
		t.Fatalf("exit %d targeted %+v\n%s", res.Code, p.Targeted, res.Stderr)
	}
	text := r.Run("plan", "--base", "HEAD~1", "--head", "main").Stdout
	if !strings.Contains(text, "Compared: HEAD~1 ("+c1+") with main ("+c2+")") {
		t.Fatalf("text:\n%s", text)
	}
}

func TestComparisonIsDirectNotMergeBase(t *testing.T) {
	r, c1, _ := rvRepo(t) // main: c1 -> c2 (Round edited)
	r.Git("checkout", "-q", "-b", "feature", c1)
	r.Write("pricing/pricing.go", strings.Replace(rvPricing, "Other(x int) int { return x }", "Other(x int) int { return 5 }", 1))
	r.Commit("feature")
	// a merge-base comparison would report only Other; the direct one also sees Round differ
	p, _ := rvJSON(t, r, "--base", "main", "--head", "feature")
	if got := changedNames(p); got != "Other,Round" {
		t.Fatalf("changed %q, want Other,Round", got)
	}
}

func TestRevisionErrorsFailClearlyWithoutAPlan(t *testing.T) {
	r, _, _ := rvRepo(t)
	for _, tc := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"--head", "HEAD"}, 2, "--head requires --base"},
		{[]string{"--base", "nope"}, 1, `invalid revision "nope"`},
		{[]string{"--base", "HEAD", "--head", "nope"}, 1, `invalid revision "nope"`},
		{[]string{"--base", ""}, 1, "invalid revision"},
		{[]string{"--base=--output=x"}, 1, "invalid revision"},
		{[]string{"--base", "HEAD", "--head=-x"}, 1, "invalid revision"},
	} {
		before := r.Snapshot()
		res := r.Run(append([]string{"plan"}, tc.args...)...)
		if res.Code != tc.code || res.Stdout != "" || !strings.Contains(res.Stderr, tc.msg) {
			t.Errorf("%v: exit %d stdout %q stderr %q", tc.args, res.Code, res.Stdout, res.Stderr)
		}
		if r.Snapshot() != before {
			t.Errorf("%v changed the repository", tc.args)
		}
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "x")); err == nil {
		t.Error("a revision was taken for an option")
	}
}

// The head side is the commit, never the checkout: here the checkout deleted
// the test and has a broken package, and one package has a type error at head.
func TestHeadSideIsReadFromTheSnapshotNotTheCheckout(t *testing.T) {
	r, c1, _ := rvRepo(t)
	r.Write("broken/b.go", "package broken\n\nfunc B() int { return \"no\" }\n")
	r.Commit("c3 broken package")
	r.Remove("checkout/checkout_test.go")
	r.Write("pricing/pricing.go", "this is not Go")
	tmp := t.TempDir()
	cmd := r.Command([]string{"TMPDIR=" + tmp}, "plan", "--json", "--base", c1, "--head", "main")
	out, _ := cmd.Output()
	var p rvPlan
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatalf("bad JSON: %v\n%s", err, out)
	}
	if len(p.Targeted.Tests) != 1 || p.Targeted.Tests[0].Name != "TestTotal" {
		t.Fatalf("targeted %+v", p.Targeted)
	}
	var sawBroken bool
	for _, g := range p.Gaps {
		sawBroken = sawBroken || g.File == "broken/b.go"
	}
	if !sawBroken {
		t.Fatalf("no gap at broken/b.go: %+v", p.Gaps)
	}
	real, _ := filepath.EvalSymlinks(tmp)
	for _, bad := range []string{tmp, real, "reverberations-"} {
		if strings.Contains(string(out), bad) {
			t.Fatalf("output mentions %q:\n%s", bad, out)
		}
	}
	assertEmptyDir(t, tmp)
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	left, _ := os.ReadDir(dir)
	for _, e := range left {
		t.Errorf("temporary file left behind: %s", e.Name())
	}
}

// Module discovery reads the head commit: go.mod exists there but not in the
// checkout, and the reverse.
func TestModuleDirectoryMayExistOnlyAtHeadOrOnlyInTheCheckout(t *testing.T) {
	r := testrepo.New(t)
	r.Write("sub/go.mod", "module example.com/atbase\n\ngo 1.25\n")
	r.Write("sub/a/a.go", "package a\n\nfunc F() int { return 1 }\n")
	r.Commit("c1")
	r.Write("sub/go.mod", "module example.com/athead\n\ngo 1.25\n")
	r.Write("sub/a/a.go", "package a\n\nfunc F() int { return 2 }\n")
	r.Commit("c2")
	r.Remove("sub/go.mod") // gone from the checkout, present at head
	res := testrepo.RunIn(t, filepath.Join(r.Dir, "sub"), "plan", "--json", "--base", "HEAD~1", "--head", "HEAD")
	var p rvPlan
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil || p.Module != "example.com/athead" {
		t.Fatalf("module %q err %v\n%s\n%s", p.Module, err, res.Stdout, res.Stderr)
	}
	// reverse: the checkout has a go.mod that head lacks
	r2 := testrepo.New(t)
	r2.Write("go.mod", goMod)
	r2.Write("sub/a.go", "package sub\n\nfunc F() int { return 1 }\n")
	r2.Commit("c1")
	r2.Write("sub/a.go", "package sub\n\nfunc F() int { return 2 }\n")
	r2.Commit("c2")
	r2.Write("sub/go.mod", "module example.com/untracked\n\ngo 1.25\n")
	res = testrepo.RunIn(t, filepath.Join(r2.Dir, "sub"), "plan", "--json", "--base", "HEAD~1", "--head", "HEAD")
	p = rvPlan{}
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil || p.Module != "example.com/shop" {
		t.Fatalf("module %q err %v\n%s\n%s", p.Module, err, res.Stdout, res.Stderr)
	}
}

// git archive would drop export-ignore files and expand export-subst; checkout
// would run smudge filters. None of that may touch the analysis.
func TestSnapshotIgnoresGitattributesAndNeverRunsFilters(t *testing.T) {
	r := testrepo.New(t)
	marker := filepath.Join(t.TempDir(), "filter-ran")
	r.Git("config", "filter.x.smudge", "touch "+marker+"; cat")
	r.Git("config", "filter.x.clean", "cat")
	r.Write(".gitattributes", "pricing/skip.go export-ignore\npricing/ver.go export-subst\n*.go filter=x\n")
	r.Write("go.mod", goMod)
	r.Write("pricing/skip.go", "package pricing\n\nfunc Skip() int { return 1 }\n")
	r.Write("pricing/ver.go", "package pricing\n\nconst V = \"$Format:%H$\"\n\nfunc Ver() string { return V }\n")
	r.Commit("c1")
	r.Write("pricing/skip.go", "package pricing\n\nfunc Skip() int { return 2 }\n")
	r.Write("pricing/ver.go", "package pricing\n\nconst V = \"$Format:%H$\"\n\nfunc Ver() string { return V + \"x\" }\n")
	r.Commit("c2")
	p, res := rvJSON(t, r, "--base", "HEAD~1", "--head", "HEAD")
	if got := changedNames(p); got != "Skip,Ver" {
		t.Fatalf("changed %q\n%s", got, res.Stdout)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a smudge filter ran")
	}
}

func TestSubmodulesAndLFSPointersInTheHeadSnapshotAreGaps(t *testing.T) {
	r, c1, _ := rvRepo(t)
	r.Write("assets/big.bin", "version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 12345\n")
	r.Git("add", "-A")
	r.Git("update-index", "--add", "--cacheinfo", "160000,"+c1+",vendored")
	r.Git("commit", "-q", "-m", "c3")
	p, _ := rvJSON(t, r, "--base", "HEAD~1", "--head", "HEAD")
	var lfs, sub bool
	for _, g := range p.Gaps {
		lfs = lfs || g.File == "assets/big.bin" && strings.Contains(g.Reason, "LFS")
		sub = sub || g.File == "vendored" && strings.Contains(g.Reason, "submodule")
	}
	if !lfs || !sub {
		t.Fatalf("lfs %v submodule %v: %+v", lfs, sub, p.Gaps)
	}
}

func TestTemporaryCopiesAreRemovedOnSuccessAndFailure(t *testing.T) {
	r, c1, _ := rvRepo(t)
	r.Write("pricing/pricing.go", strings.Replace(rvPricing, "Other(x int) int { return x }", "Other(x int) int { return 3 }", 1))
	before := r.Snapshot()
	for name, args := range map[string][]string{
		"success":        {"plan", "--base", c1, "--head", "main"},
		"worktree":       {"plan", "--base", c1},
		"invalid":        {"plan", "--base", c1, "--head", "nope"},
		"not a module":   {"plan", "--base", c1, "--head", c1 + "^{tree}"},
		"head no module": {"plan", "--base", c1, "--head", "nomod"},
	} {
		if name == "head no module" { // a commit without go.mod fails after the snapshot exists
			r.Git("checkout", "-q", "--orphan", "nomod")
			r.Git("rm", "-rfq", ".")
			r.Write("README", "x")
			r.Commit("nomod")
			r.Git("checkout", "-q", "main")
			before = r.Snapshot()
		}
		tmp := t.TempDir()
		res, err := r.Command([]string{"TMPDIR=" + tmp}, args...).CombinedOutput()
		_ = err
		if name == "head no module" && !strings.Contains(string(res), "not inside a Go module") {
			t.Errorf("%s: %s", name, res)
		}
		assertEmptyDir(t, tmp)
		if r.Snapshot() != before {
			t.Errorf("%s changed the repository", name)
		}
	}
}

// A fake go blocks the tool after the snapshot and the private index exist;
// the test signals it only once it has seen that, so nothing depends on timing.
func TestTemporaryCopiesAreRemovedOnInterruption(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			r, c1, _ := rvRepo(t)
			bin, tmp := t.TempDir(), t.TempDir()
			mark, stop := filepath.Join(bin, "mark"), filepath.Join(bin, "stop")
			script := "#!/bin/sh\npwd > \"$RV_MARK.tmp\" && mv \"$RV_MARK.tmp\" \"$RV_MARK\"\nwhile [ ! -e \"$RV_STOP\" ]; do sleep 0.05; done\n"
			if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			defer os.WriteFile(stop, nil, 0o644) // lets the orphaned fake go finish
			cmd := r.Command([]string{"TMPDIR=" + tmp, "RV_MARK=" + mark, "RV_STOP=" + stop, "PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}, "plan", "--base", c1, "--head", "main")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(mark); err == nil {
					break
				}
				if time.Now().After(deadline) {
					cmd.Process.Kill()
					t.Fatal("the tool never reached the go command")
				}
			}
			if left, _ := os.ReadDir(tmp); len(left) != 2 {
				t.Fatalf("want a snapshot and a private index in %s, got %v", tmp, left)
			}
			cmd.Process.Signal(sig)
			err := cmd.Wait()
			if cmd.ProcessState.ExitCode() != 128+int(sig) {
				t.Fatalf("exit %d (%v), want %d", cmd.ProcessState.ExitCode(), err, 128+int(sig))
			}
			assertEmptyDir(t, tmp)
		})
	}
}

package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

type delFrame struct {
	Package, Receiver, Name, File, Kind string
	Line                                int
	Base, Removed                       bool
}

type delPlan struct {
	Result  string
	Changed []delFrame `json:"changed_functions"`
	Decls   []struct {
		Kind, Package, Name, File string
		Line                      int
		Removed                   bool
	} `json:"changed_declarations"`
	Affected []struct {
		delFrame
		IsTest bool       `json:"is_test"`
		Path   []delFrame `json:"path"`
	} `json:"affected_functions"`
	Targeted struct {
		Tests []struct {
			delFrame
			Path    []delFrame
			Command string
		}
		Gone   []delFrame
		Reason string
	}
	Broader struct {
		Packages []struct{ Package, Reason string }
	}
	Gaps []struct {
		File, Kind, Reason string
		Line               int
	}
}

// delOf runs the plan as JSON and checks that neither output nor error text
// names an absolute path or a temporary snapshot directory.
func delOf(t *testing.T, r *testrepo.Repo, args ...string) (delPlan, testrepo.Result) {
	t.Helper()
	res := r.Run(append([]string{"plan", "--json"}, args...)...)
	var p delPlan
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil {
		t.Fatalf("bad JSON: %v\n%s\n%s", err, res.Stdout, res.Stderr)
	}
	for _, out := range []string{res.Stdout, res.Stderr} {
		if strings.Contains(out, "reverberations-") || strings.Contains(out, r.Dir) {
			t.Fatalf("output names a temporary or absolute path:\n%s", out)
		}
	}
	return p, res
}

// sameAgain fails unless a second run prints exactly what res printed.
func sameAgain(t *testing.T, r *testrepo.Repo, res testrepo.Result, args ...string) {
	t.Helper()
	if again := r.Run(append([]string{"plan", "--json"}, args...)...); withoutAnalysisTime(again.Stdout) != withoutAnalysisTime(res.Stdout) {
		t.Fatalf("output differs between runs:\n%s\n---\n%s", res.Stdout, again.Stdout)
	}
}

func (p delPlan) changed(name string) *delFrame {
	for i := range p.Changed {
		if p.Changed[i].Name == name {
			return &p.Changed[i]
		}
	}
	return nil
}

// route renders a path as Name>Name, with a * after every frame from the base version.
func route(path []delFrame) string {
	var s []string
	for _, f := range path {
		n := f.Name
		if f.Kind != "" {
			n = f.Kind + ":" + n
		}
		if f.Base {
			n += "*"
		}
		s = append(s, n)
	}
	return strings.Join(s, ">")
}

func (p delPlan) tests() map[string]string {
	out := map[string]string{}
	for _, tt := range p.Targeted.Tests {
		if _, dup := out[tt.Name]; dup {
			out[tt.Name] += " DUPLICATE"
		}
		out[tt.Name] = route(tt.Path)
	}
	return out
}

func (p delPlan) wantTests(t *testing.T, want map[string]string) {
	t.Helper()
	got := p.tests()
	if len(got) != len(want) {
		t.Fatalf("targeted %v, want %v\nreason %q gaps %+v", got, want, p.Targeted.Reason, p.Gaps)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("targeted %v, want %v", got, want)
		}
	}
}

func (p delPlan) noGaps(t *testing.T, res testrepo.Result) {
	t.Helper()
	if res.Code != 0 || len(p.Gaps) != 0 || p.Result != "complete" {
		t.Fatalf("code %d result %s gaps %+v\n%s", res.Code, p.Result, p.Gaps, res.Stdout)
	}
}

const delTestFile = "package a\n\nimport \"testing\"\n\n"

func TestDeletedLineInsideFunctionMakesThatFunctionChanged(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		// solo: a deletion and nothing else.
		"solo/a.go":      "package solo\n\nfunc Total(n int) int {\n\tn *= 2\n\tn += 1\n\treturn n\n}\n\nfunc Pay(n int) int { return Total(n) }\n\nfunc Other(n int) int { return n }\n",
		"solo/a_test.go": "package solo\n\nimport \"testing\"\n\nfunc TestSoloPay(t *testing.T) { Pay(1) }\n\nfunc TestSoloOther(t *testing.T) { Other(1) }\n",
		// pair: a deletion and an edit of an unrelated function in the same file.
		"pair/a.go":      "package pair\n\nfunc Total(n int) int {\n\tn *= 2\n\tn += 1\n\treturn n\n}\n\nfunc Other(n int) int { return n }\n\nfunc Pay(n int) int { return Total(n) }\n\nfunc Same(n int) int { return Other(n) }\n\nfunc Quiet() int { return 0 }\n",
		"pair/a_test.go": "package pair\n\nimport \"testing\"\n\nfunc TestPairPay(t *testing.T) { Pay(1) }\n\nfunc TestPairSame(t *testing.T) { Same(1) }\n\nfunc TestPairQuiet(t *testing.T) { Quiet() }\n",
	})
	r.Commit("init")
	edit(t, r, "solo/a.go", "\tn += 1\n", "")
	edit(t, r, "pair/a.go", "\tn += 1\n", "")
	edit(t, r, "pair/a.go", "func Other(n int) int { return n }", "func Other(n int) int { return n + 1 }")
	p, res := delOf(t, r)
	p.noGaps(t, res)
	var solo *delFrame
	for i, f := range p.Changed {
		if f.File == "solo/a.go" {
			solo = &p.Changed[i]
		}
	}
	if solo == nil || solo.Name != "Total" || solo.Removed || solo.Line != 3 || len(p.Changed) != 3 {
		t.Fatalf("a deleted line must make Total changed, at its head line: %+v", p.Changed)
	}
	p.wantTests(t, map[string]string{
		"TestSoloPay": "TestSoloPay>Pay>Total",
		"TestPairPay": "TestPairPay>Pay>Total", "TestPairSame": "TestPairSame>Same>Other",
	})
	if !strings.Contains(r.Run("plan").Stdout, "example.com/shop/solo.Total  solo/a.go:3") {
		t.Fatalf("text lacks the changed function:\n%s", r.Run("plan").Stdout)
	}
}

// Removing a method, or a field, that an embedded type also provides keeps every
// caller compiling and unchanged, yet their behaviour differs: only the base
// version still has the call path.
func TestRemovedMethodAndFieldAreTracedInTheBaseVersion(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		"m/m.go":      "package m\n\ntype Base struct{}\n\nfunc (Base) Name() string { return \"base\" }\n\ntype T struct{ Base }\n\nfunc (T) Name() string { return \"t\" }\n\ntype Namer interface{ Name() string }\n\nfunc Describe(n Namer) string { return n.Name() }\n\nfunc Unrelated() int { return 1 }\n",
		"m/m_test.go": "package m\n\nimport \"testing\"\n\nfunc TestMethod(t *testing.T) { Describe(T{}) }\n\nfunc TestUnrelatedM(t *testing.T) { Unrelated() }\n",
		"f/f.go":      "package f\n\ntype Base struct{ Name string }\n\ntype T struct {\n\tBase\n\tName string\n}\n\nfunc Describe(t T) string { return t.Name }\n\nfunc Unrelated() int { return 1 }\n",
		"f/f_test.go": "package f\n\nimport \"testing\"\n\nfunc TestField(t *testing.T) { Describe(T{}) }\n\nfunc TestUnrelatedF(t *testing.T) { Unrelated() }\n",
	})
	r.Commit("init")
	edit(t, r, "m/m.go", "func (T) Name() string { return \"t\" }\n\n", "")
	edit(t, r, "f/f.go", "\tName string\n}\n\nfunc Describe", "}\n\nfunc Describe")
	p, res := delOf(t, r)
	p.noGaps(t, res)
	sameAgain(t, r, res)
	if f := p.changed("Name"); f == nil || !f.Removed || f.Receiver != "T" || f.File != "m/m.go" || f.Line != 9 || len(p.Changed) != 1 {
		t.Fatalf("the removed method must be named, at its base line: %+v", p.Changed)
	}
	if len(p.Decls) != 1 || !p.Decls[0].Removed || p.Decls[0].Kind != "field" || p.Decls[0].Name != "T.Name" || p.Decls[0].Line != 7 {
		t.Fatalf("%+v", p.Decls)
	}
	p.wantTests(t, map[string]string{"TestMethod": "TestMethod*>Describe*>Name*", "TestField": "TestField*>Describe*>field:T.Name*"})
	for _, tt := range p.Targeted.Tests {
		if tt.Name != "TestMethod" {
			continue
		}
		if tt.File != "m/m_test.go" || tt.Command != "go test ./m -run '^(TestMethod)$'" || tt.Path[2].File != "m/m.go" || tt.Path[2].Line != 9 || tt.Path[2].Receiver != "T" {
			t.Fatalf("%+v", tt)
		}
		// The command runs the test that now exercises the promoted method.
		if out, err := sh(t, r.Dir, tt.Command+" -v"); err != nil || !strings.Contains(out, "--- PASS: TestMethod") {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	// The same plan in text: the path says it is from the base version, and which function was removed.
	text := r.Run("plan").Stdout
	for _, want := range []string{"(removed; file and line are in the base version)", "-> example.com/shop/m.Describe  m/m.go:13 (base version)", "-> example.com/shop/m.(T).Name  m/m.go:9 (base version)"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text lacks %q:\n%s", want, text)
		}
	}
}

func TestRemovedDeclarationsAreNamedWithTheirBaseLines(t *testing.T) {
	t.Parallel()
	src := "package a\n\nconst Old = 1\n\ntype T struct {\n\tA int\n\tB int\n}\n\nvar V = 1\n\ntype Gone struct{}\n"
	r := shopWith(t, map[string]string{"a/a.go": src, "a/a_test.go": delTestFile + "func TestA(t *testing.T) {}\n"})
	r.Commit("init")
	r.Write("a/a.go", "package a\n\ntype T struct {\n\tA int\n}\n")
	p, res := delOf(t, r)
	p.noGaps(t, res)
	got := map[string]int{}
	for _, d := range p.Decls {
		if !d.Removed || d.File != "a/a.go" {
			t.Fatalf("%+v", d)
		}
		got[d.Kind+" "+d.Name] = d.Line
	}
	want := map[string]int{"const Old": 3, "field T.B": 7, "var V": 10, "type Gone": 12}
	if len(got) != len(want) {
		t.Fatalf("%v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%v, want %v", got, want)
		}
	}
	// Nothing refers to them: their package is still named, never an empty plan.
	if len(p.Broader.Packages) != 1 || !strings.Contains(p.Broader.Packages[0].Reason, "removed") || p.Targeted.Reason == "" {
		t.Fatalf("%+v reason %q", p.Broader.Packages, p.Targeted.Reason)
	}
}

func TestTestsThatNoLongerRunAtHeadAreNotRecommendedAndThePlanSaysSo(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		// The test is deleted with the constant it used.
		"gone/a.go":      "package gone\n\nconst Rate = 2\n\nfunc Keep() int { return 1 }\n",
		"gone/a_test.go": "package gone\n\nimport \"testing\"\n\nfunc TestRate(t *testing.T) { _ = Rate }\n\nfunc TestKeep(t *testing.T) { Keep() }\n",
		// The test is still in the tree, but the go command does not build its file at head.
		"hidden/a.go":        "package hidden\n\nfunc Old() int { return 1 }\n\nfunc Keep() int { return 2 }\n",
		"hidden/a_test.go":   "package hidden\n\nimport \"testing\"\n\nfunc TestKeepH(t *testing.T) { Keep() }\n",
		"hidden/old_test.go": "package hidden\n\nimport \"testing\"\n\nfunc TestOldH(t *testing.T) { Old() }\n",
	})
	r.Commit("init")
	r.Write("gone/a.go", "package gone\n\nfunc Keep() int { return 1 }\n")
	r.Write("gone/a_test.go", "package gone\n\nimport \"testing\"\n\nfunc TestKeep(t *testing.T) { Keep() }\n")
	r.Write("hidden/a.go", "package hidden\n\nfunc Keep() int { return 2 }\n")
	r.Write("hidden/old_test.go", "//go:build ignore\n\npackage hidden\n\nimport \"testing\"\n\nfunc TestOldH(t *testing.T) { Keep() }\n")
	p, res := delOf(t, r)
	if res.Code != 3 || len(p.Targeted.Tests) != 0 || strings.Contains(r.Run("plan").Stdout, "-run") {
		t.Fatalf("no test remains to run: code %d %+v", res.Code, p.Targeted)
	}
	if len(p.Targeted.Gone) != 2 || p.Targeted.Gone[0].Name != "TestRate" || p.Targeted.Gone[1].Name != "TestOldH" || !p.Targeted.Gone[0].Base || p.Targeted.Gone[0].File != "gone/a_test.go" || p.Targeted.Gone[0].Line != 5 {
		t.Fatalf("%+v", p.Targeted.Gone)
	}
	if !strings.Contains(p.Targeted.Reason, "no longer exist") || !strings.Contains(p.Targeted.Reason, "TestRate") || !strings.Contains(p.Targeted.Reason, "TestOldH") {
		t.Fatalf("reason %q", p.Targeted.Reason)
	}
	if text := r.Run("plan").Stdout; !strings.Contains(text, "TestRate") || !strings.Contains(text, "not recommended") {
		t.Fatalf("text:\n%s", text)
	}
	excluded := false
	for _, g := range p.Gaps {
		excluded = excluded || g.File == "hidden/old_test.go" && g.Kind == "build_excluded"
	}
	if !excluded || len(p.Gaps) != 1 {
		t.Fatalf("%+v", p.Gaps)
	}
}

// Each scenario has its own package, so one run checks them all.
func TestDeletedRenamedAndMovedCodeIsTracedWithoutGaps(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		// A deleted file: Pay stops calling Legacy.
		"legacy/a.go":      "package legacy\n\nfunc Pay() int { return Legacy() }\n\nfunc Idle() int { return 0 }\n",
		"legacy/legacy.go": "package legacy\n\nfunc Legacy() int { return 1 }\n",
		"legacy/a_test.go": "package legacy\n\nimport \"testing\"\n\nfunc TestLegacyPay(t *testing.T) { Pay() }\n\nfunc TestLegacyIdle(t *testing.T) { Idle() }\n",
		// A deleted package: app stops importing it.
		"old/old.go":      "package old\n\nfunc Fn() int { return 1 }\n",
		"old/old_test.go": "package old\n\nimport \"testing\"\n\nfunc TestOld(t *testing.T) { Fn() }\n",
		"app/app.go":      "package app\n\nimport \"example.com/shop/old\"\n\nfunc Run() int { return old.Fn() }\n",
		"app/app_test.go": "package app\n\nimport \"testing\"\n\nfunc TestRun(t *testing.T) { Run() }\n",
		// A renamed file keeps its functions.
		"ren/old.go":    "package ren\n\nfunc Total() int { return 1 }\n",
		"ren/x_test.go": "package ren\n\nimport \"testing\"\n\nfunc TestRenTotal(t *testing.T) { Total() }\n",
		// A renamed function: the old name is a removal, the new name a change.
		"fn/fn.go":      "package fn\n\nfunc Price() int { return 1 }\n\nfunc Pay() int { return Price() }\n",
		"fn/fn_test.go": "package fn\n\nimport \"testing\"\n\nfunc TestFnPay(t *testing.T) { Pay() }\n",
		// Declarations that move to another file of their package.
		"mv/a.go":      "package mv\n\nconst Rate = 2\n\nfunc Total(n int) int { return n * Rate }\n\nfunc Idle() int { return 0 }\n",
		"mv/a_test.go": "package mv\n\nimport \"testing\"\n\nfunc TestMvTotal(t *testing.T) { Total(1) }\n\nfunc TestMvIdle(t *testing.T) { Idle() }\n",
		// A test reached in both versions: through Pay at base, and Pay changed at head.
		"both/a.go":      "package both\n\nfunc Old() int { return 1 }\n\nfunc Pay() int { return Old() + 1 }\n",
		"both/a_test.go": "package both\n\nimport \"testing\"\n\nfunc TestBothPay(t *testing.T) { Pay() }\n",
	})
	r.Commit("init")
	r.Write("legacy/a.go", "package legacy\n\nfunc Pay() int { return 7 }\n\nfunc Idle() int { return 0 }\n")
	r.Remove("legacy/legacy.go")
	r.Write("app/app.go", "package app\n\nfunc Run() int { return 1 }\n")
	r.Remove("old/old.go")
	r.Remove("old/old_test.go")
	r.Remove("ren/old.go")
	r.Write("ren/new.go", "package ren\n\nfunc Total() int { return 1 }\n")
	r.Write("fn/fn.go", "package fn\n\nfunc Cost() int { return 1 }\n\nfunc Pay() int { return Cost() }\n")
	r.Write("mv/a.go", "package mv\n\nfunc Idle() int { return 0 }\n")
	r.Write("mv/b.go", "package mv\n\nconst Rate = 2\n\nfunc Total(n int) int { return n * Rate }\n")
	r.Write("both/a.go", "package both\n\nfunc Pay() int { return 2 }\n")
	p, res := delOf(t, r)
	p.noGaps(t, res)
	removed := map[string]delFrame{}
	for _, f := range p.Changed {
		if f.Removed {
			removed[f.Name] = f
		}
	}
	for name, want := range map[string]struct {
		file string
		line int
	}{"Legacy": {"legacy/legacy.go", 3}, "Fn": {"old/old.go", 3}, "TestOld": {"old/old_test.go", 5}, "Price": {"fn/fn.go", 3}, "Old": {"both/a.go", 3}} {
		if got := removed[name]; got.File != want.file || got.Line != want.line {
			t.Fatalf("%s: %+v, want %+v\n%+v", name, got, want, p.Changed)
		}
	}
	if len(removed) != 5 {
		t.Fatalf("a moved or renamed file must not remove anything else: %+v", removed)
	}
	for _, name := range []string{"Total", "Cost", "Pay"} {
		if f := p.changed(name); f == nil || f.Removed {
			t.Fatalf("%s must be changed at head: %+v", name, p.Changed)
		}
	}
	for _, d := range p.Decls {
		if d.Removed {
			t.Fatalf("a declaration that moved files is not removed: %+v", p.Decls)
		}
	}
	p.wantTests(t, map[string]string{
		"TestLegacyPay": "TestLegacyPay>Pay", "TestRun": "TestRun>Run", "TestRenTotal": "TestRenTotal>Total",
		"TestFnPay": "TestFnPay>Pay", "TestMvTotal": "TestMvTotal>Total",
		"TestBothPay": "TestBothPay>Pay", // once, by its head path
	})
	if out := r.Run("plan").Stdout; strings.Contains(out, "go test ./old") {
		t.Fatalf("the deleted package must not be recommended:\n%s", out)
	}
	for _, b := range p.Broader.Packages {
		if strings.HasSuffix(b.Package, "/old") {
			t.Fatalf("%+v", p.Broader.Packages)
		}
	}
	if len(p.Targeted.Gone) != 1 || p.Targeted.Gone[0].Name != "TestOld" || !p.Targeted.Gone[0].Base {
		t.Fatalf("%+v", p.Targeted.Gone)
	}
}

func TestRemovingAnExamplesOutputCommentLeavesItCompileOnly(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		"lib/lib.go":      "package lib\n\nfunc Core() int { return 2 }\n",
		"lib/lib_test.go": "package lib\n\nimport \"fmt\"\n\nfunc ExampleCore() {\n\tfmt.Println(Core())\n\t// Output: 2\n}\n",
	})
	r.Commit("init")
	edit(t, r, "lib/lib_test.go", "\t// Output: 2\n", "")
	p, res := delOf(t, r)
	if res.Code != 3 || len(p.Targeted.Tests) != 0 || p.Targeted.Reason == "" || len(p.Gaps) != 1 || p.Gaps[0].Kind != "compile_only" || p.Gaps[0].File != "lib/lib_test.go" {
		t.Fatalf("code %d %+v %+v", res.Code, p.Targeted, p.Gaps)
	}
	if f := p.changed("ExampleCore"); f == nil || f.Removed {
		t.Fatalf("%+v", p.Changed)
	}
}

func TestBaseVersionThatDoesNotTypeCheckIsAGapAndHeadResultsRemain(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		"a/a.go":      "package a\n\nfunc Old() int { return 1 }\n\nfunc Pay() int { return Old() }\n",
		"a/a_test.go": delTestFile + "func TestPay(t *testing.T) { Pay() }\n",
		"b/b.go":      "package b\n\nfunc B() int { return undefinedAtBase }\n",
	})
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nfunc Pay() int { return 3 }\n")
	r.Write("b/b.go", "package b\n\nfunc B() int { return 1 }\n")
	p, res := delOf(t, r)
	if res.Code != 3 {
		t.Fatalf("code %d\n%s", res.Code, res.Stdout)
	}
	p.wantTests(t, map[string]string{"TestPay": "TestPay>Pay"}) // the head side still works
	var base int
	for _, g := range p.Gaps {
		if strings.Contains(g.Reason, "base version") && strings.Contains(g.Reason, "undefinedAtBase") && g.File == "b/b.go" && g.Line == 3 {
			base++
		}
	}
	for _, g := range p.Gaps {
		if !strings.HasPrefix(g.Reason, "base version: ") {
			t.Fatalf("every gap is about the base version: %+v", p.Gaps)
		}
	}
	if base != 1 {
		t.Fatalf("want one base-version gap at b/b.go:3: %+v", p.Gaps)
	}
	if f := p.changed("Old"); f == nil || !f.Removed {
		t.Fatalf("%+v", p.Changed)
	}
	// Nothing was removed: the base version is not even loaded, so it cannot add a gap.
	r.Git("checkout", "--", ".")
	r.Write("a/a.go", "package a\n\nfunc Old() int { return 1 }\n\nfunc Pay() int { return Old() + 1 }\n")
	r.Write("b/b.go", "package b\n\nfunc B() int { return 1 }\n")
	if p, res = delOf(t, r); res.Code != 0 || len(p.Gaps) != 0 {
		t.Fatalf("code %d gaps %+v", res.Code, p.Gaps)
	}
}

func TestRemovalBetweenTwoCommitsTracesTheBaseCommit(t *testing.T) {
	t.Parallel()
	r := shopWith(t, map[string]string{
		"a/a.go":      "package a\n\ntype Base struct{}\n\nfunc (Base) Name() string { return \"base\" }\n\ntype T struct{ Base }\n\nfunc (T) Name() string { return \"t\" }\n\ntype Namer interface{ Name() string }\n\nfunc Describe(n Namer) string { return n.Name() }\n",
		"a/a_test.go": delTestFile + "func TestDescribe(t *testing.T) { Describe(T{}) }\n",
	})
	r.Commit("c1")
	c1 := strings.TrimSpace(r.Git("rev-parse", "HEAD"))
	edit(t, r, "a/a.go", "func (T) Name() string { return \"t\" }\n\n", "")
	r.Commit("c2")
	// The checkout is changed after c2: neither side may read it.
	r.Write("a/a.go", "package a\n")
	p, res := delOf(t, r, "--base", c1, "--head", "HEAD")
	p.noGaps(t, res)
	p.wantTests(t, map[string]string{"TestDescribe": "TestDescribe*>Describe*>Name*"})
	if f := p.changed("Name"); f == nil || !f.Removed || f.File != "a/a.go" {
		t.Fatalf("%+v", p.Changed)
	}
}

func TestDeletedFilesAreMappedAgainstTheBaseTree(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n")
	r.Write("a/x_windows.go", "package a\n\nfunc W() {}\n")
	r.Write("sub/go.mod", "module example.com/other\n\ngo 1.25\n")
	r.Write("sub/x.go", "package sub\n\nfunc X() {}\n")
	r.Commit("init")
	r.Remove("a/x_windows.go")
	r.Remove("sub/go.mod")
	r.Remove("sub/x.go")
	p, res := delOf(t, r)
	kinds := map[string]string{}
	for _, g := range p.Gaps {
		kinds[g.File] = g.Kind
	}
	if res.Code != 3 || kinds["a/x_windows.go"] != "build_excluded" || kinds["sub/x.go"] != "other_module" || p.changed("W") != nil || p.changed("X") != nil {
		t.Fatalf("code %d %+v changed %+v", res.Code, p.Gaps, p.Changed)
	}
}

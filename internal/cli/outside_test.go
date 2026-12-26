package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

type fullPlan struct {
	Gaps []struct {
		File, Kind, Reason string
		Line               int
	} `json:"gaps"`
	Notes []struct {
		File, Kind, Reason string
		Line               int
	} `json:"notes"`
	Recommendations []struct {
		Kind    string
		Reason  string
		Command string
		RunFrom string `json:"run_from"`
		Argv    []string
		Files   []string
	} `json:"recommendations"`
}

func full(t *testing.T, r *testrepo.Repo) (fullPlan, testrepo.Result) {
	t.Helper()
	res := r.Run("plan", "--json")
	var p fullPlan
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil {
		t.Fatalf("bad JSON: %v\n%s\n%s", err, res.Stdout, res.Stderr)
	}
	return p, res
}

// gapFor returns the kind and reason of the gap on file, failing if there is none.
func gapFor(t *testing.T, p fullPlan, file string) (kind, reason string) {
	t.Helper()
	for _, g := range p.Gaps {
		if g.File == file {
			return g.Kind, g.Reason
		}
	}
	t.Fatalf("no gap for %s in %+v", file, p.Gaps)
	return
}

func TestModuleFileChangesRecommendFullSuiteWithExactCommand(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("svc/go.mod", goMod)
	r.Write("svc/a/a.go", "package a\n")
	r.Write("svc/vendor/modules.txt", "# x\n")
	r.Write("go.work", "go 1.25\n\nuse ./svc\n")
	r.Commit("init")
	r.Write("svc/go.mod", goMod+"// changed\n")
	r.Write("go.work", "go 1.25\n\nuse ./svc\n// changed\n")
	for _, f := range []string{"svc/go.sum", "svc/vendor/modules.txt", "go.work.sum"} {
		r.Write(f, "changed\n")
	}
	p, res := fullFrom(t, r, "svc")
	if res.Code != 3 || len(p.Recommendations) != 1 {
		t.Fatalf("code %d recs %+v", res.Code, p.Recommendations)
	}
	rec := p.Recommendations[0]
	if rec.Kind != "full_suite" || rec.Command != "go test ./..." || strings.Join(rec.Argv, " ") != "go test ./..." || rec.RunFrom != "svc" {
		t.Fatalf("recommendation %+v", rec)
	}
	if strings.Join(rec.Files, ",") != "go.work,go.work.sum,svc/go.mod,svc/go.sum,svc/vendor/modules.txt" {
		t.Fatalf("files %v", rec.Files)
	}
	for _, f := range rec.Files {
		if k, _ := gapFor(t, p, f); k != "module_file" {
			t.Errorf("%s kind %q", f, k)
		}
	}
	if out := r.RunSub("svc", "plan").Stdout; !strings.Contains(out, "run `go test ./...` from directory svc") {
		t.Fatalf("text lacks recommendation:\n%s", out)
	}
}

func TestNoRecommendationsWithoutModuleFileChanges(t *testing.T) {
	t.Parallel()
	r := shop(t)
	r.Write("pricing/pricing.go", strings.Replace(pricing, "{ return x }\n\nfunc (c", "{ return x + 1 }\n\nfunc (c", 1))
	res := r.Run("plan", "--json")
	if !strings.Contains(res.Stdout, `"recommendations": []`) {
		t.Fatalf("want empty recommendations array:\n%s", res.Stdout)
	}
}

func TestNonGoFilesTestDataAndEmbeddedFilesAreDistinctGaps(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("web/web.go", "package web\n\nimport _ \"embed\"\n\n//go:embed static\nvar Static string\n")
	r.Write("web/static/a.txt", "a\n")
	r.Write("web/note.txt", "n\n")
	r.Write("web/testdata/case.json", "{}\n")
	r.Write("web/testdata/helper.go", "package helper\n")
	r.Write("README.md", "hi\n")
	r.Commit("init")
	for _, f := range []string{"web/static/a.txt", "web/static/new.txt", "web/note.txt", "web/testdata/case.json", "web/testdata/helper.go", "README.md"} {
		r.Write(f, "changed\n")
	}
	p, res := full(t, r)
	if res.Code != 3 {
		t.Fatalf("code %d", res.Code)
	}
	want := map[string][2]string{
		"web/static/a.txt":       {"embedded_file", "example.com/shop/web"},
		"web/static/new.txt":     {"embedded_file", "example.com/shop/web"},
		"web/note.txt":           {"non_go_file", "not a Go file"},
		"README.md":              {"non_go_file", "not a Go file"},
		"web/testdata/case.json": {"test_data", "./web"},
		"web/testdata/helper.go": {"test_data", "./web"},
	}
	for f, w := range want {
		k, reason := gapFor(t, p, f)
		if k != w[0] || !strings.Contains(reason, w[1]) {
			t.Errorf("%s: kind %q reason %q, want %v", f, k, reason, w)
		}
	}
}

func TestBuildConfigFromGoEnvDecidesExclusions(t *testing.T) {
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n")
	r.Write("a/x_windows.go", "package a\n\nfunc W() {}\n")
	r.Write("a/x_linux.go", "package a\n\nfunc L() {}\n")
	r.Write("a/tagged.go", "//go:build special\n\npackage a\n\nfunc T() {}\n")
	r.Write("a/cgo.go", "package a\n\n// int one;\nimport \"C\"\n\nfunc C1() {}\n")
	r.Commit("init")
	for _, f := range []string{"a/x_windows.go", "a/x_linux.go", "a/tagged.go", "a/cgo.go"} {
		r.Write(f, strings.Replace(readFile(t, r, f), "{}", "{ println() }", 1))
	}
	// `go env -w` stores settings in the GOENV file; GOOS and CGO_ENABLED come from the environment.
	envFile := filepath.Join(t.TempDir(), "goenv")
	t.Setenv("GOENV", envFile)
	t.Setenv("GOOS", "windows")
	t.Setenv("CGO_ENABLED", "0")
	p, _ := full(t, r)
	for f, frag := range map[string]string{
		"a/x_linux.go": "GOOS-specific: builds only for android,linux; the active GOOS is windows",
		"a/tagged.go":  "go:build special",
		"a/cgo.go":     "requires cgo; CGO_ENABLED=0 (the file imports \"C\")",
	} {
		if k, reason := gapFor(t, p, f); k != "build_excluded" || !strings.Contains(reason, frag) {
			t.Errorf("%s: kind %q reason %q lacks %q", f, k, reason, frag)
		}
	}
	for _, g := range p.Gaps {
		if g.File == "a/x_windows.go" {
			t.Errorf("windows file excluded though GOOS=windows: %+v", g)
		}
	}
	// Now enable the tag through GOFLAGS stored in the go env file, and cgo.
	if err := os.WriteFile(envFile, []byte("GOFLAGS=-tags=special\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CGO_ENABLED", "1")
	p, _ = full(t, r)
	for _, g := range p.Gaps {
		// GOOS is still windows, so cgo may fail to load; that is a load gap, not an exclusion.
		if g.Kind == "build_excluded" && (g.File == "a/tagged.go" || g.File == "a/cgo.go") {
			t.Errorf("should be analysed under the active configuration: %+v", g)
		}
	}
	if k, reason := gapFor(t, p, "a/x_linux.go"); k != "build_excluded" || !strings.Contains(reason, "GOOS") {
		t.Errorf("linux file: %q %q", k, reason)
	}
}

func readFile(t *testing.T, r *testrepo.Repo, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.Dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestOtherModulesAreNamedAndNeverAnalyzed(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("svc/go.mod", goMod)
	r.Write("svc/inner/go.mod", "module example.com/inner\n\ngo 1.25\n")
	r.Write("svc/inner/i.go", "package inner\n")
	r.Write("tools/go.mod", "module example.com/tools\n\ngo 1.25\n")
	r.Write("tools/t.go", "package tools\n")
	r.Write("loose.txt", "x\n")
	r.Commit("init")
	r.Write("svc/inner/i.go", "package inner\n\nfunc I() {}\n")
	r.Write("tools/t.go", "package tools\n\nfunc T() {}\n")
	r.Write("loose.txt", "y\n")
	p, res := fullFrom(t, r, "svc")
	if res.Code != 3 {
		t.Fatalf("code %d", res.Code)
	}
	for f, frag := range map[string]string{
		"svc/inner/i.go": "nested module example.com/inner (svc/inner), which was not analyzed",
		"tools/t.go":     "module example.com/tools (tools), which was not analyzed",
		"loose.txt":      "outside the analyzed module",
	} {
		if k, reason := gapFor(t, p, f); k != "other_module" && f != "loose.txt" || !strings.Contains(reason, frag) {
			t.Errorf("%s: kind %q reason %q lacks %q", f, k, reason, frag)
		}
	}
}

func fullFrom(t *testing.T, r *testrepo.Repo, sub string) (fullPlan, testrepo.Result) {
	t.Helper()
	res := r.RunSub(sub, "plan", "--json")
	var p fullPlan
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil {
		t.Fatalf("bad JSON: %v\n%s\n%s", err, res.Stdout, res.Stderr)
	}
	return p, res
}

func TestCommentsThatCannotChangeBehaviourAreNotGaps(t *testing.T) {
	t.Parallel()
	const src = "// Copyright 2020\n\npackage a\n\n// Section.\n\nfunc F() int { return 1 }\n\n// trailing note\n"
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", src)
	r.Commit("init")
	r.Write("a/a.go", strings.NewReplacer("2020", "2024", "Section.", "Other section.\n/* more\ntext */", "trailing note", "changed note").Replace(src))
	p, res := full(t, r)
	if res.Code != 0 || len(p.Gaps) != 0 {
		t.Fatalf("comment-only edit: code %d gaps %+v\n%s", res.Code, p.Gaps, res.Stdout)
	}
	// A trailing comment shares its line with code, so the code line changed.
	r.Write("a/a.go", "// Copyright 2020\n\npackage a\n\nvar V = 1 // note\n")
	r.Commit("var")
	r.Write("a/a.go", "// Copyright 2020\n\npackage a\n\nvar V = 2 // note\n")
	if _, res = full(t, r); res.Code != 0 || !strings.Contains(res.Stdout, `"name": "V"`) {
		t.Fatalf("code change with trailing comment must name the variable: code %d\n%s", res.Code, res.Stdout)
	}
}

func TestDirectivesStillMakeAGap(t *testing.T) {
	cases := map[string][2]string{
		"build":     {"//go:build linux\n\npackage a\n", "//go:build darwin\n\npackage a\n"},
		"plusbuild": {"// +build linux\n\npackage a\n", "// +build darwin\n\npackage a\n"},
		"generate":  {"package a\n\n//go:generate echo a\n", "package a\n\n//go:generate echo b\n"},
		"linkname":  {"package a\n\nimport _ \"unsafe\"\n\n//go:linkname f runtime.a\nfunc f()\n", "package a\n\nimport _ \"unsafe\"\n\n//go:linkname f runtime.b\nfunc f()\n"},
		"line":      {"package a\n\n//line a.go:1\nvar V = 1\n", "package a\n\n//line b.go:1\nvar V = 1\n"},
		"export":    {"package a\n\nimport \"C\"\n\n//export F\nfunc F() {}\n", "package a\n\nimport \"C\"\n\n//export G\nfunc F() {}\n"},
		"embed":     {"package a\n\nimport _ \"embed\"\n\n//go:embed a.txt\nvar S string\n", "package a\n\nimport _ \"embed\"\n\n//go:embed b.txt\nvar S string\n"},
		"preamble":  {"package a\n\n// #define X 1\nimport \"C\"\n", "package a\n\n// #define X 2\nimport \"C\"\n"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CGO_ENABLED", "1")
			t.Setenv("GOOS", "linux")
			r := testrepo.New(t)
			r.Write("go.mod", goMod)
			r.Write("a/a.go", c[0])
			r.Commit("init")
			r.Write("a/a.go", c[1])
			p, res := full(t, r)
			if res.Code != 3 || len(p.Gaps) == 0 {
				t.Fatalf("directive change hidden: code %d gaps %+v", res.Code, p.Gaps)
			}
		})
	}
}

func TestLineDirectivesDoNotMoveChanges(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	src := "package a\n\n//line gram.y:900\n\n// note\nfunc F() int { return 1 }\n"
	r.Write("a/a.go", src)
	r.Commit("init")
	r.Write("a/a.go", strings.Replace(src, "return 1", "return 2", 1))
	p := assertSamePlan(t, r)
	if got := strings.Join(names(p), ","); got != "example.com/shop/a.F" || p.Functions[0].Line != 6 || len(p.Gaps) != 0 {
		t.Fatalf("%+v", p)
	}
}

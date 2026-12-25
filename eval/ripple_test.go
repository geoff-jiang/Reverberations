package main

import (
	"reflect"
	"testing"
)

// ripple's own output, hand-written: warnings, then the document.
const rippleDoc = `warning: m/broken: could not load
{
  "changed_files": [
    {"path": "/w/a/a.go", "symbols": ["Foo", "Bar"], "source": "git diff"},
    {"path": "/w/a/b.go", "symbols": ["Foo"], "source": "git diff"}
  ],
  "affected_packages": [
    {"import_path": "m/a", "tests": ["TestFoo", "TestQux$1"], "run_filter": "TestFoo|TestQux$1"},
    {"import_path": "m", "run_filter": ""},
    {"import_path": "m/integration", "skipped": "integration"},
    {"import_path": "other.com/x", "tests": ["TestFoo"], "run_filter": "TestFoo"},
    {"import_path": "m/b", "tests": ["TestZ$1"], "run_filter": "TestZ$1"},
    {"import_path": "m/c", "tests": ["Test("], "run_filter": "Test("}
  ]
}
`

func TestParseRipple(t *testing.T) {
	out, warns, err := ParseRipple([]byte(rippleDoc))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"warning: m/broken: could not load"}; !reflect.DeepEqual(warns, want) {
		t.Errorf("warnings = %q, want %q", warns, want)
	}
	if len(out.AffectedPackages) != 6 || out.AffectedPackages[0].RunFilter != "TestFoo|TestQux$1" || out.AffectedPackages[2].Skipped != "integration" {
		t.Errorf("packages = %+v", out.AffectedPackages)
	}
	// a document alone, and an empty one
	if _, w, err := ParseRipple([]byte("{\n  \"changed_files\": null\n}\n")); err != nil || len(w) != 0 {
		t.Errorf("plain document: %v %v", w, err)
	}
	for _, bad := range []string{"", "warning: x\n", "{\n not json\n}\n"} {
		if _, _, err := ParseRipple([]byte(bad)); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

// What the commands run under `go test -run`: the filter is an unanchored regexp.
func TestRippleSelectFollowsGoTestRules(t *testing.T) {
	universe := []Test{
		tt("a", "TestFoo"), tt("a", "TestFooBar"), tt("a", "TestBaz"), tt("a", "ExampleFoo"), tt("a", "TestQux"),
		tt(".", "TestRoot1"), tt(".", "TestRoot2"),
		tt("integration", "TestI"), tt("b", "TestZ"), tt("c", "TestC"),
	}
	out, _, err := ParseRipple([]byte(rippleDoc))
	if err != nil {
		t.Fatal(err)
	}
	sel, info := RippleSelect(out, universe, "m")
	want := map[Test]bool{
		tt("a", "TestFoo"): true, tt("a", "TestFooBar"): true, // "TestFoo" is not anchored
		tt(".", "TestRoot1"): true, tt(".", "TestRoot2"): true, // no filter: the whole package
		// not TestBaz, not ExampleFoo (the name TestFoo is not in it), not TestQux ("TestQux$1" needs a "1" after the end),
		// not integration (skipped), not b ("TestZ$1" matches nothing), not c (invalid regexp: go test stops)
	}
	if !reflect.DeepEqual(sel, want) {
		t.Errorf("selected %v, want %v", sortedTests(sel), sortedTests(want))
	}
	wantInfo := RippleInfo{
		Symbols: []string{"Foo", "Bar"}, SymbolSource: []string{"git diff", "git diff"},
		Packages: 4, Whole: 1, Filtered: 3, Skipped: 1, // other.com/x is not in the module and is not counted
		Names: 3, NamesNoMatch: 2, NoMatchSamples: []string{"a::TestQux$1", "b::TestZ$1"}, BadFilters: 1, Selected: 4, // c: invalid filter, its names are not looked at
	}
	if !reflect.DeepEqual(info, wantInfo) {
		t.Errorf("info = %+v\nwant %+v", info, wantInfo)
	}
}

func TestRippleSelectSubstringMatchesAcrossNames(t *testing.T) {
	// "TestA|TestB" runs everything whose name contains either: also a name that only
	// contains it in the middle
	universe := []Test{tt(".", "TestA"), tt(".", "BigTestAThing"), tt(".", "TestC")}
	out := RippleOutput{}
	out.AffectedPackages = append(out.AffectedPackages, struct {
		ImportPath string   `json:"import_path"`
		Tests      []string `json:"tests"`
		RunFilter  string   `json:"run_filter"`
		Skipped    string   `json:"skipped"`
	}{ImportPath: "m", Tests: []string{"TestA", "TestB"}, RunFilter: "TestA|TestB"})
	sel, _ := RippleSelect(out, universe, "m")
	if want := map[Test]bool{tt(".", "TestA"): true, tt(".", "BigTestAThing"): true}; !reflect.DeepEqual(sel, want) {
		t.Errorf("selected %v", sortedTests(sel))
	}
}

func TestPlanHashIgnoresOnlyAnalysisMS(t *testing.T) {
	a := planHash([]byte(`{"result":"x","analysis_ms":120,"targeted":{"tests":[1,2]}}`))
	b := planHash([]byte(`{"targeted":{"tests":[1,2]},"analysis_ms":999999,"result":"x"}`)) // other order and time
	c := planHash([]byte(`{"result":"x","targeted":{"tests":[1,2]}}`))                      // no time at all
	if a != b || a != c {
		t.Errorf("same plan, different hash: %s %s %s", a, b, c)
	}
	if d := planHash([]byte(`{"result":"x","analysis_ms":120,"targeted":{"tests":[1,3]}}`)); d == a {
		t.Error("a different plan hashes the same")
	}
	// only the top-level field is dropped: a nested one is part of the plan
	if e := planHash([]byte(`{"result":"x","inner":{"analysis_ms":1}}`)); e == planHash([]byte(`{"result":"x","inner":{"analysis_ms":2}}`)) {
		t.Error("a nested analysis_ms was ignored")
	}
}

func TestRootModuleWarningsDropNestedModules(t *testing.T) {
	root := "/w/chi"
	nested := []string{"_examples/rest", "_examples/versions"}
	warns := []string{
		"warning: go list failed in /w/chi/_examples/versions: go list: exit status 1",
		"warning: rest-example: /w/chi/_examples/rest/main.go:47:2: could not import x (invalid package name: \"\")",
		"warning: go list failed in /w/chi: go list: exit status 1",
		"warning: github.com/go-chi/chi/v5: /w/chi/tree.go:3:1: expected declaration",
		"warning: load packages for /w/chi/_examples/rest: boom",
		"warning: call graph failed for /w/chi: boom",
		"warning: x: /w/chi/_examplesX/a.go:1:1: not a nested module",
	}
	want := []string{warns[2], warns[3], warns[5], warns[6]}
	if got := RootModuleWarnings(warns, root, nested); !reflect.DeepEqual(got, want) {
		t.Errorf("kept %q, want %q", got, want)
	}
}

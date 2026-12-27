// Package plan is the single model that both renderers consume.
package plan

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
)

// SchemaVersion is bumped on any incompatible change to the JSON shape.
const SchemaVersion = 1

// Result values summarise a plan.
const (
	NoChanges = "no_changes" // the compared inputs are identical
	Complete  = "complete"   // changes were found and every one was mapped
	HasGaps   = "gaps"       // at least one change could not be mapped
)

// Plan describes what was compared and what the analysis found.
type Plan struct {
	SchemaVersion    int        `json:"schema_version"`
	Result           string     `json:"result"`
	Compared         Compared   `json:"compared"`
	Module           string     `json:"module"`
	ChangedFunctions []Function `json:"changed_functions"`
	// ChangedDeclarations are the constants, variables, types, struct fields and
	// interface methods whose own declaration changed.
	ChangedDeclarations []Declaration `json:"changed_declarations"`
	Affected            []Affected    `json:"affected_functions"`
	// Targeted is the first tier: tests a call path connects to the change.
	Targeted Tier `json:"targeted"`
	// Broader is the second tier: every test package connected by imports.
	Broader Broader `json:"broader"`
	Gaps    []Gap   `json:"gaps"`
	// Notes are true of this run and worth knowing, but too common to make the
	// plan incomplete: unlike Gaps they do not change Result or the exit code.
	Notes []Gap `json:"notes"`
	// Limits are standing limits of any static analysis; unlike Gaps they do not
	// come from this run and do not affect the exit code.
	Limits []string `json:"limits"`
	// Recommendations are machine-readable follow-ups, such as the full suite.
	Recommendations []Recommendation `json:"recommendations"`
	// AnalysisMS is how long the analysis took, in milliseconds. It is the only
	// field of the JSON that differs between two runs on the same input, and it
	// is not in the text.
	AnalysisMS int64 `json:"analysis_ms"`
}

// Gap kinds classify why a change could not be mapped.
const (
	KindModuleFile    = "module_file"    // go.mod, go.sum, go.work, vendor/
	KindNonGoFile     = "non_go_file"    // a changed file that is not Go source
	KindEmbeddedFile  = "embedded_file"  // matched by a //go:embed pattern
	KindTestData      = "test_data"      // under a testdata directory
	KindBuildExcluded = "build_excluded" // Go file not built by the active configuration
	KindOutsideModule = "outside_module" // not in any Go module
	KindOtherModule   = "other_module"   // belongs to a module that was not analyzed
	KindCompileOnly   = "compile_only"   // an Example without an Output comment: go test compiles but never runs it
	KindOutsideCaller = "outside_caller" // a note: a function on the way to the change is given to code outside the module while a package starts
)

// StandingLimits are what the call graph cannot see, whatever the diff.
var StandingLimits = []string{
	"methods that code outside the module finds by name through reflection are not followed",
	"what code outside the module does with a function or value it is given is not followed: giving it counts as running it",
	"//go:linkname and assembly links between functions are not followed",
	"only the active build configuration (GOOS, GOARCH, tags, cgo) is analyzed",
	"only tests of the analyzed module are considered; tests of other modules that depend on it are not",
}

// Recommendation is a follow-up action with an exact command.
type Recommendation struct {
	Kind    string   `json:"kind"` // "full_suite"
	Reason  string   `json:"reason"`
	Command string   `json:"command"`
	Argv    []string `json:"argv"`
	RunFrom string   `json:"run_from"` // directory relative to the repository root
	Files   []string `json:"files"`    // the changed files that caused it
}

// Compared names the two sides of the comparison.
type Compared struct {
	Base       string `json:"base"`
	BaseCommit string `json:"base_commit"`
	Head       string `json:"head"`
	HeadCommit string `json:"head_commit,omitempty"` // empty when head is the working tree
}

// Function identifies an edited function or method by package, receiver and name.
type Function struct {
	Package  string `json:"package"`
	Receiver string `json:"receiver,omitempty"` // "T" or "*T"
	Name     string `json:"name"`
	File     string `json:"file"` // slash path relative to the repository root
	Line     int    `json:"line"`
	// Kind is set only on a path frame that is a declaration (const, var, type,
	// field or method) reached by a reference rather than a call; Name is then
	// "X", "T.F" or "I.M". A variable in the middle of a path leads to the code
	// that gives it its value.
	Kind string `json:"kind,omitempty"`
	// Removed marks a function or method that exists in the base version only;
	// its file and line are the base version's. Base marks a path frame (or a
	// test in Targeted.Gone) found in the base version: its file and line are
	// the base version's too.
	Removed bool `json:"removed,omitempty"`
	Base    bool `json:"base,omitempty"`
}

// Declaration identifies a changed constant, variable, type, struct field ("T.F")
// or interface method ("I.M"). Kind is const, var, type, field or method.
type Declaration struct {
	Kind    string `json:"kind"`
	Package string `json:"package"`
	Name    string `json:"name"`
	File    string `json:"file"` // slash path relative to the repository root
	Line    int    `json:"line"`
	// Removed marks a declaration that exists in the base version only; its file
	// and line are the base version's.
	Removed bool `json:"removed,omitempty"`
}

// Affected is a function that reaches a changed function through calls.
// Path runs from the affected function itself down to the changed function it reaches;
// every frame has a file and line, and none is a compiler-generated function.
// A frame with Kind set is a declaration (const, var, type, field or method): the
// step into it is a reference, not a call. The last frame is the changed one.
type Affected struct {
	Function
	IsTest bool       `json:"is_test"`
	Path   []Function `json:"path"`
}

// Gap is a change the analysis could not map to a function.
type Gap struct {
	File   string `json:"file"`
	Line   int    `json:"line,omitempty"`
	Reason string `json:"reason"`
	Kind   string `json:"kind,omitempty"` // one of the Kind constants, when known
}

// Where renders file:line, saying so when they refer to the base version.
func (f Function) Where() string {
	s := fmt.Sprintf("%s:%d", f.File, f.Line)
	if f.Base {
		s += " (base version)"
	}
	return s
}

// Qualified renders pkg.Name, pkg.(T).Name or pkg.(*T).Name.
func (f Function) Qualified() string {
	if f.Kind != "" { // a declaration frame: the step into it is a reference, not a call
		return "refers to " + f.Kind + " " + f.Package + "." + f.Name
	}
	if f.Receiver == "" {
		return f.Package + "." + f.Name
	}
	return fmt.Sprintf("%s.(%s).%s", f.Package, f.Receiver, f.Name)
}

// Location renders file or file:line.
func (g Gap) Location() string {
	if g.Line == 0 {
		return g.File
	}
	return fmt.Sprintf("%s:%d", g.File, g.Line)
}

// Finalize sorts and de-duplicates the findings and sets Result.
// changedFiles is the number of files that differ between the compared inputs.
func (p *Plan) Finalize(changedFiles int) {
	slices.SortFunc(p.ChangedFunctions, compareFunctions)
	fns := p.ChangedFunctions[:0]
	for i, f := range p.ChangedFunctions {
		if i == 0 || f != p.ChangedFunctions[i-1] {
			fns = append(fns, f)
		}
	}
	p.ChangedFunctions = fns
	slices.SortFunc(p.ChangedDeclarations, func(a, b Declaration) int {
		return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), compareBool(a.Removed, b.Removed))
	})
	decls := p.ChangedDeclarations[:0]
	for i, d := range p.ChangedDeclarations {
		if i == 0 || d != p.ChangedDeclarations[i-1] {
			decls = append(decls, d)
		}
	}
	p.ChangedDeclarations = decls
	slices.SortFunc(p.Affected, func(a, b Affected) int {
		return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), compareFunctions(a.Function, b.Function))
	})
	p.Gaps, p.Notes = sortedGaps(p.Gaps), sortedGaps(p.Notes)
	sort.Slice(p.Recommendations, func(i, j int) bool { return p.Recommendations[i].Kind < p.Recommendations[j].Kind })
	for _, r := range p.Recommendations {
		sort.Strings(r.Files)
	}
	if p.Targeted.Reason == "" && len(p.Targeted.Tests) == 0 && changedFiles > 0 {
		p.Targeted.Reason = "no function changed, so there was nothing to trace to a test"
	}
	if len(p.Broader.Packages) == 0 && p.Broader.Reason == "" && changedFiles > 0 {
		p.Broader.Reason = "no Go package changed, so no import-connected test package was looked up"
	}
	switch {
	case changedFiles == 0:
		p.Result = NoChanges
	case len(p.Gaps) > 0:
		p.Result = HasGaps
	default:
		p.Result = Complete
	}
}

// sortedGaps sorts gaps (or notes) and drops repeats.
func sortedGaps(gs []Gap) []Gap {
	slices.SortFunc(gs, func(a, b Gap) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Reason, b.Reason), cmp.Compare(a.Kind, b.Kind))
	})
	return slices.Compact(gs)
}

// compareFunctions orders functions by package, receiver, name, file and line,
// then by every remaining field, so that two different functions never tie
// and the order does not depend on the sorting algorithm.
func compareFunctions(a, b Function) int {
	return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.Receiver, b.Receiver), cmp.Compare(a.Name, b.Name),
		cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Kind, b.Kind),
		compareBool(a.Removed, b.Removed), compareBool(a.Base, b.Base))
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

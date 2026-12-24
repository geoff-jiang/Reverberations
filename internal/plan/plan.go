// Package plan is the single model that both renderers consume.
package plan

import (
	"fmt"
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
	Affected         []Affected `json:"affected_functions"`
	// Targeted is the first tier: tests a call path connects to the change.
	Targeted Tier `json:"targeted"`
	// Broader is the second tier: every test package connected by imports.
	Broader Broader `json:"broader"`
	Gaps    []Gap   `json:"gaps"`
	// Limits are standing limits of any static analysis; unlike Gaps they do not
	// come from this run and do not affect the exit code.
	Limits []string `json:"limits"`
	// Recommendations are machine-readable follow-ups, such as the full suite.
	Recommendations []Recommendation `json:"recommendations"`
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
)

// StandingLimits are what the call graph cannot see, whatever the diff.
var StandingLimits = []string{
	"calls through reflection are not followed",
	"callbacks given to code outside the module are not followed",
	"//go:linkname and assembly links between functions are not followed",
	"only the active build configuration (GOOS, GOARCH, tags, cgo) is analyzed",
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
}

// Affected is a function that reaches a changed function through calls.
// Path runs from the affected function itself down to the changed function it reaches;
// every frame has a file and line, and none is a compiler-generated function.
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

// Qualified renders pkg.Name, pkg.(T).Name or pkg.(*T).Name.
func (f Function) Qualified() string {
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
	sort.Slice(p.ChangedFunctions, func(i, j int) bool {
		a, b := p.ChangedFunctions[i], p.ChangedFunctions[j]
		if a.Package != b.Package {
			return a.Package < b.Package
		}
		if a.Receiver != b.Receiver {
			return a.Receiver < b.Receiver
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.File < b.File
	})
	fns := p.ChangedFunctions[:0]
	for i, f := range p.ChangedFunctions {
		if i == 0 || f != p.ChangedFunctions[i-1] {
			fns = append(fns, f)
		}
	}
	p.ChangedFunctions = fns
	sort.Slice(p.Affected, func(i, j int) bool {
		a, b := p.Affected[i], p.Affected[j]
		if a.Package != b.Package {
			return a.Package < b.Package
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	sort.Slice(p.Gaps, func(i, j int) bool {
		a, b := p.Gaps[i], p.Gaps[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Reason < b.Reason
	})
	gaps := p.Gaps[:0]
	for i, g := range p.Gaps {
		if i == 0 || g != p.Gaps[i-1] {
			gaps = append(gaps, g)
		}
	}
	p.Gaps = gaps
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

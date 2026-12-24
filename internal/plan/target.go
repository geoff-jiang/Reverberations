package plan

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

// Run is a command to copy and paste. Argv is the same command without a shell.
type Run struct {
	Command string   `json:"command"`
	Argv    []string `json:"argv"`
	RunFrom string   `json:"run_from"` // directory relative to the repository root
}

// Test is a test that a call path connects to the change.
type Test struct {
	Function
	Path []Function `json:"path"` // from the test down to the changed function
	Run
}

// PackageRun runs several tests of one package directory with one command.
type PackageRun struct {
	Run
	Tests []string `json:"tests"`
}

// Tier is a set of recommended tests with the commands to run them. It never
// claims that anything ran. Reason says why a non-empty diff produced no tests.
type Tier struct {
	Tests    []Test       `json:"tests"`
	Commands []PackageRun `json:"commands"`
	Reason   string       `json:"reason,omitempty"`
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func newRun(runFrom, pkg string, names []string) Run {
	argv := []string{"go", "test", pkg, "-run", "^(" + strings.Join(names, "|") + ")$"}
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = shellQuote(a)
	}
	return Run{Command: strings.Join(q, " "), Argv: argv, RunFrom: runFrom}
}

// Target fills Targeted from Affected. A test is targeted when a call path
// reaches the changed function and the test's package imports (test imports
// included) the changed function's package; importedBy is the trace's reverse
// import map, nil when the module could not be loaded. Commands are grouped by
// package directory, so an external test package shares its package's command.
func (p *Plan) Target(modRel string, importedBy map[string][]string) {
	runFrom := modRel
	if runFrom == "" {
		runFrom = "."
	}
	var tests int
	byDir := map[string][]string{}
	for _, a := range p.Affected {
		if !a.IsTest {
			continue
		}
		tests++
		seed := a.Path[len(a.Path)-1].Package
		if !contains(importedBy[seed], a.Package) {
			continue
		}
		dir := path.Dir(a.File) // test files live in their package's directory
		if modRel != "" {
			dir = strings.TrimPrefix(strings.TrimPrefix(dir, modRel), "/")
			if dir == "" {
				dir = "."
			}
		}
		pkg := "."
		if dir != "." {
			pkg = "./" + dir
		}
		t := Test{Function: a.Function, Path: a.Path, Run: newRun(runFrom, pkg, []string{a.Name})}
		p.Targeted.Tests = append(p.Targeted.Tests, t)
		byDir[pkg] = append(byDir[pkg], a.Name)
	}
	sort.Slice(p.Targeted.Tests, func(i, j int) bool {
		a, b := p.Targeted.Tests[i], p.Targeted.Tests[j]
		if a.Package != b.Package {
			return a.Package < b.Package
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	pkgs := make([]string, 0, len(byDir))
	for pkg := range byDir {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	for _, pkg := range pkgs {
		names := byDir[pkg]
		sort.Strings(names)
		names = compact(names)
		p.Targeted.Commands = append(p.Targeted.Commands, PackageRun{Run: newRun(runFrom, pkg, names), Tests: names})
	}
	defer func() {
		if p.Targeted.Reason != "" && len(p.Gaps) > 0 && importedBy != nil {
			p.Targeted.Reason += "; this plan has gaps, so tests may be missing"
		}
	}()
	switch {
	case len(p.Targeted.Tests) > 0:
	case len(p.ChangedFunctions) == 0 && len(p.ChangedDeclarations) == 0:
		p.Targeted.Reason = "no function changed, so there was nothing to trace to a test"
	case importedBy == nil:
		p.Targeted.Reason = "the module could not be loaded, so no test could be traced to the change; see the gaps"
	case len(p.Affected) == 0 && len(p.ChangedDeclarations) > 0:
		p.Targeted.Reason = "no function in the module calls a changed function or refers to a changed declaration"
	case len(p.Affected) == 0:
		p.Targeted.Reason = "no other function in the module calls the changed function(s)"
	case tests == 0:
		p.Targeted.Reason = fmt.Sprintf("%d function(s) reach the change through calls, but none of them is a test", len(p.Affected))
	default:
		p.Targeted.Reason = fmt.Sprintf("%d test(s) reach the change through calls, but none is in a package that imports the changed package", tests)
	}
}

func contains(s []string, v string) bool {
	i := sort.SearchStrings(s, v)
	return i < len(s) && s[i] == v
}

func compact(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

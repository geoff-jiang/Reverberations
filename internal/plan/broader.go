package plan

import (
	"sort"
	"strings"
)

// BroaderPackage is a test package whose imports reach a change. Chain runs
// from the package itself to the changed package (just the package when it
// changed itself).
type BroaderPackage struct {
	Package  string   `json:"package"`
	Reason   string   `json:"reason"`
	Chain    []string `json:"chain"`
	Targeted int      `json:"targeted_tests"` // of its tests, how many the first tier already names
	Run
}

// Broader is the weaker tier: import connections, with no call path.
type Broader struct {
	Packages []BroaderPackage `json:"packages"`
	Reason   string           `json:"reason,omitempty"`
}

// Broaden fills Broader from entries that carry Package, Chain and Reason.
// loaded is false when the module could not be loaded at all.
func (p *Plan) Broaden(modRel string, entries []BroaderPackage, loaded bool) {
	runFrom := modRel
	if runFrom == "" {
		runFrom = "."
	}
	targeted := map[string]int{} // by the directory argument of go test
	for _, t := range p.Targeted.Tests {
		targeted[t.Argv[2]]++
	}
	for _, e := range entries {
		dir := "."
		if e.Package != p.Module {
			dir = "./" + strings.TrimPrefix(e.Package, p.Module+"/")
		}
		argv := []string{"go", "test", dir}
		e.Targeted = targeted[dir]
		e.Run = Run{Command: "go test " + shellQuote(dir), Argv: argv, RunFrom: runFrom}
		p.Broader.Packages = append(p.Broader.Packages, e)
	}
	sort.Slice(p.Broader.Packages, func(i, j int) bool { return p.Broader.Packages[i].Package < p.Broader.Packages[j].Package })
	switch {
	case len(p.Broader.Packages) > 0:
	case !loaded:
		p.Broader.Reason = "the module could not be loaded, so import-connected packages could not be listed; see the gaps"
	default:
		p.Broader.Reason = "no package with tests imports, or is, a changed package"
	}
	if p.Broader.Reason != "" && len(p.Gaps) > 0 && loaded {
		p.Broader.Reason += "; this plan has gaps, so packages may be missing"
	}
}

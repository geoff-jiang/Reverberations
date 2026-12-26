package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/geoff-jiang/Reverberations/internal/brief"
	"github.com/geoff-jiang/Reverberations/internal/plan"
)

type explainInput struct {
	Test    string `json:"test" jsonschema:"name of a top-level test function, such as TestTotal"`
	Package string `json:"package,omitempty" jsonschema:"import path or ./directory of the test's package; needed only when several packages have a test of that name"`
}

// Explanation is every test of the last plan that has the name.
type Explanation struct {
	Compared plan.Compared `json:"compared"`
	Module   string        `json:"module"`
	Tests    []Explained   `json:"tests"`
	Omitted  int           `json:"omitted"`
}

// Tiers of an explained test.
const (
	targeted    = "targeted"     // the plan's first tier
	notTargeted = "not_targeted" // a path, but the package does not import the changed code
	gone        = "gone"         // reached removed code; go test does not run it any more
	broader     = "broader"      // no path, only its package is in the plan
)

// Explained says how one test is connected to the change.
type Explained struct {
	Test    string   `json:"test"`
	Package string   `json:"package"`
	Where   string   `json:"where,omitempty"`
	Tier    string   `json:"tier"`
	Reason  string   `json:"reason"`
	Path    []string `json:"path,omitempty"`    // from the test to the changed code, "function file:line"
	Command string   `json:"command,omitempty"` // runs this test alone, or its package in the broader tier
}

// explainBudget keeps an answer under the size of a summary.
const explainBudget = plan.SummaryLimit - 2_000

func (s *server) explainTest(_ context.Context, _ *mcp.CallToolRequest, in explainInput) (*mcp.CallToolResult, *Explanation, error) {
	p, err := s.current()
	if err != nil {
		return nil, nil, err
	}
	e, err := explain(p, in)
	if err != nil {
		return nil, nil, err
	}
	return answer(e)
}

func explain(p *plan.Plan, in explainInput) (*Explanation, error) {
	name, _, _ := strings.Cut(in.Test, "/") // a subtest shares the path of its test
	if name == "" {
		return nil, errors.New("test must be the name of a test function")
	}
	var found []Explained
	seen := map[string]bool{}
	for _, t := range p.Targeted.Tests {
		if t.Name == name && samePackage(p.Module, t.Package, in.Package) {
			seen[t.Package] = true
			found = append(found, Explained{Test: name, Package: t.Package, Where: t.Where(), Tier: targeted, Path: path(t.Path), Command: t.Command,
				Reason: "a call path connects the test to the change; it shows that the change can affect the test, not that it breaks it"})
		}
	}
	for _, g := range p.Targeted.Gone {
		if g.Name == name && samePackage(p.Module, g.Package, in.Package) {
			seen[g.Package] = true
			found = append(found, Explained{Test: name, Package: g.Package, Where: g.Where(), Tier: gone,
				Reason: "the test reached removed code, and go test does not run it any more"})
		}
	}
	for _, a := range p.Affected {
		if a.IsTest && a.Name == name && !seen[a.Package] && samePackage(p.Module, a.Package, in.Package) {
			found = append(found, Explained{Test: name, Package: a.Package, Where: a.Where(), Tier: notTargeted, Path: path(a.Path),
				Reason: "there is a call path, but the test's package does not import the changed package, so the path is unlikely to be real and the plan does not recommend the test"})
		}
	}
	if len(found) == 0 && in.Package != "" {
		for _, b := range p.Broader.Packages {
			if samePackage(p.Module, b.Package, in.Package) {
				found = append(found, Explained{Test: name, Package: b.Package, Tier: broader, Command: b.Command,
					Reason: "no call path was found from a test of that name (whether it exists was not checked). Its package is in the broader tier: " + b.Reason})
			}
		}
	}
	if len(found) == 0 {
		msg := fmt.Sprintf("the last plan has no call path from %s", brief.Cut(name, 200))
		if in.Package != "" {
			msg += " in " + brief.Cut(in.Package, 200)
		}
		msg += fmt.Sprintf(" to the change (module %s, %s against the working tree)", p.Module, p.Compared.Base)
		if n := len(p.Broader.Packages); in.Package == "" && n > 0 {
			msg += fmt.Sprintf(". Give the package to see whether it is one of the %d connected by imports", n)
		}
		if n := len(p.Gaps); n > 0 {
			msg += fmt.Sprintf(". The plan has %d gap(s), so it may miss tests", n)
		}
		return nil, errors.New(msg)
	}
	e := &Explanation{Compared: p.Compared, Module: p.Module}
	e.Tests, e.Omitted = brief.Fit(found, explainBudget)
	return e, nil
}

// samePackage reports whether pkg, an import path of the module, is the one
// asked for: its import path or its ./directory. An external test package
// counts as the package it tests. "" asks for any.
func samePackage(module, pkg, asked string) bool {
	if asked == "" {
		return true
	}
	if asked == "." || strings.HasPrefix(asked, "./") {
		asked = strings.TrimSuffix(module+strings.TrimPrefix(asked, "."), "/")
	}
	return pkg == asked || pkg == asked+"_test"
}

func path(fs []plan.Function) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Qualified() + " " + f.Where()
	}
	return out
}

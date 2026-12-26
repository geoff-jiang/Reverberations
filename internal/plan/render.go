package plan

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// JSON renders the plan as indented JSON with a trailing newline.
func (p *Plan) JSON() ([]byte, error) {
	if p.ChangedFunctions == nil {
		p.ChangedFunctions = []Function{}
	}
	if p.ChangedDeclarations == nil {
		p.ChangedDeclarations = []Declaration{}
	}
	if p.Affected == nil {
		p.Affected = []Affected{}
	}
	if p.Recommendations == nil {
		p.Recommendations = []Recommendation{}
	}
	if p.Targeted.Tests == nil {
		p.Targeted.Tests = []Test{}
	}
	if p.Broader.Packages == nil {
		p.Broader.Packages = []BroaderPackage{}
	}
	if p.Targeted.Commands == nil {
		p.Targeted.Commands = []PackageRun{}
	}
	if p.Limits == nil {
		p.Limits = []string{}
	}
	if p.Gaps == nil {
		p.Gaps = []Gap{}
	}
	if p.Notes == nil {
		p.Notes = []Gap{}
	}
	b, err := json.MarshalIndent(p, "", "  ")
	return append(b, '\n'), err
}

// Text renders the plan for people. It only recommends; it never claims tests ran.
func (p *Plan) Text() []byte {
	var b bytes.Buffer
	head := p.Compared.Head
	if p.Compared.HeadCommit != "" {
		head += " (" + p.Compared.HeadCommit + ")"
	}
	fmt.Fprintf(&b, "Reverberations plan\nCompared: %s (%s) with %s\nModule: %s\n\n", p.Compared.Base, p.Compared.BaseCommit, head, p.Module)
	counts := fmt.Sprintf("%d changed function(s)", len(p.ChangedFunctions))
	if len(p.ChangedDeclarations) > 0 {
		counts += fmt.Sprintf(", %d changed declaration(s)", len(p.ChangedDeclarations))
	}
	switch p.Result {
	case NoChanges:
		b.WriteString("Result: no changes between the compared inputs\n")
	case Complete:
		fmt.Fprintf(&b, "Result: %s, no gaps\n", counts)
	default:
		fmt.Fprintf(&b, "Result: %s, %d gap(s); this plan is incomplete\n", counts, len(p.Gaps))
	}
	if len(p.ChangedFunctions) > 0 {
		fmt.Fprintf(&b, "\nChanged functions (%d):\n", len(p.ChangedFunctions))
		for _, f := range p.ChangedFunctions {
			fmt.Fprintf(&b, "  %s  %s:%d%s\n", f.Qualified(), f.File, f.Line, removedNote(f.Removed))
		}
	}
	if len(p.ChangedDeclarations) > 0 {
		fmt.Fprintf(&b, "\nChanged declarations (%d):\n", len(p.ChangedDeclarations))
		for _, d := range p.ChangedDeclarations {
			fmt.Fprintf(&b, "  %s %s.%s  %s:%d%s\n", d.Kind, d.Package, d.Name, d.File, d.Line, removedNote(d.Removed))
		}
	}
	if p.Result != NoChanges {
		p.targetedSummary(&b)
		p.broaderSummary(&b)
	}
	if len(p.Gaps) > 0 {
		fmt.Fprintf(&b, "\nGaps (%d):\n", len(p.Gaps))
		for _, g := range p.Gaps {
			fmt.Fprintf(&b, "  %s: %s\n", g.Location(), g.Reason)
		}
	}
	if len(p.Notes) > 0 {
		fmt.Fprintf(&b, "\nNotes (%d; not gaps, the plan is not incomplete because of them):\n", len(p.Notes))
		for _, g := range p.Notes {
			fmt.Fprintf(&b, "  %s: %s\n", g.Location(), g.Reason)
		}
	}
	if len(p.Recommendations) > 0 {
		fmt.Fprintf(&b, "\nRecommendations (%d):\n", len(p.Recommendations))
		for _, r := range p.Recommendations {
			fmt.Fprintf(&b, "  %s\n    run `%s` from %s\n", r.Reason, r.Command, from(r.RunFrom))
		}
	}
	p.details(&b)
	b.WriteString("\nStanding limits (not gaps; always true of this analysis):\n")
	for _, l := range p.Limits {
		fmt.Fprintf(&b, "  %s\n", l)
	}
	return b.Bytes()
}

// removedNote says that a removed function or declaration is shown where the base version had it.
func removedNote(removed bool) string {
	if removed {
		return "  (removed; file and line are in the base version)"
	}
	return ""
}

func from(runFrom string) string {
	if runFrom == "." {
		return "the repository root"
	}
	return "directory " + runFrom
}

// targetedSummary prints the commands first, however many tests there are.
func (p *Plan) targetedSummary(b *bytes.Buffer) {
	t := p.Targeted
	if len(t.Tests) == 0 {
		fmt.Fprintf(b, "\nTargeted tests: none. %s\n", t.Reason)
	} else {
		fmt.Fprintf(b, "\nTargeted tests: %d (%d command(s)); recommended, not run\n", len(t.Tests), len(t.Commands))
		for _, c := range t.Commands {
			fmt.Fprintf(b, "  run `%s` from %s (%d test(s))\n", c.Command, from(c.RunFrom), len(c.Tests))
		}
	}
	if len(t.Gone) > 0 {
		fmt.Fprintf(b, "Tests of the base version that no longer run at head, not recommended (%d):\n", len(t.Gone))
		for _, g := range t.Gone {
			fmt.Fprintf(b, "  %s  %s\n", g.Qualified(), g.Where())
		}
	}
}

// broaderSummary is the second tier, kept apart from the first: package-level
// commands justified by imports alone, each in two lines.
func (p *Plan) broaderSummary(b *bytes.Buffer) {
	t := p.Broader
	if len(t.Packages) == 0 {
		fmt.Fprintf(b, "\nBroader tier (import-connected test packages): none. %s\n", t.Reason)
		return
	}
	fmt.Fprintf(b, "\nBroader tier (import-connected test packages, no call path): %d; recommended, not run\n", len(t.Packages))
	for _, e := range t.Packages {
		fmt.Fprintf(b, "  run `%s` from %s (%d test(s) already targeted)\n    %s\n", e.Command, from(e.RunFrom), e.Targeted, e.Reason)
	}
}

// details lists every targeted test with its call path, then the other affected
// functions, after everything a reader needs first.
func (p *Plan) details(b *bytes.Buffer) {
	if len(p.Targeted.Tests) > 0 {
		fmt.Fprintf(b, "\nTargeted tests (%d), with call paths:\n", len(p.Targeted.Tests))
		for _, t := range p.Targeted.Tests {
			fmt.Fprintf(b, "  %s  %s:%d\n", t.Qualified(), t.File, t.Line)
			for _, f := range t.Path[1:] {
				fmt.Fprintf(b, "    -> %s  %s\n", f.Qualified(), f.Where())
			}
		}
	}
	targeted := map[Function]bool{}
	for _, t := range p.Targeted.Tests {
		targeted[t.Function] = true
	}
	var rest []Affected
	for _, a := range p.Affected {
		if !targeted[a.Function] {
			rest = append(rest, a)
		}
	}
	if len(rest) == 0 {
		return
	}
	fmt.Fprintf(b, "\nOther affected functions (%d):\n", len(rest))
	for _, a := range rest {
		kind := ""
		if a.IsTest {
			kind = "  [test, not targeted]"
		}
		fmt.Fprintf(b, "  %s  %s:%d%s\n", a.Qualified(), a.File, a.Line, kind)
		for _, f := range a.Path[1:] {
			fmt.Fprintf(b, "    -> %s  %s\n", f.Qualified(), f.Where())
		}
	}
}

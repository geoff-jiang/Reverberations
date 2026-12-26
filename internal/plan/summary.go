package plan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// SummaryLimit is the most bytes a rendered summary takes, as text or as JSON,
// whatever the size of the plan. Coding agents cut or refuse long tool results
// (Claude Code warns above 10,000 tokens); at a pessimistic 3 bytes a token this
// stays below 8,000.
const SummaryLimit = 24_000

// How the limit is shared out, in bytes of indented JSON (the text is shorter).
// Commands and gaps get the most: they are what a reader acts on.
const (
	changedBudget  = 2_500
	commandsBudget = 7_500
	broaderBudget  = 3_500
	gapsBudget     = 5_000
	notesBudget    = 1_500
	maxReason      = 600 // bytes of one reason; go's own error messages can be pages long
	maxField       = 300 // bytes of a revision, a module path and the like
)

// Summary is the plan at a glance: what changed, what to run and what the
// analysis could not see. Call paths are left out. Every list that is cut says
// how many entries are missing, so a short summary never passes for a complete one.
type Summary struct {
	SchemaVersion int             `json:"schema_version"`
	Result        string          `json:"result"`
	Compared      Compared        `json:"compared"`
	Module        string          `json:"module"`
	RunFrom       string          `json:"run_from"` // directory of every command, relative to the repository root
	Changed       SummaryChanges  `json:"changed"`
	Targeted      SummaryTargeted `json:"targeted"`
	Broader       SummaryBroader  `json:"broader"`
	Gaps          SummaryGaps     `json:"gaps"`
	Notes         SummaryGaps     `json:"notes"`
	// Recommendations is never cut: a plan has at most one of each kind.
	Recommendations []Recommendation `json:"recommendations"`
}

// SummaryChanges lists changed functions and declarations together.
type SummaryChanges struct {
	Total   int      `json:"total"`
	Items   []string `json:"items"` // "name file:line"
	Omitted int      `json:"omitted"`
}

// SummaryCommand runs the targeted tests of one package. A command is never
// shortened, because a shorter one would run other tests.
type SummaryCommand struct {
	Command string `json:"command"`
	Tests   int    `json:"tests"`
}

// SummaryTargeted is the first tier. Tests counts all of its tests, also those
// of omitted commands.
type SummaryTargeted struct {
	Tests    int              `json:"tests"`
	Commands []SummaryCommand `json:"commands"`
	Omitted  int              `json:"omitted_commands"`
	Reason   string           `json:"reason,omitempty"`
	Gone     int              `json:"gone,omitempty"` // tests that reached removed code and no longer run
}

// SummaryPackage is one package of the broader tier.
type SummaryPackage struct {
	Command  string `json:"command"`
	Targeted int    `json:"targeted_tests"`
	Reason   string `json:"reason"`
}

// SummaryBroader is the second tier.
type SummaryBroader struct {
	Total    int              `json:"total"`
	Packages []SummaryPackage `json:"packages"`
	Omitted  int              `json:"omitted"`
	Reason   string           `json:"reason,omitempty"`
}

// SummaryGaps lists gaps or notes.
type SummaryGaps struct {
	Total   int   `json:"total"`
	Items   []Gap `json:"items"`
	Omitted int   `json:"omitted"`
}

// Summary makes the summary of a finalized plan.
func (p *Plan) Summary() *Summary {
	s := &Summary{SchemaVersion: p.SchemaVersion, Result: p.Result, Compared: p.Compared, Module: cut(p.Module, maxField), RunFrom: p.RunFrom()}
	s.Compared.Base, s.Compared.Head = cut(p.Compared.Base, maxField), cut(p.Compared.Head, maxField)

	var changed []string
	for _, f := range p.ChangedFunctions {
		changed = append(changed, fmt.Sprintf("%s %s:%d%s", f.Qualified(), f.File, f.Line, removedNote(f.Removed)))
	}
	for _, d := range p.ChangedDeclarations {
		changed = append(changed, fmt.Sprintf("%s %s.%s %s:%d%s", d.Kind, d.Package, d.Name, d.File, d.Line, removedNote(d.Removed)))
	}
	s.Changed.Total = len(changed)
	s.Changed.Items, s.Changed.Omitted = fit(changed, changedBudget)

	var commands []SummaryCommand
	for _, c := range p.Targeted.Commands {
		commands = append(commands, SummaryCommand{Command: c.Command, Tests: len(c.Tests)})
	}
	s.Targeted.Tests, s.Targeted.Gone = len(p.Targeted.Tests), len(p.Targeted.Gone)
	s.Targeted.Reason = cut(p.Targeted.Reason, maxReason)
	s.Targeted.Commands, s.Targeted.Omitted = fit(commands, commandsBudget)

	var packages []SummaryPackage
	for _, e := range p.Broader.Packages {
		packages = append(packages, SummaryPackage{Command: e.Command, Targeted: e.Targeted, Reason: cut(e.Reason, maxReason)})
	}
	s.Broader.Total, s.Broader.Reason = len(packages), cut(p.Broader.Reason, maxReason)
	s.Broader.Packages, s.Broader.Omitted = fit(packages, broaderBudget)

	s.Gaps = summaryGaps(p.Gaps, gapsBudget)
	s.Notes = summaryGaps(p.Notes, notesBudget)

	s.Recommendations = []Recommendation{}
	for _, r := range p.Recommendations {
		r.Reason = cut(r.Reason, maxReason)
		var files []string // every one of them is a gap as well
		for i, f := range r.Files {
			if i == 3 {
				files = append(files, fmt.Sprintf("... and %d more", len(r.Files)-3))
				break
			}
			files = append(files, cut(f, maxField))
		}
		r.Files = files
		s.Recommendations = append(s.Recommendations, r)
	}
	return s
}

// RunFrom is the directory every command of the plan runs in, relative to the
// repository root.
func (p *Plan) RunFrom() string {
	for _, c := range p.Targeted.Commands {
		return c.RunFrom
	}
	for _, c := range p.Broader.Packages {
		return c.RunFrom
	}
	for _, r := range p.Recommendations {
		return r.RunFrom
	}
	return "."
}

func summaryGaps(gaps []Gap, budget int) SummaryGaps {
	short := make([]Gap, len(gaps))
	for i, g := range gaps {
		g.File, g.Reason = cut(g.File, maxField), cut(g.Reason, maxReason)
		short[i] = g
	}
	s := SummaryGaps{Total: len(gaps)}
	s.Items, s.Omitted = fit(short, budget)
	return s
}

// fit keeps, in order, the entries whose JSON fits in budget bytes together and
// counts the others. An entry that is too long is passed over, so that one huge
// command does not hide the small ones after it. The result is never nil.
func fit[T any](items []T, budget int) (kept []T, omitted int) {
	kept = []T{}
	for _, it := range items {
		b, err := marshal(it, "      ") // as deep as an entry is indented in the summary
		if n := len(b) + len(",\n      "); err == nil && n <= budget {
			budget -= n
			kept = append(kept, it)
		} else {
			omitted++
		}
	}
	return kept, omitted
}

// cut shortens s to about max bytes at a character boundary and says by how much.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	n := max
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return fmt.Sprintf("%s... (%d more bytes)", s[:n], len(s)-n)
}

// marshal is json.MarshalIndent without the escapes meant for HTML, which turn
// every -> and & of a path into six bytes.
func marshal(v any, prefix string) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent(prefix, "  ")
	err := enc.Encode(v)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), err
}

// JSON renders the summary as indented JSON with a trailing newline.
func (s *Summary) JSON() ([]byte, error) {
	b, err := marshal(s, "")
	return append(b, '\n'), err
}

// Text renders the summary for people.
func (s *Summary) Text() []byte {
	var b bytes.Buffer
	head := s.Compared.Head
	if s.Compared.HeadCommit != "" {
		head += " (" + s.Compared.HeadCommit + ")"
	}
	fmt.Fprintf(&b, "Reverberations plan (summary)\nCompared: %s (%s) with %s\nModule: %s\n\n", s.Compared.Base, s.Compared.BaseCommit, head, s.Module)
	if s.Result == NoChanges {
		b.WriteString("Result: no changes between the compared inputs\n")
		return b.Bytes()
	}
	if s.Result == Complete {
		fmt.Fprintf(&b, "Result: %d change(s), no gaps\n", s.Changed.Total)
	} else {
		fmt.Fprintf(&b, "Result: %d change(s), %d gap(s); this plan is incomplete\n", s.Changed.Total, s.Gaps.Total)
	}
	more := func(n int, what string) {
		if n > 0 {
			fmt.Fprintf(&b, "  ... and %d more %s not shown\n", n, what)
		}
	}
	if s.Changed.Total > 0 {
		fmt.Fprintf(&b, "\nChanged (%d):\n", s.Changed.Total)
		for _, c := range s.Changed.Items {
			fmt.Fprintf(&b, "  %s\n", c)
		}
		more(s.Changed.Omitted, "change(s)")
	}
	if s.Targeted.Tests == 0 {
		fmt.Fprintf(&b, "\nTargeted tests: none. %s\n", s.Targeted.Reason)
	} else {
		fmt.Fprintf(&b, "\nTargeted tests: %d; recommended, not run. From %s:\n", s.Targeted.Tests, from(s.RunFrom))
		for _, c := range s.Targeted.Commands {
			fmt.Fprintf(&b, "  %s\n", c.Command)
		}
		more(s.Targeted.Omitted, "command(s)")
	}
	if s.Targeted.Gone > 0 {
		fmt.Fprintf(&b, "Tests that reached the removed code and no longer run: %d\n", s.Targeted.Gone)
	}
	if s.Broader.Total == 0 {
		fmt.Fprintf(&b, "\nBroader tier: none. %s\n", s.Broader.Reason)
	} else {
		fmt.Fprintf(&b, "\nBroader tier (connected by imports only): %d package(s); recommended, not run. From %s:\n", s.Broader.Total, from(s.RunFrom))
		for _, e := range s.Broader.Packages {
			fmt.Fprintf(&b, "  %s\n", e.Command)
		}
		more(s.Broader.Omitted, "package(s)")
	}
	list := func(title string, g SummaryGaps) {
		if g.Total == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s (%d):\n", title, g.Total)
		for _, x := range g.Items {
			fmt.Fprintf(&b, "  %s: %s\n", x.Location(), x.Reason)
		}
		more(g.Omitted, strings.ToLower(title[:len(title)-1])+"(s)")
	}
	list("Gaps", s.Gaps)
	list("Notes", s.Notes)
	if len(s.Recommendations) > 0 {
		b.WriteString("\nRecommendations:\n")
		for _, r := range s.Recommendations {
			fmt.Fprintf(&b, "  %s\n    run `%s` from %s\n", r.Reason, r.Command, from(r.RunFrom))
		}
	}
	b.WriteString("\nCall paths, reasons and standing limits: run `reverberations plan` without --summary.\n")
	return b.Bytes()
}

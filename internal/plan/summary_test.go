package plan

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// big is a finalized plan with n of everything and very long texts.
func big(n int) *Plan {
	long := strings.Repeat("é", 5_000)
	p := &Plan{SchemaVersion: SchemaVersion, Module: "example.com/m", Compared: Compared{Base: long, BaseCommit: strings.Repeat("a", 40), Head: long, HeadCommit: strings.Repeat("b", 40)}}
	for i := range n {
		pkg := fmt.Sprintf("example.com/m/p%04d", i)
		p.ChangedFunctions = append(p.ChangedFunctions, Function{Package: pkg, Name: "F", File: "f.go", Line: 1})
		p.ChangedDeclarations = append(p.ChangedDeclarations, Declaration{Kind: "const", Package: pkg, Name: "C", File: "c.go", Line: 1})
		p.Targeted.Tests = append(p.Targeted.Tests, Test{Function: Function{Package: pkg, Name: "TestF"}})
		p.Targeted.Commands = append(p.Targeted.Commands, PackageRun{Run: newRun("sub", "./"+pkg, []string{"TestF"}), Tests: []string{"TestF"}})
		p.Broader.Packages = append(p.Broader.Packages, BroaderPackage{Package: pkg, Reason: long, Run: Run{Command: "go test ./" + pkg, RunFrom: "sub"}})
		p.Gaps = append(p.Gaps, Gap{File: pkg, Reason: long})
		p.Notes = append(p.Notes, Gap{File: pkg, Reason: long})
	}
	files := make([]string, n)
	for i := range files {
		files[i] = long
	}
	p.Recommendations = []Recommendation{{Kind: "full_suite", Reason: long, Command: "go test ./...", RunFrom: "sub", Files: files}}
	p.Finalize(1)
	return p
}

func TestSummaryStaysWithinItsLimitAndCountsWhatItLeavesOut(t *testing.T) {
	const n = 3_000
	s := big(n).Summary()
	js, err := s.JSON()
	if err != nil {
		t.Fatal(err)
	}
	text := string(s.Text())
	if len(js) > SummaryLimit || len(text) > SummaryLimit {
		t.Fatalf("JSON %d bytes, text %d bytes, limit %d", len(js), len(text), SummaryLimit)
	}
	for _, c := range []struct {
		what                  string
		total, shown, omitted int
	}{
		{"changes", s.Changed.Total, len(s.Changed.Items), s.Changed.Omitted},
		{"commands", n, len(s.Targeted.Commands), s.Targeted.Omitted},
		{"packages", s.Broader.Total, len(s.Broader.Packages), s.Broader.Omitted},
		{"gaps", s.Gaps.Total, len(s.Gaps.Items), s.Gaps.Omitted},
		{"notes", s.Notes.Total, len(s.Notes.Items), s.Notes.Omitted},
	} {
		if c.shown == 0 || c.omitted == 0 || c.shown+c.omitted != c.total {
			t.Errorf("%s: %d shown and %d omitted of %d", c.what, c.shown, c.omitted, c.total)
		}
		if want := fmt.Sprintf("... and %d more", c.omitted); !strings.Contains(text, want) {
			t.Errorf("%s: the text does not say %q", c.what, want)
		}
	}
	if s.Targeted.Tests != n || s.Changed.Total != 2*n || s.Result != HasGaps {
		t.Errorf("totals: %d tests, %d changes, result %s", s.Targeted.Tests, s.Changed.Total, s.Result)
	}
	if strings.ContainsRune(string(js), '\uFFFD') {
		t.Error("a text was cut in the middle of a character")
	}
}

func TestSummaryLeavesOutALongCommandButNeverShortensIt(t *testing.T) {
	var names []string
	for i := range 2_000 {
		names = append(names, fmt.Sprintf("TestNumber%04d", i))
	}
	p := &Plan{Targeted: Tier{
		Tests:    make([]Test, 2_001),
		Commands: []PackageRun{{Run: newRun(".", "./big", names), Tests: names}, {Run: newRun(".", "./small", []string{"TestS"}), Tests: []string{"TestS"}}},
	}}
	s := p.Summary()
	if len(s.Targeted.Commands) != 1 || s.Targeted.Commands[0].Command != p.Targeted.Commands[1].Command || s.Targeted.Omitted != 1 || s.Targeted.Tests != 2_001 {
		t.Fatalf("%+v", s.Targeted)
	}
}

func TestSummaryListsAreNeverNull(t *testing.T) {
	js, err := (&Plan{}).Summary().JSON()
	if err != nil || !json.Valid(js) || strings.Contains(string(js), "null") {
		t.Fatalf("%v\n%s", err, js)
	}
}

package gotest

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func ev(action, pkg, test string) string {
	s := `{"Action":"` + action + `","Package":"` + pkg + `"`
	if test != "" {
		s += `,"Test":"` + test + `"`
	}
	return s + "}\n"
}

func TestParseSegmentsAndSingle(t *testing.T) {
	in := ev("run", "m", "TestA") + ev("pass", "m", "TestA") + ev("pass", "m", "") +
		`{"Action":"sep"}` + "\n" +
		ev("run", "m", "TestB") + ev("fail", "m", "") + // panicked alone
		`{"Action":"sep"}` + "\n" +
		ev("pass", "m", "") // no test matched
	segs, err := Parse(strings.NewReader(in), "m")
	if err != nil || len(segs) != 3 {
		t.Fatalf("segments = %d, want 3 (%v)", len(segs), err)
	}
	for i, c := range []struct {
		name string
		want Outcome
		ok   bool
	}{{"TestA", Pass, true}, {"TestB", Fail, true}, {"TestC", "", false}} {
		got, ok := Single(segs[i]["."], c.name)
		if got != c.want || ok != c.ok {
			t.Errorf("segment %d %s = %q,%v want %q,%v", i, c.name, got, ok, c.want, c.ok)
		}
	}
}

// What Go 1.23 prints for a package that go vet rejects: the reason is not in
// the JSON, and no event says that it is a build failure.
func TestBuildFailureBeforeGo124(t *testing.T) {
	const out = `{"Action":"start","Package":"m/a"}
{"Action":"output","Package":"m/a","Output":"FAIL\tm/a [build failed]\n"}
{"Action":"fail","Package":"m/a","Elapsed":0}
`
	segs, err := Parse(strings.NewReader("# m/a\na/a_test.go:3:1: vet says no\n"+out), "m")
	if err != nil || len(segs) != 1 || !segs[0]["a"].BuildFailed {
		t.Fatalf("%v %+v", err, segs)
	}
	r := newReport(planFor("a.TestA"), false)
	r.add(jobsOf(planFor("a.TestA"), false)[0], result{run: segs[0]["a"], failed: true, other: "a/a_test.go:3:1: vet says no"}, false, 0)
	r.finish(0)
	if len(r.Packages) != 1 || r.Packages[0].Problem != "does not build" || !strings.Contains(r.Packages[0].Output, "vet says no") || r.NotRun != 1 {
		t.Errorf("%s", r.Text())
	}
}

// Before Go 1.24 what the compiler and go vet say about all packages comes in
// one stream. Each package gets its own part, or all when none is its own.
func TestOutputOfEachPackage(t *testing.T) {
	var o output
	for _, s := range []string{"# m/a [m/a.test]\na/a_test.go:3:1: un", "defined: x\n{\"Action\":\"start\"}\n# m/b\n# [m/b]\nvet: b/b.go:1:1: no\n", "# m/c_test [m/c.test]\nc says\n"} {
		o.stderr.Write([]byte(s))
	}
	for pkg, want := range map[string]string{
		"m/a": "# m/a [m/a.test]\na/a_test.go:3:1: undefined: x",
		"m/b": "# m/b\n# [m/b]\nvet: b/b.go:1:1: no",
		"m/c": "# m/c_test [m/c.test]\nc says",
	} {
		if got := o.about(pkg); got != want {
			t.Errorf("%s: %q, want %q", pkg, got, want)
		}
	}
	if got := o.about("m/d"); !strings.Contains(got, "undefined: x") || !strings.Contains(got, "c says") {
		t.Errorf("m/d: %q", got)
	}
}

func TestClipKeepsBothEndsAndCounts(t *testing.T) {
	var c clip
	total := 0
	for i := range 10_000 {
		l := fmt.Sprintf("line %d é\n", i)
		total += len(l)
		c.add(l)
	}
	s := c.String()
	if !strings.HasPrefix(s, "line 0 é\n") || !strings.HasSuffix(s, "line 9999 é\n") || len(s) > 2*clipEnd+100 || !utf8.ValidString(s) {
		t.Fatalf("%d bytes: %.60q ... %q", len(s), s, s[len(s)-30:])
	}
	if want := fmt.Sprintf("(%d bytes left out)", total-len(c.head)-len(c.tail)); !strings.Contains(s, want) {
		t.Errorf("does not say %q", want)
	}
	var one clip
	one.add(strings.Repeat("é", 20_000)) // no line to cut at
	if s := one.String(); !utf8.ValidString(s) || len(s) > 2*clipEnd {
		t.Errorf("%d bytes, valid %v", len(s), utf8.ValidString(s))
	}
}

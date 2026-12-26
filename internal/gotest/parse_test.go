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

// Package gotest runs `go test` commands and reads their results.
package gotest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// Outcome of one test in one run.
type Outcome string

const (
	Pass Outcome = "pass"
	Fail Outcome = "fail"
	Skip Outcome = "skip"
)

// PkgRun is what one `go test -json` run reported for one package directory.
type PkgRun struct {
	Ended    bool               // go test said how the package as a whole went
	Failed   bool               // the package line said fail (any reason)
	Results  map[string]Outcome // top-level test -> outcome; a failed subtest fails its parent
	InFlight []string           // top-level tests that had started and were neither paused nor finished at the end
	// Output is what each top-level test printed, its subtests included, and
	// PkgOutput what the package printed outside any test. Both are shortened.
	Output    map[string]string
	PkgOutput string
	// BuildFailed says that the package, or one it needs, does not build (or fails
	// go vet's checks); BuildOutput is what the compiler said. Before Go 1.24 it is
	// empty: go test printed that outside its JSON.
	BuildFailed bool
	BuildOutput string
}

type event struct{ Action, Package, Test, Output, ImportPath, FailedBuild string }

// pkgState is what the parser keeps about a package while it reads.
type pkgState struct {
	run     *PkgRun
	tests   map[string]string // full test name -> running|paused|done
	subFail map[string]bool   // top-level tests with a failed subtest
	out     map[string]*clip  // top-level test -> output
	pkgOut  clip
	failed  string // the import path whose build failed
	unbuilt bool   // go test said so in its output, which all versions do
}

// Parse reads `go test -json` output. A line {"Action":"sep"} ends a segment
// (used when tests are rerun one by one in a single container); without it
// there is one segment. Lines that are not JSON are ignored. module is the
// module path; package paths become directories relative to it.
func Parse(r io.Reader, module string) ([]map[string]*PkgRun, error) {
	return parse(r, module, func(string) {})
}

// parse calls ended with the directory of each package whose result it reads.
func parse(r io.Reader, module string, ended func(dir string)) ([]map[string]*PkgRun, error) {
	var segs []map[string]*PkgRun
	var cur map[string]*pkgState
	build := map[string]*clip{} // import path -> compiler output
	finish := func() {
		if cur == nil {
			return
		}
		seg := map[string]*PkgRun{}
		for dir, st := range cur {
			seg[dir] = st.finish(build)
		}
		segs = append(segs, seg)
		cur, build = nil, map[string]*clip{}
	}
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		line = bytes.TrimSpace(line)
		var e event
		if len(line) > 0 && line[0] == '{' && json.Unmarshal(line, &e) == nil {
			switch {
			case e.Action == "sep": // ends a segment, even an empty one
				if cur == nil {
					cur = map[string]*pkgState{}
				}
				finish()
			case e.Action == "build-output":
				add(build, e.ImportPath, e.Output)
			case e.Package != "":
				if cur == nil {
					cur = map[string]*pkgState{}
				}
				dir := relDir(e.Package, module)
				st := cur[dir]
				if st == nil {
					st = &pkgState{run: &PkgRun{Results: map[string]Outcome{}}, tests: map[string]string{}, subFail: map[string]bool{}, out: map[string]*clip{}}
					cur[dir] = st
				}
				st.apply(e)
				if st.run.Ended {
					ended(dir)
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				return segs, err
			}
			break
		}
	}
	finish()
	return segs, nil
}

func (st *pkgState) apply(e event) {
	if e.Action == "output" {
		switch {
		case isFrame(e.Output), e.Test != "" && !strings.Contains(e.Test, "/") && strings.HasPrefix(e.Output, "--- FAIL: "):
		case e.Test == "":
			st.pkgOut.add(e.Output)
			if l := strings.TrimSpace(e.Output); strings.HasPrefix(l, "FAIL\t") && (strings.HasSuffix(l, "[build failed]") || strings.HasSuffix(l, "[setup failed]")) {
				st.unbuilt = true
			}
		default:
			add(st.out, top(e.Test), e.Output)
		}
		return
	}
	if e.Test == "" {
		switch e.Action {
		case "pass", "skip": // skip: it has no test files
			st.run.Failed, st.run.Ended = false, true
		case "fail":
			st.run.Failed, st.run.Ended = true, true
			st.failed = e.FailedBuild
		}
		return
	}
	switch e.Action {
	case "run", "cont":
		st.tests[e.Test] = "running"
	case "pause":
		st.tests[e.Test] = "paused"
	case "pass", "fail", "skip":
		st.tests[e.Test] = "done"
		if !strings.Contains(e.Test, "/") {
			// A name can end twice: with -count, and when the package and its
			// external test package both have it. One failure decides.
			if st.run.Results[e.Test] != Fail {
				st.run.Results[e.Test] = Outcome(e.Action)
			}
		} else if e.Action == "fail" {
			st.subFail[top(e.Test)] = true
		}
	}
}

func (st *pkgState) finish(build map[string]*clip) *PkgRun {
	run := st.run
	for name, s := range st.tests {
		if n := top(name); s == "running" && !slices.Contains(run.InFlight, n) {
			run.InFlight = append(run.InFlight, n)
		}
	}
	for name := range st.subFail {
		run.Results[name] = Fail
	}
	sort.Strings(run.InFlight)
	run.Output = map[string]string{}
	for name, c := range st.out {
		run.Output[name] = c.String()
	}
	run.PkgOutput = st.pkgOut.String()
	run.BuildFailed = run.Failed && st.unbuilt || st.failed != "" // a test can print such a line too
	if c := build[st.failed]; c != nil {
		run.BuildOutput = c.String()
	}
	return run
}

// isFrame reports lines of go test itself that repeat what the events say. The
// "--- FAIL" lines of subtests stay: they name the one that failed.
func isFrame(line string) bool {
	for _, p := range []string{"=== RUN ", "=== PAUSE ", "=== CONT ", "=== NAME ", "--- PASS: ", "--- SKIP: "} {
		if strings.HasPrefix(strings.TrimLeft(line, " "), p) {
			return true
		}
	}
	return false
}

func top(name string) string {
	name, _, _ = strings.Cut(name, "/")
	return name
}

// PkgDir turns the import path of a package or of its external test package
// into a directory relative to the module.
func PkgDir(pkg, module string) string {
	return relDir(strings.TrimSuffix(pkg, "_test"), module)
}

// relDir is PkgDir for a path that names a directory, whose own name may end in
// _test. That is what go test reports.
func relDir(pkg, module string) string {
	switch {
	case pkg == module:
		return "."
	case strings.HasPrefix(pkg, module+"/"):
		return pkg[len(module)+1:]
	}
	return pkg
}

// Single is the outcome of one test that was run alone (-run '^T$') and whether
// it was observed at all.
func Single(run *PkgRun, name string) (Outcome, bool) {
	if run == nil {
		return "", false
	}
	if o, ok := run.Results[name]; ok {
		return o, true
	}
	if slices.Contains(run.InFlight, name) || run.Failed {
		return Fail, true
	}
	return "", false
}

// clipEnd is how many bytes a clip keeps at each end.
const clipEnd = 1_500

// clip keeps the beginning and the end of a text: a panic says what happened at
// its start, a failing assertion at its end.
type clip struct {
	head, tail []byte
	dropped    int
}

func add(m map[string]*clip, key, s string) {
	if m[key] == nil {
		m[key] = &clip{}
	}
	m[key].add(s)
}

func (c *clip) add(s string) {
	if len(c.tail) == 0 && len(c.head)+len(s) <= clipEnd {
		c.head = append(c.head, s...)
		return
	}
	c.tail = append(c.tail, s...)
	if len(c.tail) > 8*clipEnd { // not on every line, so that a long output stays cheap
		c.trim()
	}
}

// trim cuts the tail to size, at the start of a line when there is one.
func (c *clip) trim() {
	n := len(c.tail) - clipEnd
	if n <= 0 {
		return
	}
	if i := bytes.IndexByte(c.tail[n:], '\n'); c.tail[n-1] != '\n' && i >= 0 && n+i+1 < len(c.tail) {
		n += i + 1
	}
	for n < len(c.tail) && !utf8.RuneStart(c.tail[n]) {
		n++
	}
	c.tail = append([]byte(nil), c.tail[n:]...)
	c.dropped += n
}

func (c *clip) String() string {
	c.trim()
	if c.dropped == 0 {
		return string(c.head) + string(c.tail)
	}
	return fmt.Sprintf("%s... (%d bytes left out)\n%s", c.head, c.dropped, c.tail)
}

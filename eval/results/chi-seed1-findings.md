# Findings from the chi evaluation (seed 1)

Hand-written companion to `chi-seed1.md`. Nothing in the CLI was changed or tuned for this evaluation.

## 1. A method value passed to `net/http` hides everything behind it (one targeted miss, no gap)

Breakage 5 (`return routePattern` became `return ""` in `Context.RoutePattern`) fails `TestPattern`, which
the targeted tier does not name and the plan does not warn about (exit 0, no gap). The cause is the
documented limit "callbacks given to code outside the module are not followed", but it reaches further than the
wording suggests: `http.HandlerFunc(m.method)` is the usual way to put a handler into a router, so every
function behind such a `routeHTTP` is invisible to tests that reach it only by serving a request. The plan
lists `routeHTTP` under "Other affected functions" and stops there. The limit is printed under
"Standing limits" but not as a gap, so the metric "unexplained misses" counts it.

Minimal reproduction (a throwaway module; the CLI is run on the working tree after the edit):

```go
// mux.go
package repro

import "net/http"

type Mux struct{ handler http.Handler }

func New() *Mux {
	m := &Mux{}
	m.handler = http.HandlerFunc(m.route) // method value handed to net/http
	return m
}

func (m *Mux) ServeHTTP(w http.ResponseWriter, r *http.Request) { m.handler.ServeHTTP(w, r) }
func (m *Mux) route(w http.ResponseWriter, r *http.Request)     { w.Write([]byte(pattern())) }
func pattern() string                                           { return "/hubs/{id}" }

// mux_test.go: TestServe serves New() with httptest and compares the body with "/hubs/{id}".
```

Commit it, change `pattern` to return `"/hubs/{id}x"`, then run `reverberations plan`: `go test` fails `TestServe`;
the plan says "Result: 1 changed function(s), no gaps", "Targeted tests: none. 1 function(s) reach the
change through calls, but none of them is a test", exit 0. Only the broader tier (`go test .`) finds it.

Consequence for the numbers: the targeted tier missed 1 of 213 failing tests on chi, all of it through this
limit. The two tiers together missed none, but only because chi has two small packages (the root and
`middleware`) and the broader tier selects them whole: 100% of the suite for 17 of 30 breakages.

## 2. ripple's misses on chi: closure names that match no test

ripple-rta missed 8 failing tests, 4 each in breakages 2 and 7 (`TestPattern`, `TestRoutesHidesMountStub`,
`TestMuxComplicatedNotFound`, `TestWalkInlineMiddlewaresAcrossSubrouter`, `TestMuxHandlePatternValidation`,
`TestPathValue`). In every case ripple's raw output names only closures of the test (`TestPattern$1`,
`TestPattern$1$1`), never the test itself, and its `-run` filter is those names joined with `|` (`symbols.RunFilter`;
`runner.go` passes it to `go test -run` as it is). In a regular expression `$` is the end of the text, so
`TestPattern$1` matches nothing: `go test -list 'TestPattern$1|TestPattern$1$1|TestPathValue$1' .` on chi lists no
test, `go test -list 'TestPattern|TestPathValue' .` lists both. ripple's own commands would not run these tests;
the adapter did not cause the misses. ripple-cha, whose graph is larger, named the tests themselves and missed none.

The adapter was also checked as a whole: an independent re-implementation (Python, from ripple's raw `.out`
files and the baseline) gives the same selection as the evaluator for all 60 chi runs.

## 3. What the sample can and cannot say

- 14 of 30 breakages were caught by no test, among them all 7 type breakages. chi has no json/yaml tags, and its
  `embedded-drop` and `field-type` candidates did not compile, so the type category is layout changes (field order,
  `uint8` to `uint16`, `int` to `int64`), `json:"-"` on structs nothing encodes, and a method removed from the
  `Router` interface that no code calls through it. This run says nothing about how the plan traces type changes
  to tests; restic does (`restic-seed1-findings.md`).
- Some uncaught breakages are equivalent mutants, not test gaps: breakage 16 turns `1 << iota` into `2 << iota`,
  which shifts every method bit by one and keeps all relations. The evaluator does not try to detect them.
- In the changed-packages approach 7 of 16 scored breakages miss at least one failing test (45 of 213
  failures): a change in `tree.go` or `context.go` fails tests of package `middleware`, which imports it.
- Six breakages (2, 4, 7, 12, 24, 26) made a test panic, which stopped the other tests of its package. Those
  tests were rerun alone (`tests_rerun_alone` in the JSON, 19 to 123 tests each); none stayed unobserved.
  The suite takes about 30 s unchanged (the first baseline run, 96 s, compiled everything) and up to 287 s
  with the reruns.
- No failing test is out of reach of its change: for every breakage, the package of every failing test depends
  (with its tests, `go list -deps -test`) on the package that was edited. So no failure here is a chance failure
  of an unrelated test.

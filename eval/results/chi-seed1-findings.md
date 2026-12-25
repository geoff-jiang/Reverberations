# Findings from the chi evaluation (seed 1)

Hand-written companion to `chi-seed1.md`. Nothing in the CLI was changed or tuned for this evaluation.

## 1. A method value passed to `net/http` hides everything behind it (one targeted miss, no gap)

Breakage 5 (`return routePattern` became `return ""` in `Context.RoutePattern`) fails `TestPattern`, which
the targeted tier does not name and the plan does not warn about (exit 0, no gap). The cause is the
documented limit "callbacks given to code outside the module are not followed", but its reach is wider than the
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

Consequence for the numbers: the targeted tier missed 1 of 171 failing tests on chi, all of it through this
limit; the two tiers together missed none, but only because chi's root package and `middleware` are small
and the broader tier selects them whole (100% of the suite for 16 of 30 breakages).

## 2. What the sample can and cannot say

- 15 of 30 breakages were caught by no test. All 7 type breakages (field order, added `json:"-"` tags,
  `uint8` to `uint16`) were uncaught, so this run says nothing about how the plan traces type changes to
  tests. Another seed, or type operators that change behaviour (not only layout and encoding), would be
  needed before claiming anything about types.
- Some uncaught breakages are equivalent mutants, not test gaps: breakage 13 turns `1 << iota` into `2 << iota`,
  which shifts every method bit by one and keeps all relations; breakage 27 deletes a `case` whose body is a
  comment. The evaluator does not try to detect them.
- In the changed-packages approach 6 of 15 scored breakages miss at least one failing test (38 of 171
  failures): a change in `tree.go` or `context.go` fails tests of package `middleware`, which imports it.
- Five breakages (2, 4, 7, 9, 30) made a test panic, which stopped the other tests of its package. Those
  tests were rerun alone (`tests_rerun_alone` in the JSON, 19 to 123 tests each); none stayed unobserved.
  The suite takes about 30 s unchanged (the first baseline run, 97 s, compiled everything) and 53 to 194 s
  with the reruns.

## 3. CLI speed on chi (one trivial edit in `mux.go`, same plan every time)

Loaded machine (load average 6 to 7 from other work), 3 runs each, alternating, `reverberations plan --json`:

| Setting | Wall (s) | User (s) | System (s) | Peak memory (MB) |
|---|---|---|---|---|
| as is | 19.4, 20.7, 21.8 (avg 20.6) | 26.7 | 13.0 | 885 |
| `GOGC=off GOMEMLIMIT=6GiB` | 18.2, 18.3, 19.2 (avg 18.6) | 17.3 | 10.6 | 1376 |
| `GOMAXPROCS=4` | 20.2, 20.4, 20.7 (avg 20.4) | 27.2 | 11.8 | 861 |
| `GOMAXPROCS=8` | 18.9, 17.9, 22.3 (avg 19.7) | 26.5 | 12.8 | 898 |

On chi no setting is clearly faster: turning the GC off saves about 10% of wall time and a third of the CPU
time at 55% more memory, which is within the noise of a shared machine. System time is 40 to 50% of user time
even on chi, so the high system time seen on restic is not specific to a large repository. The evaluator
sets only `GOMAXPROCS=8` for the CLI (the machine is shared and limited to about 8 CPUs); the plans were
byte-identical under all four settings. Worth measuring again on restic, where the effect of the GC setting
may be larger.

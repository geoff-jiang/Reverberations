# Faster planning: trial and handoff

Status on 2026-12-26: **a trial, not finished code.** The method works and is measured. It has no tests of its own and no
review. The owner has seen the proposal and has not approved building it yet, so ask before you start.

On this branch the tool behaves as released unless the environment variable `PROTO=rtas` is set.

## The problem

Most of the time of `plan` goes into the call graph of the whole program, libraries included (`vta.CallGraph` over
`cha.CallGraph` in `internal/trace`). For one edit in GitHub CLI: loading 3.5 s, SSA 1.5 s, call graph 9.6 s, the rest 2.1 s.
In restic the call graph alone takes 26.4 of 34.3 s.

## The method (`PROTO=rtas`)

All of it is in `internal/trace/proto.go`, with small hooks in `load.go` and `trace.go`.

1. **Facts.** Build SSA bodies only for the module's own packages. For each function, note what its body names: functions it
   calls, passes or stores; methods of every type it converts to an interface; names of the interface methods it calls; and
   the same for the initial values of the package variables it uses. These are the edges. No VTA, no CHA.
2. **Walk back** from the change over those edges, as today. That finds every candidate test, and too many of them.
3. **Check from the test's side** (`keepReal`, `canReach`). Walk forwards from each candidate. A method only counts when the
   test can create its type *and* something it runs calls a method of that name through an interface, or an interface outside
   the module has a method of that name. Tests that cannot reach the change this way are dropped.

Two details that cost tests when they were missing:

- Go rebuilds some packages for certain tests. Those copies have no body here, so they are linked to the function with the same
  name in the plain package (`twins`).
- What `init` functions do to a package variable belongs to its initial value.

## What was measured

Planning one edit the tool had never seen. One run each, on one quiet 12-core machine with 15 GB.

| | today | trial | peak memory | tests picked |
|---|---|---|---|---|
| GitHub CLI, `references.go` | 16.7 s | 5.0 s | 3.8 to 2.2 GB | 74, 74 |
| GitHub CLI, `ghrepo` | 16.4 s | 5.2 s | | 596, 272 |
| restic | 34.3 s | 4.3 s | 4.7 to 1.9 GB | 349, 268 |
| chi | 4.0 s | 1.7 s | 0.85 to 0.43 GB | 114, 114 |

**88 new random breakages**, made with the sampler in `eval/mutate.go` and seed 2, with the real tests run. They are in
`breakages/`, the result of each one in `results-new.txt`. 35 of them make at least one test fail, 401 tests in total.

| | today | trial |
|---|---|---|
| Breakages where the targeted tier picked no failing test | 2 of 35 | 0 |
| Failing tests missed | 99 of 401 | 70 |
| Tests picked over all 88 | 8,039 | 4,115 |
| Median share picked: chi, restic, GitHub CLI | 39.9, 14.2, 0.3% | 4.2, 10.4, 0.7% |

The trial picks fewer tests in 51 breakages, the same in 24 and more in 13.

Part of the gain in found tests is code that only a library calls back, such as a method given to `http.HandlerFunc`. Today such
calls are not followed and the plan only says so in a note. For an edit in chi's `routeHTTP` today's targeted tier is empty, and the
trial picks 109 tests.

**The 90 saved breakages** of `eval/results`: today misses 4 of 722, the trial 0. The method was tuned on these, so they
prove nothing. They were scored with `PROTO=rta`, which selects by the same rules.

## The one breakage it half misses

GitHub CLI 23 damages data that a package reads in `init`. The package crashes when it loads, and 93 tests fail. Today's
targeted tier picks none of them, the trial 23. The broader tier has all 93, with the reason "has a package-level variable
initializer that reaches a changed function".

So the tool already knows when start-up code reaches the change. Two ways to use that:

- **Proposed:** run one package that loads it without any test, `go test -run '^$' <package>`. On breakage 23 that takes 0.9 s and
  shows the crash. This was tried by hand on that breakage only and is not in the code. It would apply to 13 of the 88.
- Taking every test of those packages adds 36% more tests over all 88.

## Next steps

1. **Close the known hole.** A generic library function can call methods of a type of yours without being handed a value of it.
   The facts do not see that. No breakage so far hit it. Write the failing test first.
2. **Make it real code.** Replace `PROTO` and the ruled out modes with one method, with tests at the same seams as the
   existing ones. See the tests that fail with the trial below.
3. **Add the start-up check** to `run`, and say in the plan why it is there.
4. **Fix the printed path.** It still comes from the walk back, so it names the function that creates a value instead of the one
   that calls its method, and it can use a step that the check from the test's side would reject. Taking the path from the
   forward walk should solve both. Not tried.
5. **Measure again** with a new seed, then have a separate agent review it.
6. **Later: libraries from Go's compiled summaries** (export data) while the module is still read from source. The parts were
   timed with `split/`, not joined up. Estimated totals: GitHub CLI 3.4 s, restic 2.3 s, chi 0.7 s. The first time, Go has to
   make the summaries, up to 26 s. When there are none, fall back to source.
7. **Only if that is still too slow:** plan in the background in the MCP server when files change. Not tried.

## Existing tests under the trial

With `PROTO` unset all tests of the repository pass. With `PROTO=rtas go test -count=1 ./internal/...` these fail. **Keep
`-count=1`:** `go test` does not see that `PROTO` changed and would show the cached results of the other method.

| Test | Why | What to do |
|---|---|---|
| `TestMethodValueGivenToALibraryIsNoted`, `TestFunctionValueWithNoCallFoundIsNoted` | The trial picks the tests that today are only mentioned in a note ("called by code outside the module") | Expect the tests; find a case that still deserves the note |
| `TestInitializerOnlyCallerRecommendsImportersInsteadOfAGap` | The trial picks the test, through the variable's initial value | Expect the test |
| `TestCallThroughInterfaceIsFound`, `TestRemovalBetweenTwoCommitsTracesTheBaseCommit`, `TestRemovedMethodAndFieldAreTracedInTheBaseVersion` | Right tests, other path: it goes through the function that creates the value (`TestRun > Run > New > Save`), not the one that calls the method (`TestRun > Run > Save`) | **Real work**, see next step 4 |
| `TestAnyDifferenceInUnusualModulesLeadsToANewPlan/an_ignored_vendor_directory` | The trial does not look inside libraries, so it picks a test although the library never calls the value it is given | A real loss of precision; decide whether it is acceptable |
| `TestPathDoesNotDependOnEdgeOrder` | Built around an edge that only VTA draws | Write a new case for the new graph |

`TestMCPDisconnect/while_planning` also failed once on a busy machine and passed when run again.

## Ruled out

| Idea | Why |
|---|---|
| Analyze only the edited package again | Type checking all of GitHub CLI's own code takes 0.5 s, so there is little to save |
| Compiled summaries for the module itself (`PROTO=rta`) | Go rebuilds them after an edit: 20 s for an edit deep in GitHub CLI |
| Matching names only, without types | Picks 78% of chi's tests |
| Today's call graph without the libraries (`PROTO=mod`) | Missed 10 of the 722 saved failing tests |
| The facts without the check from the test's side (`PROTO=ref2`) | Picks 68% of chi's tests |

## Running it

Needs the Go version of `go.mod`, Python 3 and network access for the first clone. From the repository root:

```sh
PROTO=rtas LAP=1 REVERBERATIONS_CACHE=off go run ./cmd/reverberations plan   # in any module; LAP prints the steps
python3 trial/faster-planning/trial.py time chi rtas
python3 trial/faster-planning/trial.py saved chi rtas
python3 trial/faster-planning/trial.py new chi 1 5
python3 trial/faster-planning/trial.py start chi
```

- **Set `REVERBERATIONS_CACHE=off`** when you switch methods by hand. A saved plan does not know which method made it.
- **Limit the memory for `new cli`.** Breakage 05 turns a check around, so a loop never ends and fills the memory. On Linux:
  `systemd-run --user --pipe --wait -p MemoryMax=9G -p MemorySwapMax=0 -p OOMPolicy=continue ...`. Only the runaway test is
  then stopped, and it counts as failed.
- `new` runs the whole suite of the project for every breakage: about 30 s each for chi, longer for the others.
- `trial.py` is a tidied version of the scripts behind the numbers above.

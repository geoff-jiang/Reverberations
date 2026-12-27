# Reverberations phase 1 evaluation: chi, restic and GitHub CLI

> This is the first evaluation, of an older version. On new faults that version did worse (87.3% of failing tests selected instead of
> 99.4%). For the current version and 10 repositories, read [REPORT-seed2.md](REPORT-seed2.md).

How often does `reverberations plan` leave out a test that the change makes fail? This report measures it on three
open-source Go repositories with 90 deliberate breakages, and compares the plan with three alternatives: running the
tests of the changed packages only, and [ripple](https://github.com/urechandro/ripple) with each of its two call-graph
methods. The method is in SPEC.md, "Evaluation"; the tables below are generated from the results files
(`go run ./eval -summary chi,restic,cli -seed 1`), and the text around them was written by hand after reading the raw
results.

## Summary

- **The targeted tier missed 4 of 722 failing tests (0.6%), in 2 of 34 caught breakages.** All 4 have one cause, a
  documented limit: a function handed to a library that calls it back (an `http.HandlerFunc` on chi, a gRPC handler on
  GitHub CLI) is not followed, and the plan shows no gap for it. (Since this evaluation the plan names such
  functions in a note; see "After the evaluation".)
- **The targeted and broader tiers together missed none**, but the broader tier is wide on a small repository: it
  selected the whole chi suite for 17 of 30 breakages.
- **ripple missed more and selected more.** With the `cha` method it missed 14 of 722 (1.9%), with `rta` 25 (3.5%),
  while selecting a larger share of the suite than the targeted tier on all three repositories. Running only the
  changed packages missed 459 of 722 (64%).
- **Two more misses were not the tool's:** restic's `TestDownloadTimeout` fails by chance under load (1 in 500 runs on
  the unchanged code) and was charged to every approach in two breakages. The counts above leave it out;
  the generated tables keep it.
- **Most breakages failed no test:** 55 of 90 (56 counting restic's breakage 4, whose only failure was the flaky test),
  among them 19 of 21 type breakages. The sample says little about type
  changes, and every share rests on a few breakages: one breakage holds all of GitHub CLI's misses.

## What was measured

| Repository | Commit | Module analyzed | Tests in the suite (excluded) | Breakages |
|---|---|---|---|---|
| [chi](https://github.com/go-chi/chi) | `7a71d40988a6` | `github.com/go-chi/chi/v5` | 153 (0) | 30 |
| [restic](https://github.com/restic/restic) | `c1812b9fb6f1` | `github.com/restic/restic` | 690 (27) | 30 |
| [GitHub CLI](https://github.com/cli/cli) | `0c8853fe5d5b` | `github.com/cli/cli/v2` (root module only) | 2047 (7) | 30 |

- **Suite.** Each unchanged suite ran 5 times in Docker; a test is in the suite when it passed every time. The
  excluded tests are listed with reasons in each results file (skipped everywhere, or failing in the container for
  reasons outside the code, such as no `fusermount`).
- **Breakages.** Sampled with seed 1, stratified over four categories (function, constant, type, deletion) with
  operators taking turns inside a category, and kept only when every package and test binary still builds. The
  type operators now include ones that change an encoding (`tag-rename`, `tag-omitempty`, `embedded-drop`), because
  all 7 type breakages of the earlier chi trial were behaviour-neutral.
- **Outcome.** For each breakage the whole suite ran once (`go test -json -count=1 -vet=off ./...` in Docker,
  `--network none`, 4 CPUs, 6 GB); tests stopped by a panic were rerun alone. A failing test is one that failed in that run.
- **Approaches.** `targeted`: the tests the plan names. `targeted+broader`: plus every package of the broader tier, whole.
  `changed-packages`: every test in the directories of the edited files. `ripple-cha` and `ripple-rta`: ripple at commit
  `7b51a4d`, `ripple -json -method cha|rta -depth -1`; the tests selected are what its `go test -run` commands would run.
  ripple's README recommends `cha` for CI ("conservative, never misses") and `rta` for precision; both are reported.
- **Scores.** A miss is a failing test an approach did not select. Breakages where no test failed are counted but left
  out of the miss rate. An unexplained miss is a miss in a plan that reported no gap.
- **n = 30 for all three repositories.** The hand-over notes had cut restic and GitHub CLI to 20, because the shared
  machine was overloaded (load average 25 to 90). That was decided before any score was seen; so was the return to 30,
  made when the evaluation restarted on a machine with a load average of about 5, before any restic or GitHub CLI
  breakage had been sampled.
- **Limits raised for load.** Suite 40 min, analysis 90 min, compile check 30 min; a run that hit a limit would be
  repeated up to 3 times and otherwise reported as inconclusive or as a failed analysis. None hit a limit: no failed
  analysis and no inconclusive breakage in any repository.
- **Determinism, and a bug it found.** chi: a second sampling chose the same 30 breakages, and all 30 plans made a
  second time were the same (the plan's own `analysis_ms` left out). GitHub CLI: the first 5 plans, made again, were the
  same. restic: 4 of the first 5 plans differed. They named the same tests, but printed a different call path beside
  some of them (a path through another, equally short chain of callers). That broke SPEC.md's rule that output is
  deterministic, and was fixed in PR #27 (ties between a function, its closures and its test-build copy were ordered by
  map iteration).
- **Which tool made which results.** The fix changes which of several equally short paths is printed, never which
  tests are selected, and the scores depend only on the selection. So restic and GitHub CLI were not planned again in
  full: their results come from the tool before the fix (commit `bfd0fbe`, recorded in the results files, and restic's
  file still shows the failed check). chi was planned again with the fixed tool (`8e8279c`), with identical scores.
  The fix was checked on breakages 1 to 5 of restic and of GitHub CLI: planned twice each with the fixed tool, the two
  outputs were identical in all 10, and each selects the same targeted tests and broader packages as the plan the
  scores were made from.

## Results

Missed failing tests leave out restic's flaky `TestDownloadTimeout` (two failures, see below); the generated tables
further down keep it.

| Approach | chi | restic | GitHub CLI | All three | Breakages with a miss |
|---|---|---|---|---|---|
| targeted | 1 of 213 | 0 of 477 | 3 of 32 | 4 of 722 (0.6%) | 2 of 34 |
| targeted+broader | 0 of 213 | 0 of 477 | 0 of 32 | 0 of 722 | 0 of 34 |
| changed-packages | 45 of 213 | 396 of 477 | 18 of 32 | 459 of 722 (64%) | 15 of 34 |
| ripple-cha | 0 of 213 | 14 of 477 | 0 of 32 | 14 of 722 (1.9%) | 2 of 34 |
| ripple-rta | 8 of 213 | 14 of 477 | 3 of 32 | 25 of 722 (3.5%) | 5 of 34 |

Share of the suite selected, median over the 30 breakages of each repository:

| Approach | chi (153 tests) | restic (690) | GitHub CLI (2047) |
|---|---|---|---|
| targeted | 41.8% | 15.7% | 0.4% |
| targeted+broader | 100.0% | 38.6% | 3.3% |
| changed-packages | 37.9% | 6.3% | 0.3% |
| ripple-cha | 80.4% | 66.8% | 3.6% |
| ripple-rta | 62.1% | 66.8% | 3.3% |

Read the two tables together: a low miss count is only worth something with a small selection. On chi the broader
tier reaches zero misses by selecting everything; on restic and GitHub CLI the targeted tier misses nothing (restic) or
3 tests (GitHub CLI) while selecting less than ripple.

### Generated tables

### Breakages and outcomes

| Repository | Tests in the suite | Breakages | A test failed (scored) | No test failed (uncaught) | CLI analysis failed | Inconclusive | Failing tests, summed |
|---|---|---|---|---|---|---|---|
| chi | 153 | 30 | 16 | 14 | 0 | 0 | 213 |
| restic | 690 | 30 | 9 | 21 | 0 | 0 | 479 |
| cli | 2047 | 30 | 10 | 20 | 0 | 0 | 32 |

### Metrics per repository and approach

| Repository | Approach | Missed failures | Breakages with any miss | Suite selected, median | Suite selected, mean | Unexplained misses | Analysis failed | Analysis time, median (max) | Peak memory, median (max) |
|---|---|---|---|---|---|---|---|---|---|
| chi | targeted | 1 of 213 (0.5%) | 1 of 16 | 41.8% | 51.1% | 1 | 0 | 33 s (47 s) | 0.9 GB (0.9 GB) |
| chi | targeted+broader | 0 of 213 (0.0%) | 0 of 16 | 100.0% | 83.6% | 0 | 0 | 33 s (47 s) | 0.9 GB (0.9 GB) |
| chi | changed-packages | 45 of 213 (21.1%) | 7 of 16 | 37.9% | 48.4% | n/a | 0 | - |
| chi | ripple-cha | 0 of 213 (0.0%) | 0 of 16 | 80.4% | 75.1% | n/a | 0 | 55 s (381 s) | 1.4 GB (1.4 GB) |
| chi | ripple-rta | 8 of 213 (3.8%) | 2 of 16 | 62.1% | 71.2% | n/a | 0 | 53 s (2672 s) | 1.4 GB (1.4 GB) |
| restic | targeted | 2 of 479 (0.4%) | 2 of 9 | 15.7% | 23.5% | 2 | 0 | 123 s (187 s) | 4.4 GB (4.7 GB) |
| restic | targeted+broader | 2 of 479 (0.4%) | 2 of 9 | 38.6% | 38.4% | 2 | 0 | 123 s (187 s) | 4.4 GB (4.7 GB) |
| restic | changed-packages | 398 of 479 (83.1%) | 7 of 9 | 6.3% | 8.2% | n/a | 0 | - |
| restic | ripple-cha | 16 of 479 (3.3%) | 4 of 9 | 66.8% | 44.8% | n/a | 0 | 42 s (90 s) | 3.4 GB (3.5 GB) |
| restic | ripple-rta | 16 of 479 (3.3%) | 4 of 9 | 66.8% | 44.8% | n/a | 0 | 36 s (72 s) | 3.1 GB (3.2 GB) |
| cli | targeted | 3 of 32 (9.4%) | 1 of 10 | 0.4% | 3.0% | 3 | 0 | 50 s (91 s) | 3.5 GB (3.8 GB) |
| cli | targeted+broader | 0 of 32 (0.0%) | 0 of 10 | 3.3% | 9.8% | 0 | 0 | 50 s (91 s) | 3.5 GB (3.8 GB) |
| cli | changed-packages | 18 of 32 (56.2%) | 3 of 10 | 0.3% | 0.9% | n/a | 0 | - |
| cli | ripple-cha | 0 of 32 (0.0%) | 0 of 10 | 3.6% | 11.0% | n/a | 0 | 41 s (84 s) | 4.0 GB (4.1 GB) |
| cli | ripple-rta | 3 of 32 (9.4%) | 1 of 10 | 3.3% | 10.7% | n/a | 0 | 46 s (120 s) | 4.0 GB (4.1 GB) |

### Missed failing tests by category of breakage

Each cell: missed failing tests / failing tests, over the breakages of that category where a test failed.

| Repository | Category | Breakages (scored) | Targeted | Targeted+broader | Changed pkgs | ripple-cha | ripple-rta |
|---|---|---|---|---|---|---|---|
| chi | function | 8 (7) | 1 / 138 | 0 / 138 | 33 / 138 | 0 / 138 | 8 / 138 |
| chi | constant | 8 (4) | 0 / 18 | 0 / 18 | 0 / 18 | 0 / 18 | 0 / 18 |
| chi | type | 7 (0) | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 |
| chi | deletion | 7 (5) | 0 / 57 | 0 / 57 | 12 / 57 | 0 / 57 | 0 / 57 |
| restic | function | 8 (4) | 1 / 262 | 1 / 262 | 218 / 262 | 15 / 262 | 15 / 262 |
| restic | constant | 8 (3) | 1 / 209 | 1 / 209 | 178 / 209 | 1 / 209 | 1 / 209 |
| restic | type | 7 (2) | 0 / 8 | 0 / 8 | 2 / 8 | 0 / 8 | 0 / 8 |
| restic | deletion | 7 (0) | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 |
| cli | function | 8 (6) | 3 / 28 | 0 / 28 | 18 / 28 | 0 / 28 | 3 / 28 |
| cli | constant | 8 (2) | 0 / 2 | 0 / 2 | 0 / 2 | 0 / 2 | 0 / 2 |
| cli | type | 7 (0) | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 |
| cli | deletion | 7 (2) | 0 / 2 | 0 / 2 | 0 / 2 | 0 / 2 | 0 / 2 |

### Per breakage: how many breakages each approach missed something on, and how concentrated the misses are

For each approach: breakages with any miss, the largest number of missed tests in one breakage, and the breakages that hold the misses (`id: missed`; at most 8, most first).

| Repository | Approach | Breakages with a miss | Largest single breakage | Breakages (missed tests) |
|---|---|---|---|---|
| chi | targeted | 1 of 16 | 1 | 5: 1 |
| chi | targeted+broader | 0 of 16 | 0 |  |
| chi | changed-packages | 7 of 16 | 10 | 2: 10, 7: 9, 24: 8, 8: 7, 1: 6, 25: 4, 5: 1 |
| chi | ripple-cha | 0 of 16 | 0 |  |
| chi | ripple-rta | 2 of 16 | 4 | 2: 4, 7: 4 |
| restic | targeted | 2 of 9 | 1 | 4: 1, 16: 1 |
| restic | targeted+broader | 2 of 9 | 1 | 4: 1, 16: 1 |
| restic | changed-packages | 7 of 9 | 177 | 11: 177, 1: 143, 7: 74, 4: 1, 16: 1, 18: 1, 23: 1 |
| restic | ripple-cha | 4 of 9 | 13 | 1: 13, 4: 1, 7: 1, 16: 1 |
| restic | ripple-rta | 4 of 9 | 13 | 1: 13, 4: 1, 7: 1, 16: 1 |
| cli | targeted | 1 of 10 | 3 | 7: 3 |
| cli | targeted+broader | 0 of 10 | 0 |  |
| cli | changed-packages | 3 of 10 | 8 | 6: 8, 5: 7, 7: 3 |
| cli | ripple-cha | 0 of 10 | 0 |  |
| cli | ripple-rta | 1 of 10 | 3 | 7: 3 |

### How much of the suite each approach selected when it selected everything

Breakages (of those with a selection) where the approach selected the whole suite, or no test at all.

| Repository | Approach | Whole suite | No test |
|---|---|---|---|
| chi | targeted | 0 of 30 | 1 |
| chi | targeted+broader | 17 of 30 | 0 |
| chi | changed-packages | 0 of 30 | 0 |
| chi | ripple-cha | 5 of 30 | 0 |
| chi | ripple-rta | 5 of 30 | 0 |
| restic | targeted | 0 of 30 | 3 |
| restic | targeted+broader | 0 of 30 | 2 |
| restic | changed-packages | 0 of 30 | 3 |
| restic | ripple-cha | 0 of 30 | 3 |
| restic | ripple-rta | 0 of 30 | 3 |
| cli | targeted | 0 of 30 | 3 |
| cli | targeted+broader | 0 of 30 | 0 |
| cli | changed-packages | 0 of 30 | 4 |
| cli | ripple-cha | 0 of 30 | 0 |
| cli | ripple-rta | 0 of 30 | 1 |

## Every miss of the plan, by cause

**A function handed to code outside the module is not followed (4 failing tests, 2 breakages, no gap shown).**
The plan traces calls only through the analyzed module (SPEC.md: paths through the standard library connect
unrelated code). When a function is handed to a library that calls it back, the path ends at the library.

- chi breakage 5 (`Context.RoutePattern` returns `""`): `TestPattern` serves a request; `Mux.routeHTTP` reads the route
  pattern, and the mux hands `routeHTTP` to `net/http` as `http.HandlerFunc(mx.routeHTTP)`. The plan lists `routeHTTP`
  as affected and stops ([chi findings](chi-seed1-findings.md), with a minimal reproduction).
- GitHub CLI breakage 7 (a generated gRPC mock method panics): three `TestRebuildContainer*` tests register the mock
  with a gRPC server and call it over TCP; gRPC calls the handler stored in the service descriptor, the handler calls
  the mock. The plan lists the handler as affected and stops ([GitHub CLI findings](cli-seed1-findings.md)).

The limit is listed under "Standing limits" in every plan, and the broader tier caught all 4. But the plan reports no
gap, so the misses count as unexplained. Both cases are common Go patterns (HTTP handlers, gRPC services); a gap for
"an affected function is handed to code outside the module" would turn them into explained misses.

**A flaky test (2 failing tests, 2 breakages, every approach alike).** restic's `internal/backend::TestDownloadTimeout`
gives a local server 25 ms; it failed once in 500 runs on the unchanged commit, and neither change can reach its package
([restic findings](restic-seed1-findings.md)). A check over all 724 failing tests (does the test's package depend on the
edited package, with its tests?) found no other failure out of reach of its change.

## ripple's misses and strengths

Every ripple miss was checked against its raw output; the adapter that turns ripple's output into a selection was
re-implemented independently and agrees on all 60 chi runs. The causes:

- **Closure names that match no test (chi, `rta`, 8 tests).** ripple names closures of a test (`TestPattern$1`) instead
  of the test, and its `-run` filter is those names joined with `|`; `$` ends a regular expression, so nothing runs.
  `go test -list` confirms it.
- **A helper whose name starts with `Test` ends the walk (restic, both methods, 14 tests).** restic's tests pass their
  body to `repository.TestAllVersions(t, testX)`, a helper in a non-test file. ripple stops at `TestAllVersions` as if
  it were the test and runs `-run ...|TestAllVersions|...`, which matches no test. The plan's path goes through it.
- **No affected package (GitHub CLI breakage 7, `rta`, 3 tests).** The same gRPC case as the plan's misses: `rta`
  reported nothing affected; `cha` listed the package and the tests.

Where ripple is stronger: `cha` selected the tests behind both callbacks into libraries (chi breakage 5, GitHub CLI
breakage 7) that the targeted tier missed; its graph is built over the whole program, dependencies included, and
resolves every interface call to every matching method. It pays
for that in selection size: 80% of chi's suite and 67% of restic's at the median.

## Cost

Time and memory are context, not a success criterion (SPEC.md). Both tools only analyze; neither runs a test.

**Controlled comparison.** One breakage per repository (breakage 1), each tool 3 times, alternating, one process at a
time, same environment (`GOMAXPROCS=8`, no network), the fixed tool. The machine was shared and not idle (load average
2 to 5 before each run), so read these as "under light load". Median of 3:

| Repository | Tool | Wall | User + system CPU | Peak memory |
|---|---|---|---|---|
| chi | Reverberations | 40 s | 37 s | 0.9 GB |
| chi | ripple-cha | 56 s | 56 s | 1.4 GB |
| chi | ripple-rta | 55 s | 56 s | 1.4 GB |
| restic | Reverberations | 184 s | 275 s | 4.4 GB |
| restic | ripple-cha | 71 s | 152 s | 3.4 GB |
| restic | ripple-rta | 63 s | 127 s | 3.1 GB |
| GitHub CLI | Reverberations | 107 s | 180 s | 3.7 GB |
| GitHub CLI | ripple-cha | 106 s | 175 s | 4.1 GB |
| GitHub CLI | ripple-rta | 113 s | 176 s | 4.0 GB |

Reverberations is faster than ripple on chi, about the same on GitHub CLI, and 2.5 to 3 times slower on restic, where
it also needs about 1 GB more memory. The raw runs are in `timing-seed1.txt`.

**Times in the generated tables** are medians over the 30 evaluation runs and were taken under varying load from other
users (load average 3 to 21; chi's ripple runs at 25 to 90, hence a maximum of 2672 s). Do not compare tools with them.
The suites themselves take about 30 s (chi), 60 s (restic) and 3 minutes (GitHub CLI) unchanged, so on restic and GitHub
CLI an analysis costs as much as, or more than, the whole suite it selects from: with these suites the plan saves
attention (which tests matter, and why), not time.

## Limits

- Deliberate breakages may not resemble real bugs. Small edits that compile are easy to sample, but real changes are
  larger and touch several declarations.
- The results apply only to these three repositories at these commits, and to these 90 breakages (seed 1). A second
  seed was not run.
- The samples are small and the misses cluster: 34 breakages failed a test, 4 misses of the plan come from 2 of them,
  and three restic breakages hold 463 of restic's 479 failing tests. Percentages move by several points with one
  breakage; the counts are the result.
- 55 of 90 breakages failed no test (56 without the flaky test), including 19 of 21 type breakages (restic's two dropped `omitempty` tags were
  caught). Some are equivalent mutants; the evaluator does not detect them.
- `targeted+broader` can be perfect by selecting everything: it selected the whole chi suite for 17 of 30 breakages.
  Read its miss count with its selection size.
- Each suite ran once per breakage. A test that fails by chance counts as a failing test until someone checks it; only
  failures out of reach of their change were checked systematically.
- Timings were taken on a shared machine; see Cost.

## Proposed targets (for the maintainer to accept)

SPEC.md asks for numerical targets set from this baseline. These are proposals, not commitments; none is accepted yet.

| # | Proposal | Today |
|---|---|---|
| 1 | Both tiers together miss no failing test on these three repositories, at the same seed (proven-flaky tests aside). | 0 of 722 |
| 2 | The targeted tier misses at most 1% of failing tests across the three repositories. | 0.6% (4 of 722) |
| 3 | Unexplained misses: 0. Every miss of the targeted tier happens in a plan that reports a gap for it. | 4 (all through the callback limit). They are now announced in a note, which is not a gap |
| 4 | The targeted tier selects at most half of the suite at the median on each repository. | 42%, 16%, 0.4% |
| 5 | Plans are deterministic: a second run gives the same plan for every breakage checked. | Before the fix 36 of 40 (restic 1 of 5); after it 40 of 40 (chi 30, restic 5, GitHub CLI 5) |

Target 3 was not met by the evaluated version, and the tool still does not meet it as worded: the misses are now
announced, but in a note, not a gap (next section). If notes are to count, the target should read "every miss of the
targeted tier happens in a plan that reports a gap or a note for it"; the evaluator does not record notes yet.
Analysis time and memory stay context, as SPEC.md says.

## After the evaluation: a note for functions called from outside the module

Issue #30 added a note (`outside_caller`) for a function on the way to the change that code outside the module calls,
or whose value is used while no call of it is found. It was first built as a gap, measured, and then made a note
because it is raised far more often than a test is missed. A note leaves the result and the exit code alone. The plans
select the same tests as before. The results files and the tables above were not regenerated: they describe the
version that was evaluated.

The stored breakages were applied again by hand (the `diff` field of the results files, on the pinned commits) and
planned once with the gap version: all 30 of chi, and the caught ones of GitHub CLI (10) and restic (9). The uncaught
breakages of GitHub CLI and restic were not planned again. The note version reports the same functions.

| Repository | Plans made again | Plans with the note | Of those, plans that missed a test | Same number of targeted tests as scored |
|---|---|---|---|---|
| chi | 30 (16 caught, 14 uncaught) | 13 (8 caught, 5 uncaught) | 1 (breakage 5) | 30 of 30 |
| GitHub CLI | 10 caught | 1 | 1 (breakage 7) | 10 of 10 |
| restic | 9 caught | 8 | 0 (two hold only the flaky `TestDownloadTimeout`) | 9 of 9 |

- **Both misses are now announced.** chi breakage 5 names `(*Mux).routeHTTP`, called by `net/http`; GitHub CLI
  breakage 7 names `_CodespaceHost_RebuildContainerAsync_Handler`, called by `google.golang.org/grpc`.
- **It is raised far more often than a test is missed.** Of the 35 caught breakages planned again, 17 show it and 2
  of those missed a test. On chi almost every change reaches `routeHTTP`; on restic most reach the FUSE directory
  methods (`Lookup`, `ReadDirAll`), which the `fuse` library calls, or a `Write` method that standard library code
  calls through `io.Writer`. One restic plan lists 13.
- **Why a note.** As a gap it would mark about half of the chi and restic plans incomplete (exit 3), and "no gaps"
  would stop telling plans apart. As a note it is printed with the function and the calling package, and the exit
  code keeps its meaning. The price: a script that reads only the exit code does not see it.
- Not measured: how often it is raised on the 41 uncaught breakages of restic and GitHub CLI, and whether a second
  run gives the same notes (they are sorted and built from the same walk as the paths, and the tests of the tool
  pass, but no repeat run was made on these repositories).

## Reproduce

Needs Linux, Docker, git, network (to clone and fetch modules), Go 1.27.3 on the host (`GOTOOLCHAIN=local`), and
about 16 GB of RAM. Run from the root of this repository, one evaluation at a time:

```
export GOTOOLCHAIN=local
go build -o /tmp/rv-eval ./eval
W=$HOME/eval-work
/tmp/rv-eval -repo chi    -seed 1 -n 30 -work $W -out eval/results -verify
/tmp/rv-eval -repo restic -seed 1 -n 30 -work $W -out eval/results
/tmp/rv-eval -repo cli    -seed 1 -n 30 -work $W -out eval/results
/tmp/rv-eval -repo restic -seed 1 -n 30 -work $W -out eval/results -verify -verify-n 5
/tmp/rv-eval -repo cli    -seed 1 -n 30 -work $W -out eval/results -verify -verify-n 5
/tmp/rv-eval -summary chi,restic,cli -seed 1 -out eval/results
```

The runs are resumable. A fresh run plans every breakage with the current (fixed) tool, so its paths, and restic's determinism line, will differ
from the committed files; the scores should not. On the machine used, the whole sequence took about 8.5 hours, most of it GitHub CLI's
compile checks during sampling (about 3 minutes each) and restic's suites with reruns. The hand-written files are
`<repo>-seed1-causes.json` (the cause of each miss, read by the evaluator), `<repo>-seed1-findings.md` and this report.

## Files

- [chi-seed1.md](chi-seed1.md), [restic-seed1.md](restic-seed1.md), [cli-seed1.md](cli-seed1.md): per repository,
  every breakage with its diff summary, outcome and selections; the `.json` files hold the same data.
- [chi-seed1-findings.md](chi-seed1-findings.md), [restic-seed1-findings.md](restic-seed1-findings.md),
  [cli-seed1-findings.md](cli-seed1-findings.md): the investigations behind the causes.

## After the evaluation: a new way of tracing

The first version built a call graph of the whole program, libraries included (Variable Type Analysis). The current one reads only the
module's own functions and checks every test from its own side ([docs/reference.md](../../docs/reference.md#how-a-test-is-tied-to-a-change)).
The results files and the tables above describe the first version and were not regenerated.

**Time and memory** for one edit, median of 3 runs each, taken in turns, on one 4-core cloud machine with 16 GB (2026-12-27), no saved plan:

| Repository | First version | Current | | Peak memory |
|---|---|---|---|---|
| chi | 3.0 s | 1.2 s | 2.5x | 0.9 to 0.5 GB |
| restic | 26.3 s | 3.7 s | 7.1x | 5.0 to 1.8 GB |
| GitHub CLI | 15.1 s | 4.1 s | 3.7x | 3.9 to 2.0 GB |
| go-ethereum | 26.0 s | 7.1 s | 3.7x | 6.5 to 3.7 GB |

On Hugo the first version ran out of memory. The current one (cd1d4da) finished all 60 real commits it was tried on: median 25.4 s, 95th
percentile 51 s, highest peak 11.6 GB. The commit before it, 6281465, had run out of memory on 4 of them.

**300 real commits** of chi, restic, GitHub CLI, go-ethereum and Caddy, on commit cd1d4da of the branch against ae4772b: the median plan went
from 18.3 s to 4.0 s and the 95th percentile from 55.1 s to 11.1 s. The median commit is 3.3 times faster.

**The 90 stored breakages**, planned again and compared with the stored failing tests:

| | First version | Current |
|---|---|---|
| Failing tests missed | 4 of 722 | 0 of 722 |
| Tests picked over all 90 | 9,242 | 5,112 |
| Median share picked: chi, restic, GitHub CLI | 42%, 16%, 0.4% | 23%, 12%, 0.4% |

The method was developed on these breakages, so they prove little about others.

**88 newer breakages** (seed 2, on the branch `faster-planning-trial`), 35 of which make 401 tests fail:

| | First version | Current |
|---|---|---|
| Failing tests missed | 99 of 401 | 83 of 401 |
| Breakages with a failing test and none targeted | 2 of 35 | 0 |
| Tests picked over all 88 | 8,039 | 4,080 |

- All 83 come from GitHub CLI breakage 23, which damages data that a package reads in `init`: the package crashes when it loads. 10 of
  its 93 tests are targeted, so a run shows the crash; the broader tier has all 93.
- The first version's numbers and the count of failing tests are from the trial on another machine. For the current version only the picked
  tests were run again. In restic breakage 24, 152 of them failed where the trial counted 153. Every other test of the packages that
  break was then run alone, and only `TestScannerError` failed, which needs a user who is not root.
- The trial's rules were known when the current version was written, so these are not fully unseen either.

**A miss without a warning.** In go-ethereum 7d452b5, breaking `getPooledBuffer` fails 4 tests of `core/types` that the first version did not
target or mention, because `rlp` makes the values and calls `DecodeRLP` through reflection. All 4 are targeted now, among 896 tests.

**Two corrections after 6281465**, both found by looking at other repositories and commits:

- In restic c1812b9, a wrong value in `testStrings` fails `TestBackend` and `TestSuiteBackendMem`, which the first version targeted and
  6281465 did not: the suite finds its test methods by reflection. Methods that module code finds that way now count as run. Both are
  targeted now, among 13 tests (297 in the first version).
- On Caddy, functions that `init` only registers were taken to run then, which tied unrelated tests to them. On 14 commits the targeted tests
  went from 4,990 to 3,434.

The tests picked for the 178 breakages above are the same as before the corrections, but for 2 more on restic. On go-ethereum the first
correction adds tests: 77 more on one of 10 commits, 38 on the other nine together. The 77 start a node whose RPC server
  finds the changed API method by reflection. A tighter rule, which looks at the values that can reach reflection, was tried: it drops 34 of
  the 38 and none of the 77, and was left out as not worth its size.

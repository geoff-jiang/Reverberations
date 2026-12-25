# Findings from the restic evaluation (seed 1)

Hand-written companion to `restic-seed1.md`. Nothing in the CLI was changed or tuned for this evaluation.

## 1. Both misses of the plan are one flaky test, not the breakage

The targeted tier (and the two tiers together) missed `internal/backend::TestDownloadTimeout` in breakages 4 and 16,
in plans with no gap. It is the only failing test of breakage 4 and one of two in breakage 16. It is not caused by
either change:

- Breakage 4 edits `cmd/restic`, a `main` package, which nothing imports; breakage 16 edits a `var` in `internal/ui`.
  `go list -deps -test ./internal/backend` lists neither package.
- The test (`internal/backend/watchdog_roundtriper_test.go:172`) gives a local HTTP server 25 ms before the watchdog
  cancels the request. On a loaded machine the first bytes can take longer, and `RoundTrip` fails with
  `request timeout` at line 198.
- On the unchanged restic commit, in the evaluation image (`--cpus 2`, no network),
  `go test -count=500 -run '^TestDownloadTimeout$' ./internal/backend` failed once in 500 runs, at the same line
  with the same message.

It passed all 5 baseline runs, so the baseline kept it. Every approach is charged the same miss; the generated
tables keep it, `REPORT.md` gives the numbers without it. Without it, 8 breakages are scored (breakage 4 has no
failing test left), with 477 failing tests:

| Approach | Missed | Breakages with a miss |
|---|---|---|
| targeted | 0 of 477 | 0 of 8 |
| targeted+broader | 0 of 477 | 0 of 8 |
| changed-packages | 396 of 477 (83.0%) | 5 of 8 |
| ripple-cha | 14 of 477 (2.9%) | 2 of 8 |
| ripple-rta | 14 of 477 (2.9%) | 2 of 8 |

A check over every failing test of the run (is the edited package among the test package's dependencies, with
its tests?) found no other failure out of reach of its change.

## 2. ripple's misses: a helper named `Test...` ends its walk

Apart from the flaky test, ripple (both methods) missed 13 failing tests in breakage 1 (the body of
`Repository.blobBufferCapacity` replaced by a panic) and 1 in breakage 7 (`internal/data::TestLoadTree`). Twelve
of the 14 have a body of one line, `repository.TestAllVersions(t, testX)`: the test passes its real body as a function
value to a helper in a non-test file (`internal/repository/testing.go`) whose name starts with `Test`. ripple's
raw output names `TestAllVersions` and `TestAllVersions$1` as the tests reached and none of their callers, and
its `-run` filter (`...|TestAllVersions|...`) runs no test of that name, because there is none. The 14th,
`FuzzSaveLoadBlob`, passes its body to `f.Fuzz` as a closure and is not named either. These are ripple's own
selections; the adapter reproduces what its `go test -run` commands would run.

The plan caught all 14. Its path for `TestLoadBlob` is `TestLoadBlob` → `TestAllVersions` → `testLoadBlob` →
`(*Repository).WithBlobUploader` → `(*Repository).blobBufferCapacity`: it follows the function value passed to the helper.

## 3. Type breakages now fail tests

Unlike chi, restic has encoding tags. 2 of 7 type breakages were caught, both `tag-omitempty` on `data.Node`
(breakages 18, 23: `Group` and `Device` lose `omitempty`). A tree's ID is the hash of its JSON, so 4 tests that
compare tree IDs fail; the plan selected them, and so did ripple. The rename of the `hostname` key of `Lock`
(breakage 19), two `json:"-"` tags, a field swap and `int` to `int64` failed no test.

## 4. What the sample can and cannot say

- 21 of 30 breakages were caught by no test (22 without the flaky test), among them all 7 deletions. Several sit in
  code the suite does not exercise here (the Swift and S3 backends, whose tests need the services; release helpers
  under `helpers/`). Some may be equivalent mutants; the evaluator does not try to tell them apart.
- The scored breakages cluster: breakages 1, 7 and 11 (a panic in `blobBufferCapacity` and in `unrollTree`, a
  changed `bloomMask`) hold 463 of the 479 failing tests. The miss shares are dominated by those three.
- In those three a test panicked and stopped its package; 191 to 361 tests were rerun alone, which made the suite
  take 810 to 1413 s instead of about 60 s.
- The baseline excluded 27 tests: 21 skipped in every run (external services, Windows) and 6 that fail in every
  run in the container for reasons outside the code (no `fusermount`, no `python`, chown needs root, a write into
  the read-only source). The list with reasons is in the JSON.
- The plan's selection is larger than on chi in absolute terms but a smaller share: median 15.7% of the suite for
  the targeted tier, against 66.8% for ripple (both methods).

## 5. The determinism check found a bug in the tool (fixed in PR #27)

Of the first 5 plans made a second time, 4 differed (breakages 2 to 5). Each pair named the same targeted tests and
broader packages; the difference was the call path printed beside some of them (1 of 932 paths in breakage 2, 23 of
377 in breakage 4, 46 of 881 in breakage 5), for example `TestBackupWithRelativePath → testRunSnapshots →
withCaptureStdout → …` in one run and `… → runSnapshots → (*SnapshotFilter).FindAll → …` in the other. A function,
its closures and its copy in a package's test build sorted as equals, so the order of the call graph's edges, which
follows map iteration, decided which equally short path was kept. chi and GitHub CLI did not show it.

The results in `restic-seed1.md` come from the tool before the fix, and its determinism line shows the failed check.
With the fixed tool, breakages 1 to 5 were planned twice each: the two outputs were identical, and each selects the
same tests as the plan the scores were made from. The scores do not depend on the printed paths.

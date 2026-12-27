# Protocol of the second evaluation: 10 repositories, 560 faults

Written and committed on 2026-12-27, before the tool was run on any fault or on any of the seven added repositories.
Any later change to these rules is listed under "Changes" with its reason. The method that is not mentioned here is
that of the first evaluation (SPEC.md, "Evaluation", and [results/REPORT.md](results/REPORT.md)).

## Question

How many of the tests that a change makes fail does `reverberations plan` leave out? The first evaluation asked this
with 90 faults in 3 repositories. This one uses new faults only, so nothing the tool was adjusted to is in the sample.

## Repositories

The three of the first evaluation stay, at the same commits. Seven more are taken from the top of GitHub's list of Go
repositories by stars (search `language:go`, 2026-12-27 04:23 UTC), going down the list and taking each repository
that meets all of these conditions:

1. It is not archived, not a fork, and was created before 2022, so that it is an established project.
2. `go.mod` is at the root of the repository.
3. The root module has 5,000 to 400,000 lines of Go outside tests.
4. The unchanged code builds, and every test binary starts (`go test -run '^$' ./...`), in the evaluator's container:
   Go 1.27.5, no network, source mounted read-only, 4 CPUs, 6 GB.
5. The unchanged suite finishes there within 10 minutes and at least 100 tests pass.

| Stars, rank order | Decision |
|---|---|
| avelino/awesome-go | out: 2,490 lines (3) |
| ollama/ollama | out: created 2023 (1) |
| golang/go | out: no root `go.mod` (2) |
| JuliusBrussee/caveman | out: created 2026 (1) |
| kubernetes/kubernetes | out: 1.0 million lines (3) |
| microsoft/TypeScript | out: no root `go.mod` (2) |
| fatedier/frp | out: does not build without generated web assets (4) |
| infiniflow/ragflow | out: created 2023 (1) |
| syncthing/syncthing | out: a package needs generated files, and a `TestMain` writes to the source directory (4) |
| **gohugoio/hugo** | in, `c5ff0aac` |
| **gin-gonic/gin** | in, `83c3daf6` |
| **junegunn/fzf** | in, `ae162b02` |
| **jesseduffield/lazygit** | in, `2edbc5ed` |
| netdata/netdata | out: no root `go.mod` (2) |
| **caddyserver/caddy** | in, `5d7ae8ca` |
| grafana/grafana | out: 647,000 lines (3) |
| **nektos/act** | in, `9ae6f100` |
| moby/moby | out: `TestMain` of its integration tests needs a Docker daemon (4) |
| **prometheus/prometheus** | in, `e3582518` |

Each is pinned at the head of its default branch on that day. A chosen repository is not dropped because of its
results. If one cannot be finished for reasons of infrastructure, the report says so and gives what was measured.

## Faults

- 56 per repository, 14 in each category (function, constant, type, deletion): 560 in all, sampled with **seed 2** by
  the sampler of the first evaluation, unchanged.
- A category that cannot reach its share is reported as short. Nothing fills its place.
- No fault is removed after it was sampled.

## What counts as a failing test

- The whole suite runs once per fault, as before. New: the packages of the failing tests then run twice more on the
  same broken code, and a test counts as failing if it fails again in at least one of the two. In the first evaluation
  a flaky test was found and taken out by hand. This rule replaces that judgement, and it is applied to every failing
  test before any selection is compared with it.
- The result with every first-run failure counted is reported too.

## What is reported

1. **Main number:** failing tests selected by the targeted tier, out of all failing tests, over all 560 faults. When
   the tool gives no plan for a fault (exit 1 or 2, or out of memory), its failing tests count as missed.
2. The same for both tiers together, for changed packages only, and for ripple with `cha` and `rta`, at the commit
   used before. A failed analysis counts as a miss for them as well.
3. The number of faults where at least one test failed, and in how many of them every failing test was selected. One
   fault can fail hundreds of tests, so the main number alone can hide a bad result.
4. The same per repository, and the plain mean over the repositories, so that one repository cannot carry the result.
5. The share of the suite selected, next to every miss count.
6. A cause for every miss of the targeted tier.

The tool is `main` at `ae4772b`, the version of the day the protocol was written. If it is changed because of what is
found here, these results stay as they are and the new version is reported beside them, never instead.

## Changes

- 2026-12-27, before any result of Prometheus existed: `GOWORK=off` for the tests, the tool and ripple. Prometheus has a
  `go.work` file, which would have mixed its nested modules into the root module that is analyzed. None of the other
  nine repositories has one, so nothing changes for them.
- 2026-12-27, before any result was read: the faster planner of pull request #49 is scored on the same faults and
  reported beside `main`, as the last rule above allows. It was developed without these faults.
- 2026-12-27, **after the first results were read** (act, fzf, gin, GitHub CLI, lazygit, restic): a control for tests that
  were run alone. When a panic stops a package, the tests it hid are run one by one. gin's `TestRunQUIC` fails when it
  runs alone on the *unchanged* code too (it gives its server 5 ms to start), and so was counted as failing for four
  faults that cannot touch it. Now every failing test of a fault where tests ran alone is also run alone on the unchanged
  code. If it fails there, and did not fail together with its package on the broken code, it counts as not observed. The
  rule is applied to every fault of every repository and helps every approach alike. The results without it are the
  "first run" figures in each results file.
- 2026-12-27, while Hugo was being measured: changes to how the work is run, not to what is counted. The sampling of Hugo hit the
  6-hour limit of a job, so its compile checks were divided over parallel jobs; the sample is the same by construction, and was the same
  in a trial on chi. The analyses of Hugo need more memory than the machines have, which lost the first runs; they were measured again in
  smaller parts, with 32 GB of swap and a memory limit below the machine's. 2 of Hugo's plans were repeated to check that they come out the same, not 5.
- 2026-12-27, **after results were read**: `cd1d4da`, the final version of pull request #49, is scored beside the two others. Its author had seen
  restic fault 21 and fixed the cause, so its result is not fully independent.
- 2026-12-27, **after results were read**, a correction: "this one uses new faults only" is not true for 90 of the 560, in chi, restic and
  GitHub CLI. 85 were also drawn by the trial of the faster planner, which used the same sampler with seed 2, and 12 are also in the first evaluation.
  So "it was developed without these faults" above is wrong for the 85. No fault is removed. The report gives the results without the 90 as well.

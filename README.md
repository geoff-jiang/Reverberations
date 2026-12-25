# Reverberations

You changed a function. Its own tests pass. Which tests elsewhere might now fail, and why?

Reverberations is a read-only command-line tool for Go. It compares two versions of a module, traces each
change to the tests that reach it, and prints a plan: which tests to run, the path that connects each one
to your edit, and what the analysis could not see.

## Example

A shop has a `pricing` package and a `checkout` package that uses it. You change the member discount from
10% to 20%. The pricing tests still pass, because they only check that a discount exists. But a checkout test now fails.

`reverberations plan` finds it before you run anything (output shortened):

```
Result: 1 changed function(s), no gaps

Changed functions (1):
  example.com/shop/pricing.Discount  pricing/pricing.go:4

Targeted tests: 2 (2 command(s)); recommended, not run
  run `go test ./checkout -run '^(TestTotal)$'` from the repository root (1 test(s))
  run `go test ./pricing -run '^(TestDiscountIsLower)$'` from the repository root (1 test(s))

Targeted tests (2), with call paths:
  example.com/shop/checkout.TestTotal  checkout/checkout_test.go:5
    -> example.com/shop/checkout.Total  checkout/checkout.go:5
    -> example.com/shop/pricing.Discount  pricing/pricing.go:4
```

## Reading a plan

| Part | Meaning |
|---|---|
| **Targeted tests** | A traced path connects the test to your change. Run these first. |
| **Broader tier** | The package imports changed code, but no path was found. Weaker evidence, wider net. |
| **Gaps** | Something changed that the tool could not trace, such as a data file or `go.mod`. Consider the full suite. |
| **Standing limits** | What this kind of analysis never sees, such as calls through reflection. |

A gap means the plan is incomplete, and the exit code says so. A missing test should never look like a clean result.

## Use it

You need Go 1.21 or later; it downloads the Go version this project uses. The module you analyze must need
that Go version or an older one.

```
go install ./cmd/reverberations                  # from a clone of this repository

reverberations plan                              # uncommitted work against HEAD
reverberations plan --base main                  # main against the working tree
reverberations plan --base v1.0 --head v1.1      # two commits
reverberations plan --json                       # the same plan for scripts and coding agents
```

Run it anywhere inside a Go module in a Git repository. It never runs your tests or modifies your files.

| Exit code | Meaning |
|---|---|
| 0 | complete plan, including an empty diff |
| 3 | plan with gaps |
| 1 | no plan could be made |
| 2 | wrong usage |

[docs/reference.md](docs/reference.md) has the exact rules: what counts as a change, how deletions are traced, every kind of gap, and the JSON fields.

## How it works

1. **Map the change.** Git says which lines differ. Go's parser maps them to functions, types, fields,
   constants and variables. Removed code is looked up in the old version.
2. **Build a call graph.** The module is loaded with full type information. Variable Type Analysis works out
   which concrete functions a call through an interface can reach.
3. **Walk backwards.** From each changed function, the tool follows callers until it reaches tests, keeping
   the shortest path. Changed constants, types and fields start from the code that refers to them.
4. **Say what is missing.** Anything that could not be mapped or loaded becomes a gap.

It is thorough rather than fast: it type-checks the module and everything it depends on in every run, which
takes seconds on a small module and minutes on a large one.

## Development

Needs Go 1.21 or later, which downloads the Go version named in `go.mod`. The tool can only analyze modules that need the same Go version or an older one.

```
gofmt -l . && go vet ./... && go test -timeout 30m ./...
```

The whole suite type-checks the standard library for every case and takes several minutes on a laptop
(about 9 minutes on 12 cores), so Go's default 10 minute timeout is too short for `./...`; use
`-run` to select the cases you work on.

Tests run the built CLI against temporary Git repositories (`internal/testrepo`). A test package
must call `testrepo.Main(m)` from `TestMain`.

## Evaluation

The evaluation (SPEC.md, "Evaluation") has three parts: the evaluator in `eval/`, the per-repository results in
`eval/results/`, and the report that reads them: [eval/results/REPORT.md](eval/results/REPORT.md).

```
go run ./eval -repo chi    -seed 1 -n 30
go run ./eval -repo restic -seed 1 -n 30
go run ./eval -repo cli    -seed 1 -n 30
go run ./eval -summary chi,restic,cli -seed 1     # the combined tables of the report, from the results files
```

Each run measures how many failing tests the plan misses on one repository at the commit pinned in the spec
([chi](https://github.com/go-chi/chi), [restic](https://github.com/restic/restic) and the root module of
[GitHub CLI](https://github.com/cli/cli); `repos` in `eval/main.go` has the full hashes) and compares it with
[ripple](https://github.com/urechandro/ripple), built at a pinned commit (`rippleCommit` in `eval/ripple.go`).
It clones the repository into `eval-work/<repo>`, builds the CLI and ripple, runs the unchanged suite 5 times and keeps the
tests that pass every time, samples `-n` small breakages (functions, constants and variables, types, deletions) that
still compile, and for each one runs three stages: the Reverberations plan, both ripple modes, and the whole suite.
It writes `eval/results/<repo>-seed<seed>.json` and `.md`. Needs Docker and network (to clone and fetch
modules); `go test ./...` needs neither.

- All third-party tests and compiled third-party code run in Docker: the image is pinned by digest, tests
  have `--network none`, run as your user rather than root with CPU and memory limits, and see the checkout
  read-only. Only the cache directories under the work directory are writable. Containers are removed after
  each run; nothing else is created. The CLI and ripple only read the code (they type-check it, they never run it):
  they run on the host, without network, on the module cache the container filled.
- The run is resumable and in stages. The baseline, the sampled breakages and every finished stage of every breakage
  are saved under `-work` (default `eval-work`), so an interrupted run continues where it stopped. The suite outcomes and
  ripple's selections do not depend on the CLI; the plans are saved per version of the CLI (a directory named after the
  git trees of `cmd/`, `internal/` and `go.mod`), so after a change to the CLI only the plans are made again.
  `-stages suite,ripple,plan` chooses the stages; the results files are written when all three are complete.
  Delete the work directory to start over; it refuses to mix runs with a different seed, `-n` or commit.
- The same seed and commit give the same breakages and plans. `-verify` samples and plans a second time and
  reports whether they agree (the plan's `analysis_ms` is left out of the comparison); `-verify -verify-n K` plans
  only the first K breakages again and does not repeat the sampling.
- Scoring is a unit of "package directory + top-level test". A test that panics, exits or times out is
  counted as failing, the tests it stopped are rerun alone, and a package that fails without naming a test
  fails as a whole. For ripple the tests it selects are what its `-run` commands would run under the rules of
  `go test` (the filter is an unanchored regular expression; a name such as `TestX$1` matches nothing).
  `go test ./eval` runs the scoring, ripple and sampling tests with hand-computed answers.
- `eval/results/<repo>-seed<seed>-causes.json` holds the investigated cause of each missed failure
  (`"<breakage>:<dir>::<Test>"`); the report marks a miss with no cause as NOT EXPLAINED.

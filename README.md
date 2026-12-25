# Reverberations

Explains which Go tests to run after a change. See [SPEC.md](SPEC.md) for the full design.

Today `reverberations plan` compares uncommitted work (staged, unstaged and untracked) with `HEAD`
and lists the changed functions and methods, then the **affected callers**: every function in the
module that reaches a changed function through calls, at any distance and across packages, each with
its shortest call path (file and line per function; tests are flagged). Calls through interfaces are
followed (Variable Type Analysis); paths run only through module code, never the standard library.
**Targeted tests**: an affected test is targeted when its package imports (test imports included) the
package of the changed function it reaches. The plan prints one `go test <dir> -run '^(TestA|TestB)$'`
command per package directory (an external `p_test` package shares `p`'s) with names anchored, then
every targeted test with its call path; other affected functions come last. Nothing is run. JSON has
`targeted`: `tests` (each with `path`, `command`, `argv`, `run_from`), `commands` (grouped, with
`tests`) and, when a non-empty diff targets nothing, `reason`. `run_from` is relative to the repository
root. The JSON adds `affected_functions` (`is_test`, `path`). Packages that fail to load or type-check,
dependencies included, become gaps; their message says import-connected packages may be missing too.

**Constants, variables, types, struct fields and interface methods.** These are compared one declaration
at a time between base and head (their tokens, so comments and gofmt alignment do not count; struct tags,
values and `//go:` directives do), and each changed one is listed in `changed_declarations` (`kind`
`const`, `var`, `type`, `field` or `method`; fields and methods are named `T.F` and `I.M`). Editing one
constant in a block names that one; in a group that uses `iota` or repeats the previous value, a constant
changes when its effective value does, so inserting a line names the constants after it. `changed_functions`
is unchanged, and the text header counts both. Tracing starts from the functions that refer to the
declaration (one reverse index of every identifier use in the module, built once) and follows references
between declarations: a constant defined from another, a type that embeds or holds another, a variable
initialised from another. A path ends in the changed declaration, shown as a reference rather than a call
(`TestPay -> Total -> refers to const Rate`); in JSON that frame has `kind`. A changed struct field reaches
the code that selects it, uses it as a literal key or builds an unkeyed literal, and code that treats a
value of the type as a whole (conversion, `==`, passed as an interface, so `encoding/json` reads the tags),
but not every function that merely mentions the type. A changed type reaches every function whose
expressions have that type, including type switches, conversions and constraints. A declaration that no
function refers to is not a gap: its package goes to the broader tier with that reason.
`var _ I = T{}` is a compile-time check and names nothing; a `//go:embed` or
`//go:linkname` directive that changes keeps its gap beside the changed variable.

**Broader tier** (text: after the targeted commands; JSON: `broader`): every module directory with tests
(external `p_test` packages count as their directory) whose imports, test imports included, reach a
changed package, plus each changed package's own tests. Each entry has `package`, `reason` (one shortest,
stable import chain; `chain` in JSON), `targeted_tests` (how many of its tests the first tier already
names) and a `go test ./dir` `command`/`argv`/`run_from`. It is the weaker evidence: no call path, so it
also covers tests reached only through callbacks given to code outside the module. Changed `init`
functions, package-level variable initializers that reach a change (also in another package), and
`//go:embed` files are covered by their package and every test package importing it; a changed
`TestMain`, any `_test.go` change, and `testdata` files by that package's own tests only. These are no
longer gaps (testdata and embedded files keep theirs). A Go change that cannot be mapped still keeps
its gap and also brings its package's tier. Test imports belong to their own test
binary only: they do not connect that package's importers.
A module package that is unusable for analysis (no type information, so SSA skipped it) is named in a gap
even when it reports no error itself; each root-cause error is listed once (at most 3 per package),
positioned relative to the repository root, or by package name when the file is in the module or build
cache. If the tool was built with an older Go than the module's selected toolchain, or that toolchain is
unavailable, one gap says which versions are involved and how to fix it.
`limits` in JSON (and "Standing limits" in text) lists what static analysis never sees (reflection,
callbacks through external code, linkname and assembly, other build configurations) and that only the tests
of the analyzed module are considered, not those of other modules that depend on it; it is not a gap and
does not change the exit code.
Tests are what `go test` runs, by the go command's own rules: `Test*`, `Fuzz*` (seed corpus) and `Example*`
with an `// Output:` or `// Unordered output:` comment; benchmarks are never targeted. A call inside a
`t.Run` closure targets the top-level test. A changed or new test function is targeted itself (a one-frame
path), including an edit inside a `t.Run` closure or an Example's output comment. An Example without an
output comment is only compiled by `go test`, so it is not targeted: one that is reached is listed with the
other affected functions, and one that is changed is a `compile_only` gap. A deleted test is never recommended (see Deletions). Suite methods run by reflection
(testify) are not traced to the method.
Packages are loaded whenever a Go package is involved in a change (not for non-Go changes only). Anything it cannot map (non-Go files,
files outside the module, code outside functions that was removed) is listed as a **gap**.

**Deletions.** Deleted lines are mapped with the base version of the file. A line deleted from a function
that is still there makes it a changed function (at its head line), also beside an edit to another
function of the same file. A function, method, type, struct field, interface method, constant or
variable that the base version had and head has not is **removed**: it is listed in `changed_functions` /
`changed_declarations` with `"removed": true`, at the file and line it had in the base version (text:
`(removed; file and line are in the base version)`). This covers deleted files and packages, and renames:
the old name is a removal and the new name a change. A declaration that only moved to another file of its
package is not removed (the file that gained it reports it as changed). Removed code is traced in the
**base version**, which is exported and loaded only when something was removed (the plan needs about
twice the time and, though the head program is released before, more memory then). The tests it finds are
kept only when `go test` still runs them at head: the same package and name, found by the same rules as at
head (build tags, `_test.go` naming, `Test`/`Fuzz`/`Example` rules). A path found in the base version
carries `"base": true` on every frame, its file and line are the base version's, and the text prints
`(base version)` after each frame. A test reached both at head and in the base appears once, with its head
path. A test of the base version that no longer runs at head (deleted, renamed, moved to another package,
turned into a compile-only Example, excluded by a build tag) is never recommended: it is listed in
`targeted.gone` (text: "Tests of the base version that no longer run at head, not recommended"), and when
it was the only one, `targeted.reason` says so. A removed `init` or `TestMain` cannot be traced by name; its
package goes to the broader tier. If the base version does not load or type-check (or needs a newer
toolchain than this tool was built with) that is a gap, prefixed `base version:`, and the head results
are still shown. Only the tests that a base path leads to are listed, not the other functions on that path.

Gaps carry a `kind` in JSON (`module_file`, `non_go_file`, `embedded_file`, `test_data`,
`build_excluded`, `other_module`, `outside_module`, `compile_only`) and a reason with advice:

- Non-Go files are gaps. A file matched by a `//go:embed` pattern (resolved by `go list`) is
  reported as embedded into its package; files under `testdata` name the package whose tests own them.
- Changes to `go.mod`, `go.sum`, `go.work`, `go.work.sum` or `vendor/` add a `full_suite`
  entry to `recommendations`, with `command`, `argv` and `run_from` (a directory relative to the
  repository root).
- Go files the build skips are reported with the reason (cgo-only, GOOS/GOARCH-specific, or
  build tags). The build configuration is what `go env` reports in the module (environment,
  `go env -w`, `-tags` in `GOFLAGS`), not the tool's own.
- Files in a nested or sibling module are reported as belonging to a module that was not analyzed.
- Comments outside functions (license headers, notes between declarations) are not gaps.
  Directives (`//go:build`, `// +build`, `//go:embed`, `//go:generate`, `//go:linkname`, `//line`,
  `//export`, cgo preambles) still are.

```
go run ./cmd/reverberations plan          # text
go run ./cmd/reverberations plan --json   # same plan as JSON (schema_version 1)
go run ./cmd/reverberations plan --base REV            # REV against the working tree
go run ./cmd/reverberations plan --base REV --head REV2  # two commits; uncommitted and untracked work is ignored
```

`--base`/`--head` take any revision Git resolves to a commit and compare the two directly (not from their
merge base). `--head` needs `--base`. `compared` in the plan names the requested revisions and the commits
they resolved to (`base_commit`, and `head_commit` when `--head` is given). With `--head`, everything on the
head side (Go files, module discovery, build configuration, embeds, package loading) reads a temporary
snapshot of the head commit, never your checkout; output paths stay relative to the repository root.
The snapshot is written from the raw committed blobs, not by `git archive` or `checkout`, so
`export-ignore`, `export-subst`, line-ending conversion and smudge filters (which run configured commands)
have no effect. Symlinks and executable bits are kept. Submodules cannot be exported:
inside the analyzed module they are reported as gaps. Git LFS files stay pointers, which does not affect tracing. A submodule outside the module directory that the module reaches through `replace` is not detected.
Temporary copies, including the private index copy, are removed on success, failure, SIGINT and SIGTERM
(exit 130 or 143); a `go` or `git` subprocess already running when SIGTERM arrives is not stopped.

Run it anywhere inside a Go module that is inside a Git repository. File paths in the output are
relative to the repository root. It never modifies the repository.

**The go command cannot write your module files.** Every go command the tool starts, directly or through
`go/packages` (`go list`, `go env`, the embed check, the package-name lookups), is made unable to write
`go.mod`, `go.sum`, `go.work` or `go.work.sum`. `-mod=mod` in `GOFLAGS`, whether it comes from the
environment or from `go env -w`, is replaced by `-mod=readonly`; every other flag (`-modfile`, `-modcacherw`,
`-mod=vendor`, `-tags`) is left as it is. In workspace mode go would write the hashes it needs to
`go.work.sum` whatever `-mod` says, so it works on a private copy of `go.work` and `go.work.sum`, removed
afterwards. A module that only loads when go may edit its `go.mod` (a `replace` without a `require`, say)
therefore shows up as a gap with go's own message: fix the file yourself (`go mod tidy`) and run again.
A bare `-modfile` in `GOFLAGS`, without any `-mod` flag, is rejected by `go/packages` and becomes a gap too.

**Changed imports.** Code whose own lines did not change can still mean something else when the file's
imports did: `import "x/old"` swapped for `import "x/new"` while the code keeps calling `rate.Rate()`,
because both packages are called `rate` (or `gopkg.in/yaml.v3` swapped for another package `yaml`). The
tool asks the go command what an added import's package is called, and the functions and declarations of
that file that use that name count as changed, with no gap. A changed dot or blank import is a gap (the
changed line is outside any function). A package that cannot be named is guessed from its path.

**Function literals in package-level declarations.** A literal in a variable, map, slice or struct at
package level (`var Hook = func() int { return a.F() }`, a table of commands) is followed like any other
caller. In a path it carries the variable's name and the file and line of the literal, never the
compiler's name for it.

**Time in the JSON.** `analysis_ms` (an integer, the milliseconds the analysis took) is the only field that
differs between two runs on the same input. The text carries no time. Compare two JSON plans byte for byte
only after removing that field.

**What Git cannot show.** The change comes from Git, so a file marked `skip-worktree` or `assume-unchanged`
is invisible when its content differs from the index, and so is a file that Git ignores: Git reports no change
for them, and the plan lists no gap for them.

| Exit code | Meaning |
|---|---|
| 0 | complete plan, including an empty diff |
| 3 | plan with gaps |
| 1 | no plan: not a Git repository, not a Go module, no commits yet, a revision that is not a commit, or the plan could not be written to standard output (reported on standard error) |
| 130, 143 | interrupted by SIGINT, SIGTERM |
| 2 | bad usage, including `--head` without `--base` |

Only the plan goes to standard output; errors go to standard error.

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
`eval/results/`, and the report that reads them (not written yet: see [eval/HANDOFF-13.md](eval/HANDOFF-13.md) for the state of the work).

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

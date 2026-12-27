# Reference

The detailed rules behind `reverberations plan`, `reverberations run` and `reverberations mcp`. Start with the [README](../README.md); the design and its reasons are in [SPEC.md](../SPEC.md).

## What a plan contains

`reverberations plan` compares uncommitted work (staged, unstaged and untracked) with `HEAD`
and lists the changed functions and methods, then the **affected callers**: every function in the
module that reaches a changed function through calls, at any distance and across packages, each with
its shortest call path (file and line per function; tests are flagged). Paths run only through module code, never
through a library; [How a test is tied to a change](#how-a-test-is-tied-to-a-change) has the rules.
**Targeted tests**: an affected test is targeted when its package imports (test imports included) the
package of the changed function it reaches. The plan prints one `go test <dir> -run '^(TestA|TestB)$'`
command per package directory (an external `p_test` package shares `p`'s) with names anchored, then
every targeted test with its call path; other affected functions come last. Nothing is run. JSON has
`targeted`: `tests` (each with `path`, `command`, `argv`, `run_from`), `commands` (grouped, with
`tests`) and, when a non-empty diff targets nothing, `reason`. `run_from` is relative to the repository
root. The JSON adds `affected_functions` (`is_test`, `path`). Packages that fail to load or type-check,
dependencies included, become gaps; their message says import-connected packages may be missing too.

## How a test is tied to a change

The bodies of the module's own functions are read, and those of libraries are not. From the change the tool walks back over
everything that may lead to it, and then checks every test it met from the test's side: starting at the test, what can run?

- A function runs when something that runs **names** it: calls it, stores it, or hands it to someone. So a function given to a
  library counts as run by whoever gives it, for example the handler in `http.HandlerFunc(m.route)`.
- A method called through an interface runs when something that runs makes that call **and** something that runs turns a value of
  its type into an interface. A test that saves to memory is not tied to the disk version of the same interface.
- A method that an interface of a library has (`String`, `ServeHTTP`, `UnmarshalJSON`) runs once a value of its type is turned
  into an interface. This includes the types inside the value (fields, elements, map entries), which a library can reach by
  reflection, and type arguments of library functions and types.
- When code in the module asks reflection for methods (`Method`, `MethodByName`), the exported methods of every type whose values
  the test turns into interfaces count as run.
- A package-level variable leads to its initial value, and to the `init` functions, `TestMain` (for the tests of its own directory) and
  other initial values that can change it, such as those that fill a table. In a path it is a frame of kind `var`.
  A function that start-up code only stores or registers does not run then, unless code that runs calls a function value of the same type.
- A test that can start its own test program again also runs the `TestMain` of its directory, which may call the real `main` in that
  process. The signs are `os.Args[0]`, `os.Executable`, `"/proc/self/exe"` and the `Run` functions of
  [testscript](https://pkg.go.dev/github.com/rogpeppe/go-internal/testscript); what is done with the file is not looked at. A string with
  `-test.run=` leads to the tests of the directory that it selects.

A path is a shortest one over these steps. A step to a method is shown from the call through the interface when there is one, and
otherwise from the code that makes the value.

## The summary

`plan --summary` prints the same plan without its call paths, as text or, with `--json`, as JSON. It is made for coding
agents, which cut or refuse long tool results: a full JSON plan can take more than a megabyte, a summary never takes more
than 24,000 bytes. It has the result, what was compared, what changed, the commands of both tiers, the gaps, the notes and the
recommendations. The exit code is the same.

- A list that does not fit is cut, and says how many entries are missing (`omitted`, or `omitted_commands`); `total`
  and `targeted.tests` always count everything. Long reasons are cut and say how many bytes are missing.
- A command is never shortened, because a shorter one would run other tests. One that does not fit is left out and counted.
- `run_from` stands once at the top: every command of a plan runs from the same directory.
- The standing limits are left out; they are the same in every plan.

## Running the plan

`reverberations run [--base REV] [--broader] [--timeout 10m] [--json] [--sandbox docker [--image IMAGE]]` makes the plan for the working tree and runs its
targeted tests. There is no `--head`: another revision is not what is on disk.

- **It executes the module's code on this machine**, like `go test`. `plan` never does. See
  [The Docker sandbox](#the-docker-sandbox) for the alternative.
- Only tests that the plan names are run, from the directory it names, with two flags added: `-json` to read the results
  and `-timeout`, so that `--timeout` is the only limit. The limit covers all tests together and not the planning. When it is
  reached, the test processes are killed, and so they are when the command is interrupted, its terminal closes, or nobody
  reads its output any more. The work directory of `go test` is removed then too; files that a killed test made in the
  system's temporary directory stay, as after `go test`.
- Packages are tested together in one `go test` command, which runs several at the same time, as `go test ./...` does. A command
  has one `-run` filter for all its packages, so a package gets another command when the filter would also pick a test there
  that the plan does not name. If your packages cannot run at the same time, because they share a database or a port, set
  `GOFLAGS=-p=1`.
- `--broader` adds the packages of the broader tier and runs each one whole. A package that is in both tiers runs once.
- A failing test is listed with its output, its call path to the change and a command that runs it alone. One that only the
  broader tier found has no call path; `evidence` says why its package was run. The path shows that the test reaches the
  change, not that the change broke it: whether it passed before is not checked.
- A test that started and never finished (`os.Exit`, a crash in another goroutine) failed. A package that does not build, or
  that fails although its tests passed (`TestMain`), is listed under `failed_packages`.
- A planned test without a result is counted in `not_run` with the reason, never as passed.
- The code must stay as it is during the run. When a changed file, or the base commit, is different at the end from when the
  plan was made, a result other than `failed` becomes `incomplete`, and `reason` names the files. A test that writes a new
  file into the checkout has the same effect, unless Git ignores the file. So has a log written there through a pipe
  (`run 2>&1 | tee log.txt`); a direct `run > log.txt` is recognized. Edits inside a submodule are not noticed.
- `result` is `passed`, `failed`, `incomplete` (none failed, but a planned test has no result, all were skipped, or the code
  changed), `nothing_run` (the plan targets no test; `reason` says why) or `no_changes`.
- The report repeats the plan's gaps. As JSON it never takes more than 24,000 bytes; the text indents the output of tests and
  can be longer. Output is cut to the first and last 1,500 bytes per test, failures that do not fit are named in
  `more_failures` and `more_failed_packages`, and every list says how many entries are missing.
- When a package and its external test package have a test of the same name, `go test` reports them as one. It failed when
  either did, and both places are named.
- Standard error shows progress; standard output has only the report.
- On systems without Unix process groups only the `go` command is stopped, not a test binary it started.

## The Docker sandbox

`run --sandbox docker [--image IMAGE]`, or the same flags on `mcp`, runs the planned tests in a throwaway container. It is
optional: without the flag Docker is never started or needed. Planning always happens outside the container.

- The image is `golang:<version>` with the Go version the module selects on this machine, or the one `--image` names. It must
  already be there; nothing is downloaded, and the error says what to pull.
- The container has no network. It sees two things of this machine, both read-only and at their usual paths: the repository
  and the module cache. Only `/tmp` can be written; it is removed with the container.
- The code runs as your user id (as `nobody` when you are root), without capabilities, with at most 4 CPUs, 6 GB of memory and
  4096 processes. It does not get your environment variables. Of your `go` settings, `GOFLAGS`, `GOARCH`, `CGO_ENABLED`,
  `GOEXPERIMENT` and `GOWORK` apply there too.
- One container is used for the whole run and removed when it ends, fails or is interrupted. If this program is killed, the
  container ends by itself 5 minutes after the time limit.
- Your build cache is not shared, so every run compiles the standard library again. That takes 10 to 20 seconds on a small module.
- When Docker, the image, something the packages import, or the C compiler for cgo is missing, when the tests need more memory
  than the limit, or when the container stops early, that is an error (exit code 1) and not a failing test. The report names
  the image in `sandbox`.
- Packages that are tested at the same time share the 6 GB. If that is too little for yours, set `GOFLAGS=-p=1`, also for the
  MCP server: it applies in the container and tests one package at a time.

**It protects against** tests that change or delete your files, read your home directory or your secrets in the environment,
send anything over the network, leave processes behind, or take all memory and processors.

**It does not protect against:**

- Reading. The tests see the whole repository, including files Git ignores such as `.env`, and every module in the module cache.
  They can put what they read, or text meant to mislead an agent, into their output, which you or your agent then reads.
- A full disk. `/tmp` has no size limit while the tests run.
- Faults in Docker or the Linux kernel. A container is a weaker wall than a virtual machine.
- Planning. It never runs the module's code, but it runs the `go` command on this machine, which may download the modules and
  the Go version that `go.mod` names.
- A wrong result. Hostile code can make its own tests pass.

**Tests that fail only there** are those that use the network, write into the checkout, or need a program, a file or an
environment variable that the container does not have. The container is Linux: tests
for another operating system do not run, whatever `GOOS` says.

## The MCP server

`reverberations mcp` answers requests from one client on standard input and output until the client closes standard input. It
is a local process with your permissions, started by the client; each client has its own. Standard output has only protocol
messages. It exits with 0 when the client disconnects, and removes its temporary directories, also in the middle of an analysis.

| Tool | Input | Result |
|---|---|---|
| `plan_tests` | `dir` (default: where the server was started; a relative one starts there too), `base` (default `HEAD`) | the JSON of `plan --summary --json` |
| `explain_test` | `test`, `package` (import path or `./dir`, optional) | `tests`: every test of that name in the last plan, with `tier`, `reason`, `path` and `command` |
| `run_tests` | `dir`, `base`, `broader` (default false), `timeout_seconds` (default 600) | the JSON of `run --json`, see [Running the plan](#running-the-plan) |

- `plan_tests` and `explain_test` are marked read-only for the client; `run_tests` is not, because it executes the module's code.
  It runs only the plan's tests, and makes a new plan first when the code has changed; it takes no command and no test name.
  Cancelling the request, or disconnecting, stops the tests. A client that asks for progress is told when each package is done.
- With `mcp --sandbox docker [--image IMAGE]`, `run_tests` always uses [the Docker sandbox](#the-docker-sandbox) and says so in
  its description. An agent cannot turn it off or choose the image.
- `plan_tests` always compares with the working tree, like `run`. When nothing has changed since the last plan, that plan is
  the answer, and `run_tests` runs it without a new analysis; see [The saved plan](#the-saved-plan).
- **One analysis or test run at a time.** Loading a module selects its Go version for the whole process, so requests that arrive
  together wait for each other, and a plan waits for a test run to end. `explain_test` does not wait. One module can need
  another Go version than the next; the tool must be built with the newest of them.
- `explain_test` is about the newest plan of this server, whichever tool made it. If the base commit or the content of a changed
  file is different from when the plan was made, it answers with an error that asks for a new plan. What Git does not report
  (see [What Git cannot show](#what-git-cannot-show)), and edits inside a submodule, are not noticed.
- `tier` is `targeted`, `not_targeted` (there is a path, but the package does not import the changed one), `gone` (it reached
  removed code and no longer runs) or `broader` (no path; only looked up when `package` is given). `path` is never shortened;
  an answer takes at most 24,000 bytes, and a test that does not fit is counted in `omitted`.
- Wrong input and failed analyses are tool errors, with the message the command line would print. The server keeps running.
- A cancelled request is answered at once, but its analysis finishes in the background and the next one waits for it.

## Constants, variables, types, fields and interface methods

These are compared one declaration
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

## The broader tier

**Broader tier** (text: after the targeted commands; JSON: `broader`): every module directory with tests
(external `p_test` packages count as their directory) whose imports, test imports included, reach a
changed package, plus each changed package's own tests. Each entry has `package`, `reason` (one shortest,
stable import chain; `chain` in JSON), `targeted_tests` (how many of its tests the first tier already
names) and a `go test ./dir` `command`/`argv`/`run_from`. It is the weaker evidence: no call path, so it
also covers tests reached only through code that a package gives to a library while it starts (a note names
the functions concerned, see Notes). Changed `init`
functions, package-level variable initializers that reach a change (also in another package), and
`//go:embed` files are covered by their package and every test package importing it; a changed
`TestMain`, any `_test.go` change, and `testdata` files by that package's own tests only. These are no
longer gaps (testdata and embedded files keep theirs). A Go change that cannot be mapped still keeps
its gap and also brings its package's tier. Test imports belong to their own test
binary only: they do not connect that package's importers.

## Packages that cannot be analyzed, and standing limits

A module package that is unusable for analysis (no type information, so SSA skipped it) is named in a gap
even when it reports no error itself; each root-cause error is listed once (at most 3 per package),
positioned relative to the repository root, or by package name when the file is in the module or build
cache. If the tool was built with an older Go than the module's selected toolchain, or that toolchain is
unavailable, one gap says which versions are involved and how to fix it.
`limits` in JSON (and "Standing limits" in text) lists what static analysis never sees (methods a library finds by
name through reflection, what a library does with the code it is given, linkname and assembly, other build configurations) and that only the tests
of the analyzed module are considered, not those of other modules that depend on it; it is not a gap and
does not change the exit code.

## What counts as a test

Tests are what `go test` runs, by the go command's own rules: `Test*`, `Fuzz*` (seed corpus) and `Example*`
with an `// Output:` or `// Unordered output:` comment; benchmarks are never targeted. A call inside a
`t.Run` closure targets the top-level test. A changed or new test function is targeted itself (a one-frame
path), including an edit inside a `t.Run` closure or an Example's output comment. An Example without an
output comment is only compiled by `go test`, so it is not targeted: one that is reached is listed with the
other affected functions, and one that is changed is a `compile_only` gap. A deleted test is never recommended (see [Deletions](#deletions)). Suite methods that a
library runs by reflection (testify) are not traced to the method.

## Deletions

Deleted lines are mapped with the base version of the file. A line deleted from a function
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

## Changed imports

Code whose own lines did not change can still mean something else when the file's
imports did: `import "x/old"` swapped for `import "x/new"` while the code keeps calling `rate.Rate()`,
because both packages are called `rate` (or `gopkg.in/yaml.v3` swapped for another package `yaml`). The
tool asks the go command what an added import's package is called, and the functions and declarations of
that file that use that name count as changed, with no gap. A changed dot or blank import is a gap (the
changed line is outside any function). A package that cannot be named is guessed from its path.

## Function literals at package level

A literal in a variable, map, slice or struct at
package level (`var Hook = func() int { return a.F() }`, a table of commands) is followed like any other
caller. In a path it carries the variable's name and the file and line of the literal, never the
compiler's name for it.

## Gaps

Packages are loaded whenever a Go package is involved in a change (not for non-Go changes only). Anything it cannot map (non-Go files,
files outside the module, code outside functions that was removed) is listed as a **gap**.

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

## Notes

**Notes** (text: "Notes", after the gaps; JSON: `notes`, same fields as a gap) are true of this run but too
common to make the plan incomplete: they do not change `result` or the exit code. There is one kind,
`outside_caller`: a function on the way to the change that is given to a library **while a package starts**, at the
function's file and line, such as `http.HandleFunc("/", show)` in an `init` function. The library can call it in any test of
a program that has the package, and the tool does not know which, so a test that reaches the function only that way is
not targeted; the broader tier covers it. The reason names the functions that give it (at most three). Code that is given to a
library later is followed from whoever gives it, and is not noted. A note does not mean that a test was missed.

## Comparing two revisions

`--base`/`--head` take any revision Git resolves to a commit and compare the two directly (not from their
merge base). `--head` needs `--base`. `compared` in the plan names the requested revisions and the commits
they resolved to (`base_commit`, and `head_commit` when `--head` is given). With `--head`, everything on the
head side (Go files, module discovery, build configuration, embeds, package loading) reads a temporary
snapshot of the head commit, never your checkout; output paths stay relative to the repository root.
The snapshot is written from the raw committed blobs, not by `git archive` or `checkout`, so
`export-ignore`, `export-subst`, line-ending conversion and smudge filters (which run configured commands)
have no effect. Symlinks and executable bits are kept. Submodules cannot be exported:
inside the analyzed module they are reported as gaps. Git LFS files stay pointers, which does not affect tracing. A submodule outside the module directory that the module reaches through `replace` is not detected.
Temporary copies, including the private index copy, are removed on success, on failure and when a signal ends the command
(see [Exit codes](#exit-codes)); a `go` or `git` subprocess of the analysis that is already running then is not stopped.

## Your files are never modified

Every go command the tool starts, directly or through
`go/packages` (`go list`, `go env`, the embed check, the package-name lookups), is made unable to write
`go.mod`, `go.sum`, `go.work` or `go.work.sum`. `-mod=mod` in `GOFLAGS`, whether it comes from the
environment or from `go env -w`, is replaced by `-mod=readonly`; every other flag (`-modfile`, `-modcacherw`,
`-mod=vendor`, `-tags`) is left as it is. In workspace mode go would write the hashes it needs to
`go.work.sum` whatever `-mod` says, so it works on a private copy of `go.work` and `go.work.sum`, removed
afterwards. A module that only loads when go may edit its `go.mod` (a `replace` without a `require`, say)
therefore shows up as a gap with go's own message: fix the file yourself (`go mod tidy`) and run again.
A bare `-modfile` in `GOFLAGS`, without any `-mod` flag, is rejected by `go/packages` and becomes a gap too.

## The saved plan

The last plan of each directory for the working tree is kept in your user cache directory (`~/.cache/reverberations` on Linux),
readable only by you, and is used again when nothing it was made from has changed. `plan` and `run` then say so on standard
error. All of these must be the same as before:

- the base revision, its commit, and the content of every file that differs from it;
- which Go files there are in the module, and their content: for a link that of its target, and also for files that Git
  ignores. The same for modules in a `replace` directory or a workspace that the module uses, and for the packages it uses
  from a `vendor` directory;
- `go.mod`, `go.sum` and `vendor/modules.txt` of the module and of every module in the workspace, the `go.mod` of every
  `replace` directory, and `go.work`;
- the version and the settings of the go command (`go env`), and this program.

Some plans are not kept:

- those with `--head`, and those of a change that touches no Go package;
- those of a module that did not load without problems, or with an `//go:embed` that finds no file: what is missing, such as
  a download, need not be visible in a file that is compared;
- those during which a Go file or a directory of the module was changed;
- those of a workspace with a `vendor` directory, and those with `-modfile` or `-overlay` in `GOFLAGS`.

A saved plan can be outdated after a change to something that is not compared:

- the standard library and the module cache, which nobody should edit;
- files that are not Go files and that Git ignores, such as a C header that cgo uses;
- a file that was edited during the analysis and got an old time, as with `cp -p`;
- an ignored `go.mod` in a `testdata` directory, or a new package in a workspace module that the plan did not use.

`REVERBERATIONS_CACHE=off` always makes a new plan; any other value is the directory to keep plans in. Choose one outside the
repository, or one that Git ignores: otherwise the saved plan is itself a change. Saving a plan removes those older than 30 days.

## Repeatable output

`analysis_ms` (an integer, the milliseconds the analysis took) is the only field that
differs between two analyses of the same input. A saved plan keeps the time of its own analysis. The text carries no time. Compare two JSON plans byte for byte
only after removing that field.

## What Git cannot show

The change comes from Git, so a file marked `skip-worktree` or `assume-unchanged`
is invisible when its content differs from the index, and so is a file that Git ignores: Git reports no change
for them, and the plan lists no gap for them.

## Exit codes

| Exit code | `plan` | `run` |
|---|---|---|
| 0 | complete plan, including an empty diff | every planned test has a result, none failed, at least one passed, and the plan has no gaps; or nothing changed |
| 3 | plan with gaps | the same, but the plan has gaps |
| 4 | | a test failed, or a package did not build or failed as a whole |
| 5 | | no verdict: nothing to run, a planned test without a result, every test skipped, or the code changed after the plan was made |
| 1 | no plan: not a Git repository, not a Go module, no commits yet, a revision that is not a commit, or the result could not be written to standard output (reported on standard error) | the same, or `go test` or the sandbox could not be started |
| 129, 130, 131, 143 | ended by SIGHUP, SIGINT, SIGQUIT, SIGTERM | the same |
| 141 | standard output or standard error was closed, as by `\| head` | the same |
| 2 | bad usage, including `--head` without `--base` | bad usage |

Only the plan or the report goes to standard output; errors go to standard error. `mcp` exits with 0 when its client
disconnects; what a plan or run found is in its answers, not in the exit code.

## The evaluator

`go run ./eval -repo <name> -seed 2 -n 56` measures how many failing tests the plan misses on one repository (act, caddy,
chi, cli, fzf, gin, hugo, lazygit, prometheus or restic) at a pinned commit (`repos` in `eval/main.go`) and compares it with ripple, built at a
pinned commit (`rippleCommit` in `eval/ripple.go`). It clones the repository into `eval-work/<repo>`, builds the CLI and
ripple, runs the unchanged suite 5 times and keeps the tests that pass every time, samples `-n` small breakages
(functions, constants and variables, types, deletions) that still compile, and for each one runs three stages: the
Reverberations plan, both ripple modes, and the whole suite. It writes `eval/results/<repo>-seed<seed>.json` and `.md`.
`go test ./...` needs neither Docker nor network.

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
- A failing test counts when it fails again in at least one of two more runs of its package on the same broken code. When a panic
  hid tests, they run alone; one that also fails alone on the unchanged code counts as not observed. The results with every
  first-run failure counted are kept beside the others. The rules are in [eval/PROTOCOL.md](../eval/PROTOCOL.md).
- `-shard K/N` measures only part K of N of the breakages, and `-stages sample` or `-stages verdicts` (the compile checks of
  part K) only prepares the sample, so several machines can share the work. Copy their work directories together and run
  without `-shard` to write the results. The workflow `benchmark.yml`, started by hand, does this for all ten repositories and
  uploads the results as artifacts.
- `-summary <repo,repo>` prints the combined tables of a report, and `-render <repo,repo>` writes the Markdown files again from
  the JSON and the causes; both read `-out`.
- `eval/results/<repo>-seed<seed>-causes.json` holds the investigated cause of each missed failure
  (`"<breakage>:<dir>::<Test>"`); the report marks a miss with no cause as NOT EXPLAINED.

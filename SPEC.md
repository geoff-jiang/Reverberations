# Reverberations — Explain which Go tests to run after a change

## Problem Statement

When I change a function in a Go repository, its own package tests can pass while a caller in another package breaks. I, or a coding agent working for me, want to know which tests are connected to the change, why each one matters, and what the analysis could not see.

Existing tools can select tests from a diff, but a plain list hides its own mistakes. If a tool drops a changed constant or a deleted line, the result still looks complete.

## Solution

Build a local, read-only CLI that compares two versions of a Go module, maps the changes to declarations, traces them to tests, and prints a plan. By default it compares uncommitted work with `HEAD`.

A plan has three parts:

- **Targeted tests:** tests with a traced path to the change. Each shows that path and an exact command.
- **Broader packages:** test packages connected to the change by imports. Each shows why it is listed and a package-level command.
- **Gaps:** anything changed or loaded that the analysis could not account for.

The first demo changes discount rounding in a pricing package. The pricing tests pass, but a checkout test fails because the invoice total changes. Reverberations must target that checkout test and show the chain from the test to the edited function.

### Goals

- Learn static analysis, Git internals, and evaluation by building something explainable.
- Produce a portfolio project with honest, reproducible results.
- Be useful day to day to both developers and coding agents.

Trustworthy selection comes first. Saving time is not a goal or a claim of phase 1.

## Phases

- **Phase 1, this spec:** the Go CLI, human-readable and JSON output, and a measured evaluation.
- **Phase 2, in progress:** the agent loop: a compact plan, a command that runs the planned tests (optionally in Docker), and an MCP server. Specified in issue #32.
- **Later, to investigate:** OpenTelemetry and TypeScript. See "Phase 2 Candidates". None of them should shape phase 1 code in advance.

## User Stories

### Choosing the change

1. As a developer, I want my uncommitted work compared with `HEAD` by default, including new untracked files, so that I can plan tests before committing.
2. As a developer, I want to compare two chosen revisions, so that I can analyze the exact change I intend to review.
3. As a developer, I want the plan to identify what was compared, so that I can reproduce it.
4. As a developer, I want an explicit result for an empty diff, so that I can tell the command completed.

### Understanding the change

5. As a developer, I want edited lines mapped to functions, methods, types, constants, and variables, so that no kind of declaration is ignored.
6. As a developer, I want deleted lines and removed declarations included, so that deletions still explain downstream impact.
7. As a developer, I want every change in a file tracked independently, so that one edit never hides another.
8. As a developer, I want declarations identified by package and receiver, so that unrelated functions with the same name do not appear as affected.

### Trusting the plan

9. As a developer, I want paths to cross package boundaries at any distance, so that changes to shared code surface downstream tests.
10. As a developer, I want calls through interfaces followed, so that common Go designs do not break the trace.
11. As a developer, I want a path beside each targeted test, so that I can see why it was selected.
12. As a developer, I want import-connected packages listed separately from targeted tests, so that weaker evidence is visible and not discarded.
13. As a developer, I want changed tests targeted directly when they still exist, so that I can verify edits to test behavior.
14. As a developer, I want each test listed once even when several paths reach it, so that the plan is easy to read.
15. As a developer, I want gaps called out, so that I can decide when to run the full suite.
16. As a developer, I want repeatable output for the same input and build configuration, so that I can compare plans.

### Using the plan

17. As a developer, I want commands that run exactly the tests they name, so that a passing command means those tests ran.
18. As a coding agent, I want the same plan as structured JSON, so that I can act on it without parsing prose.
19. As a script author, I want exit codes that separate a complete plan, an incomplete plan, and a failure, so that I do not mistake one for another.

### Learning and evaluating

20. As a learner, I want a small regression demo, so that I can explain each step from edited line to failing test.
21. As a maintainer, I want to know how many failing tests the plan missed on real repositories, so that every accuracy claim has evidence.

## Implementation Decisions

### Inputs

- Analyze one Go module, using the active Go build configuration. In a repository with nested modules, analyze only the selected one and report changes in the others as gaps.
- Support three comparisons: `HEAD` to the working tree (default), a chosen base to the working tree, and a chosen base to a chosen head.
- Never modify the user's files, index, or branches. Export committed revisions to a temporary directory and remove it afterwards.

### Mapping changes to declarations

- Use both sides of the diff. Map added and edited lines at head, and removed and edited lines at base.
- Identify a declaration by package, receiver, and name, never by name alone.
- For a changed function or method, start tracing from that function. For a changed type, constant, or variable, start from the functions that refer to it.
- When a change cannot be tied to a function, such as a package-level initializer, `init`, or `TestMain`, recommend affected packages with the reason.
- Treat changes to non-Go files, `go.mod`, `go.sum`, and Go files excluded by the build configuration as gaps. Recommend the full suite when `go.mod` or `go.sum` changes.

### Tracing to tests

- Load packages with full type information and note what each function of the module names. (The first version built a whole-program call graph with Variable Type Analysis (VTA), from `golang.org/x/tools`; that took most of the time of a plan and missed callbacks.)
- Walk back from the change at any distance, stopping at visited functions so that cycles terminate. Then check from each test whether it can really reach the change.
- Target a test only when both conditions hold: a call path connects it to the change, and its package reaches the changed package through imports, including test imports.
- Follow targeted paths only through functions in the analyzed module. Paths through the standard library connect unrelated code. A callback passed to external code counts as run by whoever passes it.
- List every import-connected test package in the broader tier, whether or not some of its tests are targeted.
- Trace removed code in the base version, then recommend only tests and packages that still exist at head.
- Report the top-level test that contains a traced subtest or closure. Never emit compiler-generated names such as `TestTable$1`.
- Include tests, examples, and fuzz tests that a normal `go test` runs. Exclude benchmarks.

### Output

- Build one plan and render it as text or JSON, so that the two cannot disagree.
- Print only the plan on standard output. Send progress and diagnostics to standard error.
- Give each targeted test at least one path, naming each function with its file and line.
- Anchor test names in commands, for example `-run '^(TestCheckout)$'`, so that similarly named tests do not run by accident.
- Describe checks as recommendations. Never imply that tests ran.
- Keep ordering deterministic.

### Reporting problems honestly

- Check every loaded package, including dependencies, for load and type errors. An error in a dependency can leave the analyzed packages unusable even though they report no errors themselves.
- Compare the Go version the tool was built with against the toolchain selected for the target module. Make the analysis use the target's selected toolchain, and report a clear problem when that is not possible.
- State standing limits, such as reflection, separately from gaps found in this run.
- Never return an empty plan for a non-empty diff without an explanation.

### Assumptions to revisit

These are defaults chosen for this spec. They can change during implementation.

- Command: `reverberations plan [--base REV] [--head REV] [--json]`. `--head` requires `--base`.
- Exit codes: `0` for a plan with no gaps, including an empty diff; `3` for a plan with gaps; any other nonzero code when no plan was produced.
- JSON includes a schema version, the compared inputs, changed declarations, targeted tests, broader packages, gaps, limits, and analysis time.
- No cache. Each run analyzes from scratch. (Changed in phase 2: the last plan is used again while nothing it was made from has changed.)

## Technology Decisions

| Piece | Phase 1 | Reason |
|---|---|---|
| Go | Yes | Its type information and call-graph libraries leave room to focus on selection, evidence, and measurement |
| Docker | Evaluation only | Isolates other projects' test suites. Users of the CLI never need it. Phase 2 adds it as an option of `run`, off by default |
| MCP | Phase 2 | Agents with a shell can already use `--json`. Phase 2 uses the official Go SDK over standard input and output, so there is no service to run |
| OpenTelemetry | Phase 2 | Useful as runtime evidence across services. One local command does not need it |
| Tree-sitter | No | It parses structure but does not resolve types. It fits a tool that covers many languages roughly |
| PostgreSQL | No | It fits a shared service that stores history. A local tool should not require a database |

## Testing Decisions

Use one primary seam: the public CLI, run against temporary Git repositories. Assert output, commands, paths, gaps, and exit codes.

**Main acceptance case.** The base passes the full suite. After the pricing change, pricing tests still pass and a checkout test fails. The plan targets that test, shows the chain from checkout to pricing, and its command reproduces the failure.

**Known failure modes.** Each of these was reproduced in, or prompted by, an existing tool, and needs its own case:

- A test two or more packages away from the change.
- A constant or type change in the same file as an unrelated function change.
- A pure line deletion in the same file as an unrelated function change.
- A new, untracked file.
- A call made only inside a `t.Run` subtest. The printed command must actually run the test.
- A type error in a dependency, or a Go version mismatch, that would otherwise leave the plan silently incomplete.

**Also cover:** interface calls, same-named declarations in different packages, additions, removed declarations, dependency cycles, changed and deleted tests, multiple paths to one test, packages with no targeted test, non-Go file changes, empty diffs, invalid revisions, repeatable output, agreement between text and JSON, and an untouched checkout.

## Evaluation

### Repositories

| Repository | Purpose | Started | Go lines | Tests | Pinned commit |
|---|---|---|---|---|---|
| [chi](https://github.com/go-chi/chi) | HTTP router library | 2015 | 14k | 151 | `7a71d40` |
| [restic](https://github.com/restic/restic) | Backup tool | 2014 | 92k | 758 | `c1812b9f` |
| [GitHub CLI](https://github.com/cli/cli) | Command-line API client | 2019 | 352k | 2,146 | `0c8853fe5` |

Sizes are approximate and cover the whole repository. Analyze only the root module of chi and GitHub CLI. [Caddy](https://github.com/caddyserver/caddy) is the spare.

The second evaluation adds seven repositories, chosen by a rule from GitHub's most starred Go projects, and 560 new faults. Its rules are in [eval/PROTOCOL.md](eval/PROTOCOL.md) and its results in [eval/results/REPORT-seed2.md](eval/results/REPORT-seed2.md).

### Method

1. Run each unchanged suite several times in Docker. Exclude tests that fail or change result.
2. Make small deliberate breakages that still compile, sampled with a recorded seed. Cover functions, constants, types, and deletions. Start with about 30 per repository and adjust after a trial run.
3. For each breakage, generate the plan, then run the full suite to find which tests fail. Record breakages that no test catches, but leave them out of the miss rate.
4. Compare targeted tests, targeted plus broader, tests in changed packages only, and [ripple](https://github.com/urechandro/ripple) with full dependency depth.

### Metrics

- **Missed failures, the main score:** failing tests the plan did not include, reported for the targeted tier alone and for both tiers together.
- **Breakages with any miss:** how often a plan was incomplete.
- **Tests selected:** the share of the suite in each tier. This guards against scoring well by selecting everything.
- **Unexplained misses:** misses in a plan that reported no gap.
- **Analysis time and memory:** recorded for context, not as a success criterion.

Deliberate breakages may not resemble real bugs. Limit claims to the sampled repositories and breakages.

### Early measurements

A prototype sampled up to 200 functions per repository and measured how many tests each method selects. It did not measure whether they were the right tests.

| Repository | Median share of tests: imports only | Direct calls only | VTA within the module |
|---|---|---|---|
| chi | 62% | 1% | 23% |
| restic | 38% | 0.4% | 15% |
| Caddy | 70% | 0% | 21% |
| GitHub CLI | 4% | 0.2% | 0.3% |

Direct calls found no test for 30–55% of functions, compared with 17–22% for VTA. This is why the design uses VTA and why it needs a broader tier. On the three larger repositories, loading and building the graph took about 8–21 seconds and reserved 3–4 GB of memory.

## Build Order

1. **Identify:** map a working-tree change to declarations.
2. **Trace:** show cross-package callers with a path.
3. **Recommend:** connect callers to tests and print working commands. This completes the main demo.
4. **Harden:** cover the known failure modes, the broader tier, gaps, deletions, revision comparisons, and JSON.
5. **Measure:** run the evaluation and publish the results, including misses.

## Phase 1 Is Done When

- The main acceptance case and every known failure mode pass.
- Output is deterministic, and the user's checkout is never modified.
- The evaluation is reproducible and published with misses, selection size, and limits.
- Every missed failure found has a cause written down.

Set numerical targets after the first evaluation provides a baseline.

## Phase 2 Candidates

Investigate each separately, after phase 1 has results.

- **MCP** (chosen, see issue #32): expose a compact plan, the call path of one test, and running the planned tests. The first idea, one tool that returns the same plan as `--json`, does not work: that plan can take more than a megabyte, far over what an agent accepts. Question: do agents choose better tests with it than with the CLI alone? General code search is out of scope because [gopls](https://go.dev/gopls/features/mcp) already offers it.
- **OpenTelemetry:** use recorded traces to link tests to code across service boundaries, which static analysis cannot easily follow. This needs a multi-service demo application. Question: which failures missed in phase 1 would runtime evidence catch? Try per-test coverage first, since it is a simpler source of similar evidence within one repository.
- **TypeScript:** apply the same plan format to a second language. Question: can function-level paths improve on the file-level selection already built into [Vitest](https://github.com/vitest-dev/vitest/blob/main/docs/guide/recipes/affected-tests.md)? Check the state of the TypeScript 7 compiler API first.

## Out of Scope for Phase 1

- Running the recommended tests or editing source.
- Everything listed under "Phase 2 Candidates".
- A terminal interface, file watching, a background service, an editor extension, and CI integration.
- PostgreSQL, Tree-sitter, and caching.
- Analyzing several modules together.
- Any guarantee that the plan replaces the full suite. Reflection and other runtime behavior can hide dependencies.

## Prior Art

[ripple](https://github.com/urechandro/ripple) (MIT) also combines an import graph with a call graph to select Go tests, and inspired this design. Reverberations is a separate implementation that focuses on evidence, visible gaps, and measured misses. Credit ripple if any of its code is reused.

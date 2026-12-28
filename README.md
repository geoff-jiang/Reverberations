# Reverberations

You changed a function. Its own tests pass. Which tests elsewhere might now fail, and why?

Reverberations is a command-line tool for Go. It compares two versions of a module, traces each
change to the tests that reach it, and prints a plan: which tests to run, the path that connects each one
to your edit, and what the analysis could not see. It can also run those tests and show, for each failure, how the
test reaches your edit.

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
| **Notes** | A function on the way to your change is given to a library while a package starts (a web handler registered in `init`, for example). Tests that reach it only that way are not targeted; the broader tier covers them. |
| **Standing limits** | What this kind of analysis never sees, such as methods that a library looks up by name through reflection. |

A gap means the plan is incomplete, and the exit code says so. A missing test should never look like a clean result.

## Use it

You need Go 1.21 or later; it downloads the Go version this project uses. The module you analyze must need
that Go version or an older one.

```
go install ./cmd/reverberations                  # from a clone of this repository

reverberations plan                              # uncommitted work against HEAD
reverberations plan --base main                  # main against the working tree
reverberations plan --base v1.0 --head v1.1      # two commits
reverberations plan --json                       # the same plan for scripts
reverberations plan --summary                    # commands and gaps only, short enough for a coding agent
```

Run it anywhere inside a Go module in a Git repository. `plan` never runs your tests or modifies your files.

### Run the planned tests

```
reverberations run                               # plan uncommitted work, then run the targeted tests
reverberations run --base main --broader         # also the packages connected by imports only
```

For the example above it prints (shortened):

```
Result: FAILED, 1 passed, 1 failed, 0 skipped, 0 not run

FAIL example.com/shop/checkout.TestTotal  checkout/checkout_test.go:5
  |     checkout_test.go:7: Total(1000) = 800, want 900
  From the test to your change:
    -> example.com/shop/checkout.Total checkout/checkout.go:5
    -> example.com/shop/pricing.Discount pricing/pricing.go:4
  Run it alone: go test ./checkout -run '^(TestTotal)$'
```

**`run` executes the module's tests on your machine, with your permissions**, exactly as `go test` does. Use it on code you
would run yourself. A pass means that the planned tests passed, not that nothing broke: the report repeats the plan's gaps.

| Exit code | `plan` | `run` |
|---|---|---|
| 0 | complete plan, including an empty diff | no planned test failed or is missing (some may have skipped themselves); or nothing changed |
| 3 | plan with gaps | the same, but the plan has gaps |
| 4 | | a test failed, or a package did not build |
| 5 | | no verdict: nothing to run, a planned test did not run to its end, every test was skipped, or the code changed during the run |
| 1 | no plan could be made | no plan could be made, or `go test` or the sandbox could not be started |
| 2 | wrong usage | wrong usage |

For code you do not trust that much, `reverberations run --sandbox docker` runs the tests in a throwaway Docker container that has
no network and cannot change your files. It needs Docker and an image with the module's Go version (it tells you which).
Nothing else here needs Docker. What it does and does not protect against is in
[docs/reference.md](docs/reference.md#the-docker-sandbox).

### Use it from a coding agent

`reverberations mcp` offers the plan to a coding agent as tools it can call, over the
[Model Context Protocol](https://modelcontextprotocol.io) (MCP). The agent starts the program itself, on your machine, and talks
to it through standard input and output. Nothing listens on the network. To add it to Claude Code, run this in your project:

```
claude mcp add reverberations -- reverberations mcp
```

`reverberations` must be on your `PATH` (`go install` puts it in `$(go env GOPATH)/bin`); otherwise give its full path after `--`.
Then ask, for example, "which tests can my change break?". Other MCP clients need the same command: `reverberations mcp`.

| Tool | What the agent gets |
|---|---|
| `plan_tests` | what changed, the commands to run and the gaps: the same as `plan --summary --json` |
| `explain_test` | the full call path from one test to your change, as long as the code is still what was planned |
| `run_tests` | the result of `run`: what passed, what failed, and how each failure connects to your change |

The first two only read. **`run_tests` executes your module's code**, like `run`. It is a separate tool so that your agent can
be allowed to plan and still has to ask before it runs anything. It takes no command from the agent: only planned tests run.
To have them always run in a container, add the server as `reverberations mcp --sandbox docker`; the agent cannot change that.
[docs/reference.md](docs/reference.md#the-mcp-server) has the details.

[docs/reference.md](docs/reference.md) has the exact rules: what counts as a change, how deletions are traced, every kind of gap, and the JSON fields.

## How it works

1. **Map the change.** Git says which lines differ. Go's parser maps them to functions, types, fields,
   constants and variables. Removed code is looked up in the old version.
2. **Draw a map of the module.** The module is loaded with full type information. For each of its functions the tool
   notes what it names: the functions it calls or hands to others, the types it makes, the interface methods it calls.
   What libraries do inside is left out: a function handed to one counts as run by whoever hands it over.
3. **Walk back, then check.** From each changed function, the tool follows the map back to tests. Then it checks each
   test from its own side: can it really get to the change? A method behind an interface counts only when the test makes
   a value of its type. The path it prints is one that passed this check.
4. **Say what is missing.** Anything that could not be mapped or loaded becomes a gap.

A new plan type-checks the module and everything it depends on, which takes most of the time: about 1 second on chi, 4 on restic
and GitHub CLI, and 7 on go-ethereum (4 cores, see [eval/results/REPORT.md](eval/results/REPORT.md)).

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

## How well it works

Measured with 560 small deliberate faults in 10 open-source repositories (act, Caddy, chi, fzf, gin, GitHub CLI, Hugo, lazygit, Prometheus and
restic), by [rules written before the results were known](eval/PROTOCOL.md). 194 of the faults made a test fail, 3,063 failing tests in all.
The full report, with the cause of every miss, is [eval/results/REPORT-seed2.md](eval/results/REPORT-seed2.md).

| | Failing tests selected | Faults with every failing test selected | Share of the suite selected |
|---|---|---|---|
| Targeted tests | 3,055 of 3,063 (99.7%) | 188 of 194 | 14% |
| Targeted tests of the first version | 2,675 of 3,063 (87.3%) | 173 of 194 | 19% |
| Targeted and broader together | 3,063 of 3,063 | 194 of 194 | 56% |
| Tests of the changed packages only | 735 of 3,063 (24.0%) | 117 of 194 | 20% |
| [ripple](https://github.com/urechandro/ripple), `cha` method | 2,611 of 3,063 (85.2%) | 162 of 194 | 50% |
| ripple, `rta` method | 2,580 of 3,063 (84.2%) | 149 of 194 | 49% |

The share of the suite is the mean of the repositories' medians. Read this with care:

- 366 of the 560 faults made no test fail, so they say nothing about misses.
- One fault in Hugo fails 1,126 tests. Without it the targeted tests are at 99.6%, and those of the first version at 80.0%.
- 90 of the faults had been used before, and the last fix to the tool was made after one of the others was seen. The version before that fix
  selected 2,734 of 2,744 (99.6%) on the 470 faults that were new to it.
- Faults that crash a package when it loads are not in the sample, and the targeted tests are weak there: on one of them, tried earlier, they
  had 10 of 93 failing tests. The broader tier had all 93.
- 7 of the 8 misses are tests of Prometheus that start their own binary as a child process. They are selected since then, but the fix was
  written for them, so the table keeps the measured numbers. The other is a test of Caddy that fails only because of what an earlier test
  left behind.
- The broader tier misses nothing partly by being wide.
- On Hugo the median plan targets 57% of the suite, because most of its tests build a whole site.
- Deliberate faults may not resemble real bugs, and the results apply only to these repositories.
- A plan needs 0.5 GB of memory on chi, 2 GB on restic and GitHub CLI, 6 GB on Prometheus, and 9 to 12 GB on
  [Hugo](https://github.com/gohugoio/hugo), whose tests make Go build thousands of package copies. The last plan is kept and used again, in
  about a second, while nothing it was made from has changed.

An earlier evaluation, with 90 faults in 3 repositories, is in [eval/results/REPORT.md](eval/results/REPORT.md).

To run the evaluation on one repository yourself (needs Docker and network; from under an hour to many hours):

```
go run ./eval -repo gin -seed 2 -n 56
```

How the evaluator samples, isolates and scores is in [docs/reference.md](docs/reference.md#the-evaluator).

## License

[MIT](LICENSE)

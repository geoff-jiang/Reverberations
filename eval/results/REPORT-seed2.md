# Second evaluation: 10 repositories, 560 faults

How many of the tests that a change makes fail does `reverberations plan` leave out? The rules were written down before
any result was known, and every later change to them is listed with its reason: [PROTOCOL.md](../PROTOCOL.md).
The first evaluation (3 repositories, 90 faults) is in [REPORT.md](REPORT.md). The tables at the end are generated from the results
files (`go run ./eval -summary`); the text was written by hand.

## Summary

560 faults were put into 10 open-source Go repositories, 56 in each. 194 of them made at least one test fail, 3,063 failing tests in all.

| | Failing tests selected | Mean of the 10 repositories | Faults with every failing test selected | Share of the suite selected |
|---|---|---|---|---|
| **Targeted tests, current version** (`cd1d4da`) | 3,055 of 3,063 (99.7%) | 99.5% | 188 of 194 | 14.0% |
| Targeted tests, version before its last fix (`6281465`) | 3,053 of 3,063 (99.7%) | 99.5% | 187 of 194 | 15.3% |
| Targeted tests, old version (`ae4772b`) | 2,675 of 3,063 (87.3%) | 86.0% | 173 of 194 | 19.3% |
| Targeted and broader together, current version | 3,063 of 3,063 | 100% | 194 of 194 | 56.4% |
| Tests of the changed packages only | 735 of 3,063 (24.0%) | 57.9% | 117 of 194 | 20.2% |
| [ripple](https://github.com/urechandro/ripple), `cha` method | 2,611 of 3,063 (85.2%) | 90.7% | 162 of 194 | 49.8% |
| ripple, `rta` method | 2,580 of 3,063 (84.2%) | 88.4% | 149 of 194 | 49.1% |

The share of the suite is the mean of the repositories' medians. No analysis failed, for any approach.

- **The old version did not hold up.** It selected 99.4% in the first evaluation and 87.3% here. On new code it missed 388 failing
  tests, 373 of them for the cause that evaluation had found: a function handed to a library that calls it back.
- **The current version selects 99.7%.** It was written to follow such functions. It misses 8 tests, all known limits (see "Causes"), and
  none that the old version selected.
- **On the 470 faults nobody had seen, the result is the same:** 99.6% for the version finished before this benchmark. 90 of the 560 turned out
  not to be new; see the next section.
- **Both tiers together missed nothing,** in any version, at the price of about half the suite.

## How to read the numbers

- **560 is the number of faults tried; 194 is the number that say something about misses.** The other 366 made no test fail.
- **One fault carries 37% of the failing tests.** It renames a constant of Hugo (fault 15) and fails 1,126 tests. Without it the current
  version selects 1,929 of 1,937 (99.6%) and the old one 1,549 of 1,937 (80.0%). The two columns in the middle of the table hardly
  depend on such a fault.
- **Faults that crash a package when it loads are not in the sample.** As in the first evaluation, a fault is only taken when every test
  binary still starts; 10 were turned down for that, in 4 repositories. The current version is weak there: on such a fault of GitHub CLI, tried
  earlier, it selected 10 of 93 failing tests ([REPORT.md](REPORT.md), "88 newer breakages"). The broader tier had all 93.
- **Type changes are thinly covered:** 13 of 140 made a test fail, with 67 failing tests.
- **On Hugo the plan saves little.** The median plan targets 57% of its suite, because most of its tests build a whole site. Across the
  others the median goes from 0.3% (lazygit) to 21.7% (Caddy).
- **Injected faults are not real bugs,** and the results apply to these repositories. They are popular, established projects; that is how
  they were chosen.
- **ripple's misses were counted but not investigated.** 415 of its 452 (`cha`) are on Caddy. There may be a setting that suits that
  repository better; it was run as in the first evaluation.
- **Counting flaky failures too** changes little: with every first-run failure counted, the current version selects 3,158 of 3,171.

## Not all faults were new

The protocol promised faults that nothing had been adjusted to. That was not true for 90 of the 560, all in the three repositories of the first
evaluation. It was found after scoring, when the sample was compared with older ones:

- 85 are also in the 88 breakages that the trial of the faster planner used. It had drawn them with the same sampler and the same seed, 2.
- 12 are also in the first evaluation (7 of them in both). Mostly on chi, which is small.

In addition, the last change to the planner (`cd1d4da`) was made after restic fault 21 was seen here. The results without the 90 faults, 470 faults
in all, 158 of which made a test fail:

| Without the 90 | Failing tests selected | Mean of the 10 repositories | Faults with every failing test selected | Share of the suite selected |
|---|---|---|---|---|
| Targeted tests, current version (had seen restic fault 21) | 2,736 of 2,744 (99.7%) | 99.5% | 152 of 158 | 13.7% |
| **Targeted tests, version before its last fix: had seen none of these** | 2,734 of 2,744 (99.6%) | 99.5% | 151 of 158 | 15.1% |
| Targeted tests, old version | 2,362 of 2,744 (86.1%) | 81.4% | 140 of 158 | 19.4% |
| Targeted and broader together, current version | 2,744 of 2,744 | 100% | 158 of 158 | 58.0% |
| Tests of the changed packages only | 585 of 2,744 (21.3%) | 57.1% | 90 of 158 | 20.3% |
| ripple, `cha` method | 2,309 of 2,744 (84.1%) | 90.9% | 129 of 158 | 53.8% |
| ripple, `rta` method | 2,280 of 2,744 (83.1%) | 88.7% | 118 of 158 | 53.1% |

Without Hugo's fault 15 as well, that independent row is 1,608 of 1,618 (99.4%). Any later version needs new faults and a new seed.

The faults left out, by number:

- chi, trial: 1-10, 15-24, 29-37, 43-51. First evaluation: 15, 23, 25, 27, 31, 34, 36, 39, 43, 44.
- restic, trial: 1-6, 15-20, 29-34, 43-48. First evaluation: 26, 38.
- GitHub CLI, trial: 1-6, 15-20, 29-34, 43-47.

## Causes

Every missed test has a cause in the results files. For the current version:

| Tests | Where | Cause |
|---|---|---|
| 7 | Prometheus, `cmd/prometheus` and `cmd/promtool` (faults 5, 14, 15, 24, 46) | The test starts its own test binary as a child process, and `TestMain` runs `main` there. No call leads from the test to `main`. |
| 1 | Caddy, `TestAdminHandlerErrorHandling` (fault 11) | Shared state: the test fails only after an earlier test installed the changed logger in a global variable. Alone it passes. |

`6281465` also missed 2 tests of restic, which finds a test suite's methods by reflection; that is what `cd1d4da` fixes. For the old version:

| Tests | Cause |
|---|---|
| 373 | A function or method called by a library (an HTTP handler, an `io.Reader`, a `sort.Interface`, a logging encoder) |
| 7 | Child process, as above |
| 4 | Reflection: a method or struct tag found by name at run time |
| 2 | A variable read by start-up code |
| 1 | A named function handed to `t.Run` |
| 1 | Shared state, as above |

## Speed and memory

Medians over the 56 plans, on GitHub's 4-core runners. The old version needs nearly all of their 16 GB on Prometheus and
Hugo, so its times there are worse than on a larger machine.

| Repository | Old version | Current version |
|---|---|---|
| act | 6 s, 2.0 GB | 3 s, 1.0 GB |
| caddy | 21 s, 4.3 GB | 4 s, 2.1 GB |
| chi | 4 s, 0.9 GB | 1 s, 0.5 GB |
| cli | 15 s, 3.5 GB | 6 s, 2.0 GB |
| fzf | 3 s, 0.7 GB | 1 s, 0.5 GB |
| gin | 7 s, 1.8 GB | 2 s, 0.9 GB |
| hugo | 1108 s, 14.9 GB | 29 s, 8.8 GB |
| lazygit | 9 s, 2.3 GB | 3 s, 1.4 GB |
| prometheus | 119 s, 14.7 GB | 14 s, 5.9 GB |
| restic | 26 s, 4.5 GB | 4 s, 1.8 GB |

## Reproducing it

The workflow [benchmark.yml](../../.github/workflows/benchmark.yml) runs everything on GitHub Actions. One repository on your own machine:

```
go run ./eval -repo gin -seed 2 -n 56
```

The results files of each version are in [seed2-cd1d4da](seed2-cd1d4da), [seed2-6281465](seed2-6281465) and [seed2-ae4772b](seed2-ae4772b).
Repeating 47 of the old version's plans (5 per repository, 2 on Hugo) gave the same plan every time.

## Tables, current version (`cd1d4da`)

### Breakages and outcomes

| Repository | Tests in the suite | Breakages | A test failed (scored) | No test failed (uncaught) | CLI analysis failed | Inconclusive | Failing tests, summed |
|---|---|---|---|---|---|---|---|
| act | 224 | 56 | 14 | 42 | 0 | 0 | 29 |
| caddy | 1093 | 56 | 29 | 27 | 0 | 0 | 552 |
| chi | 153 | 56 | 27 | 29 | 0 | 0 | 286 |
| cli | 2047 | 56 | 24 | 32 | 0 | 0 | 64 |
| fzf | 203 | 56 | 7 | 49 | 0 | 0 | 13 |
| gin | 613 | 56 | 28 | 28 | 0 | 0 | 134 |
| hugo | 2017 | 56 | 14 | 42 | 0 | 0 | 1242 |
| lazygit | 808 | 56 | 11 | 45 | 0 | 0 | 20 |
| prometheus | 2246 | 56 | 23 | 33 | 0 | 0 | 157 |
| restic | 690 | 56 | 17 | 39 | 0 | 0 | 566 |

### All repositories together

A failed analysis counts as a miss of all failing tests of its breakage.

| Approach | Failing tests selected | Share | Mean of the repositories' shares | Breakages with every failing test selected | Suite selected, mean of the repositories' medians | First-run failures, all counted |
|---|---|---|---|---|---|---|
| targeted | 3055 of 3063 | 99.7% | 99.5% | 188 of 194 | 14.0% | 3158 of 3171 |
| targeted+broader | 3063 of 3063 | 100.0% | 100.0% | 194 of 194 | 56.4% | 3171 of 3171 |
| changed-packages | 735 of 3063 | 24.0% | 57.9% | 117 of 194 | 20.2% | 743 of 3171 |
| ripple-cha | 2611 of 3063 | 85.2% | 90.7% | 162 of 194 | 49.8% | 2621 of 3171 |
| ripple-rta | 2580 of 3063 | 84.2% | 88.4% | 149 of 194 | 49.1% | 2590 of 3171 |

### Metrics per repository and approach

| Repository | Approach | Missed failures | Breakages with any miss | Suite selected, median | Suite selected, mean | Unexplained misses | Analysis failed | Analysis time, median (max) | Peak memory, median (max) |
|---|---|---|---|---|---|---|---|---|---|
| act | targeted | 0 of 29 (0.0%) | 0 of 14 | 10.5% | 12.4% | 0 | 0 | 3 s (6 s) | 1.0 GB (1.1 GB) |
| act | targeted+broader | 0 of 29 (0.0%) | 0 of 14 | 56.2% | 47.4% | 0 | 0 | 3 s (6 s) | 1.0 GB (1.1 GB) |
| act | changed-packages | 0 of 29 (0.0%) | 0 of 14 | 10.7% | 15.1% | n/a | 0 | - |
| act | ripple-cha | 0 of 29 (0.0%) | 0 of 14 | 56.2% | 45.5% | n/a | 0 | 4 s (5 s) | 1.7 GB (1.8 GB) |
| act | ripple-rta | 2 of 29 (6.9%) | 1 of 14 | 56.2% | 43.5% | n/a | 0 | 4 s (4 s) | 1.7 GB (1.8 GB) |
| caddy | targeted | 1 of 552 (0.2%) | 1 of 29 | 21.7% | 21.6% | 1 | 0 | 4 s (8 s) | 2.1 GB (2.3 GB) |
| caddy | targeted+broader | 0 of 552 (0.0%) | 0 of 29 | 76.8% | 85.9% | 0 | 0 | 4 s (8 s) | 2.1 GB (2.3 GB) |
| caddy | changed-packages | 434 of 552 (78.6%) | 22 of 29 | 5.6% | 8.8% | n/a | 0 | - |
| caddy | ripple-cha | 415 of 552 (75.2%) | 21 of 29 | 49.7% | 41.5% | n/a | 0 | 9 s (13 s) | 3.6 GB (3.7 GB) |
| caddy | ripple-rta | 415 of 552 (75.2%) | 21 of 29 | 42.5% | 38.7% | n/a | 0 | 11 s (15 s) | 3.5 GB (3.8 GB) |
| chi | targeted | 0 of 286 (0.0%) | 0 of 27 | 8.5% | 26.9% | 0 | 0 | 1 s (2 s) | 0.5 GB (0.5 GB) |
| chi | targeted+broader | 0 of 286 (0.0%) | 0 of 27 | 62.1% | 77.0% | 0 | 0 | 1 s (2 s) | 0.5 GB (0.5 GB) |
| chi | changed-packages | 99 of 286 (34.6%) | 6 of 27 | 62.1% | 52.6% | n/a | 0 | - |
| chi | ripple-cha | 9 of 286 (3.1%) | 5 of 27 | 62.1% | 70.1% | n/a | 0 | 4 s (5 s) | 1.4 GB (1.5 GB) |
| chi | ripple-rta | 15 of 286 (5.2%) | 6 of 27 | 62.1% | 65.9% | n/a | 0 | 4 s (5 s) | 1.4 GB (1.4 GB) |
| cli | targeted | 0 of 64 (0.0%) | 0 of 24 | 0.4% | 1.7% | 0 | 0 | 6 s (11 s) | 2.0 GB (2.1 GB) |
| cli | targeted+broader | 0 of 64 (0.0%) | 0 of 24 | 4.4% | 17.5% | 0 | 0 | 6 s (11 s) | 2.0 GB (2.1 GB) |
| cli | changed-packages | 29 of 64 (45.3%) | 7 of 24 | 0.3% | 0.9% | n/a | 0 | - |
| cli | ripple-cha | 0 of 64 (0.0%) | 0 of 24 | 4.4% | 18.7% | n/a | 0 | 11 s (14 s) | 4.0 GB (4.3 GB) |
| cli | ripple-rta | 1 of 64 (1.6%) | 1 of 24 | 4.4% | 18.6% | n/a | 0 | 12 s (14 s) | 4.0 GB (4.1 GB) |
| fzf | targeted | 0 of 13 (0.0%) | 0 of 7 | 2.2% | 6.8% | 0 | 0 | 1 s (1 s) | 0.5 GB (0.5 GB) |
| fzf | targeted+broader | 0 of 13 (0.0%) | 0 of 7 | 52.7% | 60.6% | 0 | 0 | 1 s (1 s) | 0.5 GB (0.5 GB) |
| fzf | changed-packages | 2 of 13 (15.4%) | 1 of 7 | 52.7% | 38.3% | n/a | 0 | - |
| fzf | ripple-cha | 0 of 13 (0.0%) | 0 of 7 | 52.7% | 58.4% | n/a | 0 | 2 s (3 s) | 0.7 GB (0.7 GB) |
| fzf | ripple-rta | 0 of 13 (0.0%) | 0 of 7 | 52.7% | 56.7% | n/a | 0 | 2 s (2 s) | 0.7 GB (0.7 GB) |
| gin | targeted | 0 of 134 (0.0%) | 0 of 28 | 21.4% | 22.7% | 0 | 0 | 2 s (2 s) | 0.9 GB (0.9 GB) |
| gin | targeted+broader | 0 of 134 (0.0%) | 0 of 28 | 65.3% | 71.4% | 0 | 0 | 2 s (2 s) | 0.9 GB (0.9 GB) |
| gin | changed-packages | 13 of 134 (9.7%) | 6 of 28 | 62.0% | 52.6% | n/a | 0 | - |
| gin | ripple-cha | 0 of 134 (0.0%) | 0 of 28 | 65.3% | 65.7% | n/a | 0 | 4 s (6 s) | 1.6 GB (1.7 GB) |
| gin | ripple-rta | 10 of 134 (7.5%) | 5 of 28 | 65.3% | 56.1% | n/a | 0 | 5 s (5 s) | 1.6 GB (1.7 GB) |
| hugo | targeted | 0 of 1242 (0.0%) | 0 of 14 | 56.8% | 53.5% | 0 | 0 | 29 s (40 s) | 8.8 GB (10.1 GB) |
| hugo | targeted+broader | 0 of 1242 (0.0%) | 0 of 14 | 96.8% | 92.5% | 0 | 0 | 29 s (40 s) | 8.8 GB (10.1 GB) |
| hugo | changed-packages | 1209 of 1242 (97.3%) | 11 of 14 | 0.5% | 1.6% | n/a | 0 | - |
| hugo | ripple-cha | 1 of 1242 (0.1%) | 1 of 14 | 96.8% | 87.8% | n/a | 0 | 682 s (1531 s) | 14.8 GB (14.9 GB) |
| hugo | ripple-rta | 6 of 1242 (0.5%) | 2 of 14 | 96.8% | 77.6% | n/a | 0 | 592 s (1322 s) | 14.9 GB (14.9 GB) |
| lazygit | targeted | 0 of 20 (0.0%) | 0 of 11 | 0.3% | 4.9% | 0 | 0 | 3 s (4 s) | 1.4 GB (1.5 GB) |
| lazygit | targeted+broader | 0 of 20 (0.0%) | 0 of 11 | 20.0% | 33.1% | 0 | 0 | 3 s (4 s) | 1.4 GB (1.5 GB) |
| lazygit | changed-packages | 4 of 20 (20.0%) | 2 of 11 | 1.5% | 3.6% | n/a | 0 | - |
| lazygit | ripple-cha | 2 of 20 (10.0%) | 1 of 11 | 20.0% | 32.6% | n/a | 0 | 6 s (8 s) | 2.0 GB (2.2 GB) |
| lazygit | ripple-rta | 2 of 20 (10.0%) | 1 of 11 | 20.0% | 32.5% | n/a | 0 | 5 s (6 s) | 1.9 GB (2.0 GB) |
| prometheus | targeted | 7 of 157 (4.5%) | 5 of 23 | 7.3% | 8.7% | 7 | 0 | 14 s (25 s) | 5.9 GB (6.2 GB) |
| prometheus | targeted+broader | 0 of 157 (0.0%) | 0 of 23 | 87.8% | 84.1% | 0 | 0 | 14 s (25 s) | 5.9 GB (6.2 GB) |
| prometheus | changed-packages | 54 of 157 (34.4%) | 12 of 23 | 1.7% | 3.4% | n/a | 0 | - |
| prometheus | ripple-cha | 0 of 157 (0.0%) | 0 of 23 | 63.9% | 59.7% | n/a | 0 | 43 s (57 s) | 12.6 GB (13.1 GB) |
| prometheus | ripple-rta | 7 of 157 (4.5%) | 4 of 23 | 63.9% | 56.1% | n/a | 0 | 39 s (54 s) | 10.1 GB (11.0 GB) |
| restic | targeted | 0 of 566 (0.0%) | 0 of 17 | 10.7% | 10.6% | 0 | 0 | 4 s (4 s) | 1.8 GB (1.9 GB) |
| restic | targeted+broader | 0 of 566 (0.0%) | 0 of 17 | 42.0% | 42.1% | 0 | 0 | 4 s (4 s) | 1.8 GB (1.9 GB) |
| restic | changed-packages | 484 of 566 (85.5%) | 10 of 17 | 4.9% | 7.1% | n/a | 0 | - |
| restic | ripple-cha | 25 of 566 (4.4%) | 4 of 17 | 27.2% | 44.0% | n/a | 0 | 10 s (14 s) | 3.4 GB (3.6 GB) |
| restic | ripple-rta | 25 of 566 (4.4%) | 4 of 17 | 27.2% | 44.0% | n/a | 0 | 9 s (10 s) | 3.1 GB (3.2 GB) |

### Missed failing tests by category of breakage

Each cell: missed failing tests / failing tests, over the breakages of that category where a test failed.

| Repository | Category | Breakages (scored) | Targeted | Targeted+broader | Changed pkgs | ripple-cha | ripple-rta |
|---|---|---|---|---|---|---|---|
| act | function | 14 (5) | 0 / 13 | 0 / 13 | 0 / 13 | 0 / 13 | 0 / 13 |
| act | constant | 14 (1) | 0 / 2 | 0 / 2 | 0 / 2 | 0 / 2 | 0 / 2 |
| act | type | 14 (0) | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 |
| act | deletion | 14 (8) | 0 / 14 | 0 / 14 | 0 / 14 | 0 / 14 | 2 / 14 |
| caddy | function | 14 (10) | 1 / 455 | 0 / 455 | 361 / 455 | 344 / 455 | 344 / 455 |
| caddy | constant | 14 (7) | 0 / 36 | 0 / 36 | 23 / 36 | 23 / 36 | 23 / 36 |
| caddy | type | 14 (5) | 0 / 27 | 0 / 27 | 27 / 27 | 26 / 27 | 26 / 27 |
| caddy | deletion | 14 (7) | 0 / 34 | 0 / 34 | 23 / 34 | 22 / 34 | 22 / 34 |
| chi | function | 14 (12) | 0 / 226 | 0 / 226 | 96 / 226 | 9 / 226 | 15 / 226 |
| chi | constant | 14 (5) | 0 / 18 | 0 / 18 | 0 / 18 | 0 / 18 | 0 / 18 |
| chi | type | 14 (1) | 0 / 5 | 0 / 5 | 0 / 5 | 0 / 5 | 0 / 5 |
| chi | deletion | 14 (9) | 0 / 37 | 0 / 37 | 3 / 37 | 0 / 37 | 0 / 37 |
| cli | function | 14 (9) | 0 / 14 | 0 / 14 | 1 / 14 | 0 / 14 | 1 / 14 |
| cli | constant | 14 (4) | 0 / 14 | 0 / 14 | 9 / 14 | 0 / 14 | 0 / 14 |
| cli | type | 14 (1) | 0 / 1 | 0 / 1 | 0 / 1 | 0 / 1 | 0 / 1 |
| cli | deletion | 14 (10) | 0 / 35 | 0 / 35 | 19 / 35 | 0 / 35 | 0 / 35 |
| fzf | function | 14 (3) | 0 / 4 | 0 / 4 | 0 / 4 | 0 / 4 | 0 / 4 |
| fzf | constant | 14 (3) | 0 / 4 | 0 / 4 | 2 / 4 | 0 / 4 | 0 / 4 |
| fzf | type | 14 (0) | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 |
| fzf | deletion | 14 (1) | 0 / 5 | 0 / 5 | 0 / 5 | 0 / 5 | 0 / 5 |
| gin | function | 14 (12) | 0 / 61 | 0 / 61 | 4 / 61 | 0 / 61 | 8 / 61 |
| gin | constant | 14 (5) | 0 / 11 | 0 / 11 | 4 / 11 | 0 / 11 | 0 / 11 |
| gin | type | 14 (0) | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 |
| gin | deletion | 14 (11) | 0 / 62 | 0 / 62 | 5 / 62 | 0 / 62 | 2 / 62 |
| hugo | function | 14 (6) | 0 / 17 | 0 / 17 | 10 / 17 | 0 / 17 | 0 / 17 |
| hugo | constant | 14 (2) | 0 / 1149 | 0 / 1149 | 1147 / 1149 | 0 / 1149 | 0 / 1149 |
| hugo | type | 14 (1) | 0 / 12 | 0 / 12 | 5 / 12 | 0 / 12 | 0 / 12 |
| hugo | deletion | 14 (5) | 0 / 64 | 0 / 64 | 47 / 64 | 1 / 64 | 6 / 64 |
| lazygit | function | 14 (6) | 0 / 10 | 0 / 10 | 4 / 10 | 2 / 10 | 2 / 10 |
| lazygit | constant | 14 (1) | 0 / 2 | 0 / 2 | 0 / 2 | 0 / 2 | 0 / 2 |
| lazygit | type | 14 (0) | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 |
| lazygit | deletion | 14 (4) | 0 / 8 | 0 / 8 | 0 / 8 | 0 / 8 | 0 / 8 |
| prometheus | function | 14 (7) | 2 / 21 | 0 / 21 | 4 / 21 | 0 / 21 | 7 / 21 |
| prometheus | constant | 14 (6) | 2 / 42 | 0 / 42 | 19 / 42 | 0 / 42 | 0 / 42 |
| prometheus | type | 14 (4) | 0 / 21 | 0 / 21 | 18 / 21 | 0 / 21 | 0 / 21 |
| prometheus | deletion | 14 (6) | 3 / 73 | 0 / 73 | 13 / 73 | 0 / 73 | 0 / 73 |
| restic | function | 14 (8) | 0 / 133 | 0 / 133 | 120 / 133 | 4 / 133 | 4 / 133 |
| restic | constant | 14 (3) | 0 / 4 | 0 / 4 | 2 / 4 | 0 / 4 | 0 / 4 |
| restic | type | 14 (1) | 0 / 1 | 0 / 1 | 1 / 1 | 0 / 1 | 0 / 1 |
| restic | deletion | 14 (5) | 0 / 428 | 0 / 428 | 361 / 428 | 21 / 428 | 21 / 428 |

### Per breakage: how many breakages each approach missed something on, and how concentrated the misses are

For each approach: breakages with any miss, the largest number of missed tests in one breakage, and the breakages that hold the misses (`id: missed`; at most 8, most first).

| Repository | Approach | Breakages with a miss | Largest single breakage | Breakages (missed tests) |
|---|---|---|---|---|
| act | targeted | 0 of 14 | 0 |  |
| act | targeted+broader | 0 of 14 | 0 |  |
| act | changed-packages | 0 of 14 | 0 |  |
| act | ripple-cha | 0 of 14 | 0 |  |
| act | ripple-rta | 1 of 14 | 2 | 44: 2 |
| caddy | targeted | 1 of 29 | 1 | 11: 1 |
| caddy | targeted+broader | 0 of 29 | 0 |  |
| caddy | changed-packages | 22 of 29 | 117 | 4: 117, 14: 98, 5: 55, 10: 52, 11: 34, 42: 20, 16: 14, 55: 7, ... 14 more |
| caddy | ripple-cha | 21 of 29 | 115 | 4: 115, 14: 96, 5: 53, 10: 45, 11: 33, 42: 20, 16: 14, 55: 7, ... 13 more |
| caddy | ripple-rta | 21 of 29 | 115 | 4: 115, 14: 96, 5: 53, 10: 45, 11: 33, 42: 20, 16: 14, 55: 7, ... 13 more |
| chi | targeted | 0 of 27 | 0 |  |
| chi | targeted+broader | 0 of 27 | 0 |  |
| chi | changed-packages | 6 of 27 | 61 | 13: 61, 12: 21, 5: 8, 9: 4, 46: 3, 4: 2 |
| chi | ripple-cha | 5 of 27 | 3 | 9: 3, 12: 2, 13: 2, 10: 1, 14: 1 |
| chi | ripple-rta | 6 of 27 | 6 | 14: 6, 9: 3, 12: 2, 13: 2, 4: 1, 10: 1 |
| cli | targeted | 0 of 24 | 0 |  |
| cli | targeted+broader | 0 of 24 | 0 |  |
| cli | changed-packages | 7 of 24 | 16 | 47: 16, 20: 4, 28: 4, 53: 2, 2: 1, 24: 1, 51: 1 |
| cli | ripple-cha | 0 of 24 | 0 |  |
| cli | ripple-rta | 1 of 24 | 1 | 4: 1 |
| fzf | targeted | 0 of 7 | 0 |  |
| fzf | targeted+broader | 0 of 7 | 0 |  |
| fzf | changed-packages | 1 of 7 | 2 | 18: 2 |
| fzf | ripple-cha | 0 of 7 | 0 |  |
| fzf | ripple-rta | 0 of 7 | 0 |  |
| gin | targeted | 0 of 28 | 0 |  |
| gin | targeted+broader | 0 of 28 | 0 |  |
| gin | changed-packages | 6 of 28 | 5 | 43: 5, 17: 3, 11: 2, 1: 1, 3: 1, 19: 1 |
| gin | ripple-cha | 0 of 28 | 0 |  |
| gin | ripple-rta | 5 of 28 | 5 | 11: 5, 53: 2, 3: 1, 4: 1, 13: 1 |
| hugo | targeted | 0 of 14 | 0 |  |
| hugo | targeted+broader | 0 of 14 | 0 |  |
| hugo | changed-packages | 11 of 14 | 1125 | 15: 1125, 49: 28, 28: 22, 55: 9, 51: 7, 35: 5, 1: 4, 53: 3, ... 3 more |
| hugo | ripple-cha | 1 of 14 | 1 | 49: 1 |
| hugo | ripple-rta | 2 of 14 | 5 | 53: 5, 49: 1 |
| lazygit | targeted | 0 of 11 | 0 |  |
| lazygit | targeted+broader | 0 of 11 | 0 |  |
| lazygit | changed-packages | 2 of 11 | 3 | 1: 3, 4: 1 |
| lazygit | ripple-cha | 1 of 11 | 2 | 11: 2 |
| lazygit | ripple-rta | 1 of 11 | 2 | 11: 2 |
| prometheus | targeted | 5 of 23 | 3 | 46: 3, 5: 1, 14: 1, 15: 1, 24: 1 |
| prometheus | targeted+broader | 0 of 23 | 0 |  |
| prometheus | changed-packages | 12 of 23 | 11 | 42: 11, 24: 7, 19: 6, 15: 5, 49: 5, 54: 5, 30: 4, 41: 3, ... 4 more |
| prometheus | ripple-cha | 0 of 23 | 0 |  |
| prometheus | ripple-rta | 4 of 23 | 3 | 3: 3, 14: 2, 2: 1, 5: 1 |
| restic | targeted | 0 of 17 | 0 |  |
| restic | targeted+broader | 0 of 17 | 0 |  |
| restic | changed-packages | 10 of 17 | 130 | 48: 130, 52: 117, 9: 116, 50: 113, 12: 2, 21: 2, 10: 1, 13: 1, ... 2 more |
| restic | ripple-cha | 4 of 17 | 13 | 48: 13, 52: 5, 9: 4, 50: 3 |
| restic | ripple-rta | 4 of 17 | 13 | 48: 13, 52: 5, 9: 4, 50: 3 |

### How much of the suite each approach selected when it selected everything

Breakages (of those with a selection) where the approach selected the whole suite, or no test at all.

| Repository | Approach | Whole suite | No test |
|---|---|---|---|
| act | targeted | 0 of 56 | 2 |
| act | targeted+broader | 0 of 56 | 0 |
| act | changed-packages | 0 of 56 | 0 |
| act | ripple-cha | 0 of 56 | 1 |
| act | ripple-rta | 0 of 56 | 2 |
| caddy | targeted | 0 of 56 | 0 |
| caddy | targeted+broader | 0 of 56 | 0 |
| caddy | changed-packages | 0 of 56 | 3 |
| caddy | ripple-cha | 0 of 56 | 0 |
| caddy | ripple-rta | 0 of 56 | 4 |
| chi | targeted | 0 of 56 | 1 |
| chi | targeted+broader | 22 of 56 | 0 |
| chi | changed-packages | 0 of 56 | 0 |
| chi | ripple-cha | 7 of 56 | 0 |
| chi | ripple-rta | 7 of 56 | 0 |
| cli | targeted | 0 of 56 | 1 |
| cli | targeted+broader | 0 of 56 | 0 |
| cli | changed-packages | 0 of 56 | 8 |
| cli | ripple-cha | 0 of 56 | 0 |
| cli | ripple-rta | 0 of 56 | 0 |
| fzf | targeted | 0 of 56 | 20 |
| fzf | targeted+broader | 1 of 56 | 0 |
| fzf | changed-packages | 0 of 56 | 0 |
| fzf | ripple-cha | 0 of 56 | 0 |
| fzf | ripple-rta | 0 of 56 | 0 |
| gin | targeted | 0 of 56 | 1 |
| gin | targeted+broader | 0 of 56 | 0 |
| gin | changed-packages | 0 of 56 | 0 |
| gin | ripple-cha | 0 of 56 | 0 |
| gin | ripple-rta | 0 of 56 | 2 |
| hugo | targeted | 0 of 56 | 4 |
| hugo | targeted+broader | 0 of 56 | 0 |
| hugo | changed-packages | 0 of 56 | 18 |
| hugo | ripple-cha | 0 of 56 | 1 |
| hugo | ripple-rta | 0 of 56 | 6 |
| lazygit | targeted | 0 of 56 | 17 |
| lazygit | targeted+broader | 0 of 56 | 10 |
| lazygit | changed-packages | 0 of 56 | 10 |
| lazygit | ripple-cha | 0 of 56 | 10 |
| lazygit | ripple-rta | 0 of 56 | 12 |
| prometheus | targeted | 0 of 56 | 1 |
| prometheus | targeted+broader | 0 of 56 | 0 |
| prometheus | changed-packages | 0 of 56 | 6 |
| prometheus | ripple-cha | 0 of 56 | 1 |
| prometheus | ripple-rta | 0 of 56 | 6 |
| restic | targeted | 0 of 56 | 2 |
| restic | targeted+broader | 0 of 56 | 2 |
| restic | changed-packages | 0 of 56 | 5 |
| restic | ripple-cha | 0 of 56 | 2 |
| restic | ripple-rta | 0 of 56 | 2 |

## Tables, old version (`ae4772b`)

### Breakages and outcomes

| Repository | Tests in the suite | Breakages | A test failed (scored) | No test failed (uncaught) | CLI analysis failed | Inconclusive | Failing tests, summed |
|---|---|---|---|---|---|---|---|
| act | 224 | 56 | 14 | 42 | 0 | 0 | 29 |
| caddy | 1093 | 56 | 29 | 27 | 0 | 0 | 552 |
| chi | 153 | 56 | 27 | 29 | 0 | 0 | 286 |
| cli | 2047 | 56 | 24 | 32 | 0 | 0 | 64 |
| fzf | 203 | 56 | 7 | 49 | 0 | 0 | 13 |
| gin | 613 | 56 | 28 | 28 | 0 | 0 | 134 |
| hugo | 2017 | 56 | 14 | 42 | 0 | 0 | 1242 |
| lazygit | 808 | 56 | 11 | 45 | 0 | 0 | 20 |
| prometheus | 2246 | 56 | 23 | 33 | 0 | 0 | 157 |
| restic | 690 | 56 | 17 | 39 | 0 | 0 | 566 |

### All repositories together

A failed analysis counts as a miss of all failing tests of its breakage.

| Approach | Failing tests selected | Share | Mean of the repositories' shares | Breakages with every failing test selected | Suite selected, mean of the repositories' medians | First-run failures, all counted |
|---|---|---|---|---|---|---|
| targeted | 2675 of 3063 | 87.3% | 86.0% | 173 of 194 | 19.3% | 2767 of 3171 |
| targeted+broader | 3063 of 3063 | 100.0% | 100.0% | 194 of 194 | 50.5% | 3171 of 3171 |
| changed-packages | 735 of 3063 | 24.0% | 57.9% | 117 of 194 | 20.2% | 743 of 3171 |
| ripple-cha | 2611 of 3063 | 85.2% | 90.7% | 162 of 194 | 49.8% | 2621 of 3171 |
| ripple-rta | 2580 of 3063 | 84.2% | 88.4% | 149 of 194 | 49.1% | 2590 of 3171 |

### Metrics per repository and approach

| Repository | Approach | Missed failures | Breakages with any miss | Suite selected, median | Suite selected, mean | Unexplained misses | Analysis failed | Analysis time, median (max) | Peak memory, median (max) |
|---|---|---|---|---|---|---|---|---|---|
| act | targeted | 2 of 29 (6.9%) | 1 of 14 | 15.2% | 12.4% | 2 | 0 | 6 s (9 s) | 2.0 GB (2.1 GB) |
| act | targeted+broader | 0 of 29 (0.0%) | 0 of 14 | 56.2% | 45.9% | 0 | 0 | 6 s (9 s) | 2.0 GB (2.1 GB) |
| act | changed-packages | 0 of 29 (0.0%) | 0 of 14 | 10.7% | 15.1% | n/a | 0 | - |
| act | ripple-cha | 0 of 29 (0.0%) | 0 of 14 | 56.2% | 45.5% | n/a | 0 | 4 s (5 s) | 1.7 GB (1.8 GB) |
| act | ripple-rta | 2 of 29 (6.9%) | 1 of 14 | 56.2% | 43.5% | n/a | 0 | 4 s (4 s) | 1.7 GB (1.8 GB) |
| caddy | targeted | 90 of 552 (16.3%) | 2 of 29 | 27.4% | 23.8% | 90 | 0 | 21 s (24 s) | 4.3 GB (4.4 GB) |
| caddy | targeted+broader | 0 of 552 (0.0%) | 0 of 29 | 76.8% | 79.3% | 0 | 0 | 21 s (24 s) | 4.3 GB (4.4 GB) |
| caddy | changed-packages | 434 of 552 (78.6%) | 22 of 29 | 5.6% | 8.8% | n/a | 0 | - |
| caddy | ripple-cha | 415 of 552 (75.2%) | 21 of 29 | 49.7% | 41.5% | n/a | 0 | 9 s (13 s) | 3.6 GB (3.7 GB) |
| caddy | ripple-rta | 415 of 552 (75.2%) | 21 of 29 | 42.5% | 38.7% | n/a | 0 | 11 s (15 s) | 3.5 GB (3.8 GB) |
| chi | targeted | 156 of 286 (54.5%) | 4 of 27 | 40.2% | 41.4% | 156 | 0 | 4 s (4 s) | 0.9 GB (0.9 GB) |
| chi | targeted+broader | 0 of 286 (0.0%) | 0 of 27 | 62.1% | 77.0% | 0 | 0 | 4 s (4 s) | 0.9 GB (0.9 GB) |
| chi | changed-packages | 99 of 286 (34.6%) | 6 of 27 | 62.1% | 52.6% | n/a | 0 | - |
| chi | ripple-cha | 9 of 286 (3.1%) | 5 of 27 | 62.1% | 70.1% | n/a | 0 | 4 s (5 s) | 1.4 GB (1.5 GB) |
| chi | ripple-rta | 15 of 286 (5.2%) | 6 of 27 | 62.1% | 65.9% | n/a | 0 | 4 s (5 s) | 1.4 GB (1.4 GB) |
| cli | targeted | 3 of 64 (4.7%) | 3 of 24 | 0.3% | 3.8% | 3 | 0 | 15 s (17 s) | 3.5 GB (3.8 GB) |
| cli | targeted+broader | 0 of 64 (0.0%) | 0 of 24 | 4.4% | 18.0% | 0 | 0 | 15 s (17 s) | 3.5 GB (3.8 GB) |
| cli | changed-packages | 29 of 64 (45.3%) | 7 of 24 | 0.3% | 0.9% | n/a | 0 | - |
| cli | ripple-cha | 0 of 64 (0.0%) | 0 of 24 | 4.4% | 18.7% | n/a | 0 | 11 s (14 s) | 4.0 GB (4.3 GB) |
| cli | ripple-rta | 1 of 64 (1.6%) | 1 of 24 | 4.4% | 18.6% | n/a | 0 | 12 s (14 s) | 4.0 GB (4.1 GB) |
| fzf | targeted | 0 of 13 (0.0%) | 0 of 7 | 5.9% | 8.6% | 0 | 0 | 3 s (3 s) | 0.7 GB (0.8 GB) |
| fzf | targeted+broader | 0 of 13 (0.0%) | 0 of 7 | 52.7% | 60.6% | 0 | 0 | 3 s (3 s) | 0.7 GB (0.8 GB) |
| fzf | changed-packages | 2 of 13 (15.4%) | 1 of 7 | 52.7% | 38.3% | n/a | 0 | - |
| fzf | ripple-cha | 0 of 13 (0.0%) | 0 of 7 | 52.7% | 58.4% | n/a | 0 | 2 s (3 s) | 0.7 GB (0.7 GB) |
| fzf | ripple-rta | 0 of 13 (0.0%) | 0 of 7 | 52.7% | 56.7% | n/a | 0 | 2 s (2 s) | 0.7 GB (0.7 GB) |
| gin | targeted | 4 of 134 (3.0%) | 2 of 28 | 18.4% | 25.6% | 4 | 0 | 7 s (8 s) | 1.8 GB (1.8 GB) |
| gin | targeted+broader | 0 of 134 (0.0%) | 0 of 28 | 65.3% | 71.4% | 0 | 0 | 7 s (8 s) | 1.8 GB (1.8 GB) |
| gin | changed-packages | 13 of 134 (9.7%) | 6 of 28 | 62.0% | 52.6% | n/a | 0 | - |
| gin | ripple-cha | 0 of 134 (0.0%) | 0 of 28 | 65.3% | 65.7% | n/a | 0 | 4 s (6 s) | 1.6 GB (1.7 GB) |
| gin | ripple-rta | 10 of 134 (7.5%) | 5 of 28 | 65.3% | 56.1% | n/a | 0 | 5 s (5 s) | 1.6 GB (1.7 GB) |
| hugo | targeted | 0 of 1242 (0.0%) | 0 of 14 | 62.9% | 52.1% | 0 | 0 | 1108 s (1936 s) | 14.9 GB (15.0 GB) |
| hugo | targeted+broader | 0 of 1242 (0.0%) | 0 of 14 | 81.9% | 82.4% | 0 | 0 | 1108 s (1936 s) | 14.9 GB (15.0 GB) |
| hugo | changed-packages | 1209 of 1242 (97.3%) | 11 of 14 | 0.5% | 1.6% | n/a | 0 | - |
| hugo | ripple-cha | 1 of 1242 (0.1%) | 1 of 14 | 96.8% | 87.8% | n/a | 0 | 682 s (1531 s) | 14.8 GB (14.9 GB) |
| hugo | ripple-rta | 6 of 1242 (0.5%) | 2 of 14 | 96.8% | 77.6% | n/a | 0 | 592 s (1322 s) | 14.9 GB (14.9 GB) |
| lazygit | targeted | 5 of 20 (25.0%) | 1 of 11 | 4.4% | 12.1% | 5 | 0 | 9 s (11 s) | 2.3 GB (2.4 GB) |
| lazygit | targeted+broader | 0 of 20 (0.0%) | 0 of 11 | 20.0% | 33.1% | 0 | 0 | 9 s (11 s) | 2.3 GB (2.4 GB) |
| lazygit | changed-packages | 4 of 20 (20.0%) | 2 of 11 | 1.5% | 3.6% | n/a | 0 | - |
| lazygit | ripple-cha | 2 of 20 (10.0%) | 1 of 11 | 20.0% | 32.6% | n/a | 0 | 6 s (8 s) | 2.0 GB (2.2 GB) |
| lazygit | ripple-rta | 2 of 20 (10.0%) | 1 of 11 | 20.0% | 32.5% | n/a | 0 | 5 s (6 s) | 1.9 GB (2.0 GB) |
| prometheus | targeted | 15 of 157 (9.6%) | 7 of 23 | 4.7% | 18.0% | 15 | 0 | 119 s (194 s) | 14.7 GB (14.9 GB) |
| prometheus | targeted+broader | 0 of 157 (0.0%) | 0 of 23 | 53.3% | 39.2% | 0 | 0 | 119 s (194 s) | 14.7 GB (14.9 GB) |
| prometheus | changed-packages | 54 of 157 (34.4%) | 12 of 23 | 1.7% | 3.4% | n/a | 0 | - |
| prometheus | ripple-cha | 0 of 157 (0.0%) | 0 of 23 | 63.9% | 59.7% | n/a | 0 | 43 s (57 s) | 12.6 GB (13.1 GB) |
| prometheus | ripple-rta | 7 of 157 (4.5%) | 4 of 23 | 63.9% | 56.1% | n/a | 0 | 39 s (54 s) | 10.1 GB (11.0 GB) |
| restic | targeted | 113 of 566 (20.0%) | 1 of 17 | 14.1% | 19.0% | 113 | 0 | 26 s (31 s) | 4.5 GB (4.8 GB) |
| restic | targeted+broader | 0 of 566 (0.0%) | 0 of 17 | 32.5% | 39.5% | 0 | 0 | 26 s (31 s) | 4.5 GB (4.8 GB) |
| restic | changed-packages | 484 of 566 (85.5%) | 10 of 17 | 4.9% | 7.1% | n/a | 0 | - |
| restic | ripple-cha | 25 of 566 (4.4%) | 4 of 17 | 27.2% | 44.0% | n/a | 0 | 10 s (14 s) | 3.4 GB (3.6 GB) |
| restic | ripple-rta | 25 of 566 (4.4%) | 4 of 17 | 27.2% | 44.0% | n/a | 0 | 9 s (10 s) | 3.1 GB (3.2 GB) |

### Missed failing tests by category of breakage

Each cell: missed failing tests / failing tests, over the breakages of that category where a test failed.

| Repository | Category | Breakages (scored) | Targeted | Targeted+broader | Changed pkgs | ripple-cha | ripple-rta |
|---|---|---|---|---|---|---|---|
| act | function | 14 (5) | 0 / 13 | 0 / 13 | 0 / 13 | 0 / 13 | 0 / 13 |
| act | constant | 14 (1) | 2 / 2 | 0 / 2 | 0 / 2 | 0 / 2 | 0 / 2 |
| act | type | 14 (0) | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 |
| act | deletion | 14 (8) | 0 / 14 | 0 / 14 | 0 / 14 | 0 / 14 | 2 / 14 |
| caddy | function | 14 (10) | 90 / 455 | 0 / 455 | 361 / 455 | 344 / 455 | 344 / 455 |
| caddy | constant | 14 (7) | 0 / 36 | 0 / 36 | 23 / 36 | 23 / 36 | 23 / 36 |
| caddy | type | 14 (5) | 0 / 27 | 0 / 27 | 27 / 27 | 26 / 27 | 26 / 27 |
| caddy | deletion | 14 (7) | 0 / 34 | 0 / 34 | 23 / 34 | 22 / 34 | 22 / 34 |
| chi | function | 14 (12) | 154 / 226 | 0 / 226 | 96 / 226 | 9 / 226 | 15 / 226 |
| chi | constant | 14 (5) | 0 / 18 | 0 / 18 | 0 / 18 | 0 / 18 | 0 / 18 |
| chi | type | 14 (1) | 0 / 5 | 0 / 5 | 0 / 5 | 0 / 5 | 0 / 5 |
| chi | deletion | 14 (9) | 2 / 37 | 0 / 37 | 3 / 37 | 0 / 37 | 0 / 37 |
| cli | function | 14 (9) | 2 / 14 | 0 / 14 | 1 / 14 | 0 / 14 | 1 / 14 |
| cli | constant | 14 (4) | 0 / 14 | 0 / 14 | 9 / 14 | 0 / 14 | 0 / 14 |
| cli | type | 14 (1) | 0 / 1 | 0 / 1 | 0 / 1 | 0 / 1 | 0 / 1 |
| cli | deletion | 14 (10) | 1 / 35 | 0 / 35 | 19 / 35 | 0 / 35 | 0 / 35 |
| fzf | function | 14 (3) | 0 / 4 | 0 / 4 | 0 / 4 | 0 / 4 | 0 / 4 |
| fzf | constant | 14 (3) | 0 / 4 | 0 / 4 | 2 / 4 | 0 / 4 | 0 / 4 |
| fzf | type | 14 (0) | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 |
| fzf | deletion | 14 (1) | 0 / 5 | 0 / 5 | 0 / 5 | 0 / 5 | 0 / 5 |
| gin | function | 14 (12) | 2 / 61 | 0 / 61 | 4 / 61 | 0 / 61 | 8 / 61 |
| gin | constant | 14 (5) | 0 / 11 | 0 / 11 | 4 / 11 | 0 / 11 | 0 / 11 |
| gin | type | 14 (0) | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 |
| gin | deletion | 14 (11) | 2 / 62 | 0 / 62 | 5 / 62 | 0 / 62 | 2 / 62 |
| hugo | function | 14 (6) | 0 / 17 | 0 / 17 | 10 / 17 | 0 / 17 | 0 / 17 |
| hugo | constant | 14 (2) | 0 / 1149 | 0 / 1149 | 1147 / 1149 | 0 / 1149 | 0 / 1149 |
| hugo | type | 14 (1) | 0 / 12 | 0 / 12 | 5 / 12 | 0 / 12 | 0 / 12 |
| hugo | deletion | 14 (5) | 0 / 64 | 0 / 64 | 47 / 64 | 1 / 64 | 6 / 64 |
| lazygit | function | 14 (6) | 0 / 10 | 0 / 10 | 4 / 10 | 2 / 10 | 2 / 10 |
| lazygit | constant | 14 (1) | 0 / 2 | 0 / 2 | 0 / 2 | 0 / 2 | 0 / 2 |
| lazygit | type | 14 (0) | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 |
| lazygit | deletion | 14 (4) | 5 / 8 | 0 / 8 | 0 / 8 | 0 / 8 | 0 / 8 |
| prometheus | function | 14 (7) | 2 / 21 | 0 / 21 | 4 / 21 | 0 / 21 | 7 / 21 |
| prometheus | constant | 14 (6) | 2 / 42 | 0 / 42 | 19 / 42 | 0 / 42 | 0 / 42 |
| prometheus | type | 14 (4) | 2 / 21 | 0 / 21 | 18 / 21 | 0 / 21 | 0 / 21 |
| prometheus | deletion | 14 (6) | 9 / 73 | 0 / 73 | 13 / 73 | 0 / 73 | 0 / 73 |
| restic | function | 14 (8) | 0 / 133 | 0 / 133 | 120 / 133 | 4 / 133 | 4 / 133 |
| restic | constant | 14 (3) | 0 / 4 | 0 / 4 | 2 / 4 | 0 / 4 | 0 / 4 |
| restic | type | 14 (1) | 0 / 1 | 0 / 1 | 1 / 1 | 0 / 1 | 0 / 1 |
| restic | deletion | 14 (5) | 113 / 428 | 0 / 428 | 361 / 428 | 21 / 428 | 21 / 428 |

### Per breakage: how many breakages each approach missed something on, and how concentrated the misses are

For each approach: breakages with any miss, the largest number of missed tests in one breakage, and the breakages that hold the misses (`id: missed`; at most 8, most first).

| Repository | Approach | Breakages with a miss | Largest single breakage | Breakages (missed tests) |
|---|---|---|---|---|
| act | targeted | 1 of 14 | 2 | 21: 2 |
| act | targeted+broader | 0 of 14 | 0 |  |
| act | changed-packages | 0 of 14 | 0 |  |
| act | ripple-cha | 0 of 14 | 0 |  |
| act | ripple-rta | 1 of 14 | 2 | 44: 2 |
| caddy | targeted | 2 of 29 | 55 | 10: 55, 11: 35 |
| caddy | targeted+broader | 0 of 29 | 0 |  |
| caddy | changed-packages | 22 of 29 | 117 | 4: 117, 14: 98, 5: 55, 10: 52, 11: 34, 42: 20, 16: 14, 55: 7, ... 14 more |
| caddy | ripple-cha | 21 of 29 | 115 | 4: 115, 14: 96, 5: 53, 10: 45, 11: 33, 42: 20, 16: 14, 55: 7, ... 13 more |
| caddy | ripple-rta | 21 of 29 | 115 | 4: 115, 14: 96, 5: 53, 10: 45, 11: 33, 42: 20, 16: 14, 55: 7, ... 13 more |
| chi | targeted | 4 of 27 | 109 | 13: 109, 12: 42, 7: 3, 51: 2 |
| chi | targeted+broader | 0 of 27 | 0 |  |
| chi | changed-packages | 6 of 27 | 61 | 13: 61, 12: 21, 5: 8, 9: 4, 46: 3, 4: 2 |
| chi | ripple-cha | 5 of 27 | 3 | 9: 3, 12: 2, 13: 2, 10: 1, 14: 1 |
| chi | ripple-rta | 6 of 27 | 6 | 14: 6, 9: 3, 12: 2, 13: 2, 4: 1, 10: 1 |
| cli | targeted | 3 of 24 | 1 | 2: 1, 14: 1, 51: 1 |
| cli | targeted+broader | 0 of 24 | 0 |  |
| cli | changed-packages | 7 of 24 | 16 | 47: 16, 20: 4, 28: 4, 53: 2, 2: 1, 24: 1, 51: 1 |
| cli | ripple-cha | 0 of 24 | 0 |  |
| cli | ripple-rta | 1 of 24 | 1 | 4: 1 |
| fzf | targeted | 0 of 7 | 0 |  |
| fzf | targeted+broader | 0 of 7 | 0 |  |
| fzf | changed-packages | 1 of 7 | 2 | 18: 2 |
| fzf | ripple-cha | 0 of 7 | 0 |  |
| fzf | ripple-rta | 0 of 7 | 0 |  |
| gin | targeted | 2 of 28 | 2 | 8: 2, 44: 2 |
| gin | targeted+broader | 0 of 28 | 0 |  |
| gin | changed-packages | 6 of 28 | 5 | 43: 5, 17: 3, 11: 2, 1: 1, 3: 1, 19: 1 |
| gin | ripple-cha | 0 of 28 | 0 |  |
| gin | ripple-rta | 5 of 28 | 5 | 11: 5, 53: 2, 3: 1, 4: 1, 13: 1 |
| hugo | targeted | 0 of 14 | 0 |  |
| hugo | targeted+broader | 0 of 14 | 0 |  |
| hugo | changed-packages | 11 of 14 | 1125 | 15: 1125, 49: 28, 28: 22, 55: 9, 51: 7, 35: 5, 1: 4, 53: 3, ... 3 more |
| hugo | ripple-cha | 1 of 14 | 1 | 49: 1 |
| hugo | ripple-rta | 2 of 14 | 5 | 53: 5, 49: 1 |
| lazygit | targeted | 1 of 11 | 5 | 46: 5 |
| lazygit | targeted+broader | 0 of 11 | 0 |  |
| lazygit | changed-packages | 2 of 11 | 3 | 1: 3, 4: 1 |
| lazygit | ripple-cha | 1 of 11 | 2 | 11: 2 |
| lazygit | ripple-rta | 1 of 11 | 2 | 11: 2 |
| prometheus | targeted | 7 of 23 | 5 | 54: 5, 46: 4, 41: 2, 5: 1, 14: 1, 15: 1, 24: 1 |
| prometheus | targeted+broader | 0 of 23 | 0 |  |
| prometheus | changed-packages | 12 of 23 | 11 | 42: 11, 24: 7, 19: 6, 15: 5, 49: 5, 54: 5, 30: 4, 41: 3, ... 4 more |
| prometheus | ripple-cha | 0 of 23 | 0 |  |
| prometheus | ripple-rta | 4 of 23 | 3 | 3: 3, 14: 2, 2: 1, 5: 1 |
| restic | targeted | 1 of 17 | 113 | 50: 113 |
| restic | targeted+broader | 0 of 17 | 0 |  |
| restic | changed-packages | 10 of 17 | 130 | 48: 130, 52: 117, 9: 116, 50: 113, 12: 2, 21: 2, 10: 1, 13: 1, ... 2 more |
| restic | ripple-cha | 4 of 17 | 13 | 48: 13, 52: 5, 9: 4, 50: 3 |
| restic | ripple-rta | 4 of 17 | 13 | 48: 13, 52: 5, 9: 4, 50: 3 |

### How much of the suite each approach selected when it selected everything

Breakages (of those with a selection) where the approach selected the whole suite, or no test at all.

| Repository | Approach | Whole suite | No test |
|---|---|---|---|
| act | targeted | 0 of 56 | 11 |
| act | targeted+broader | 0 of 56 | 0 |
| act | changed-packages | 0 of 56 | 0 |
| act | ripple-cha | 0 of 56 | 1 |
| act | ripple-rta | 0 of 56 | 2 |
| caddy | targeted | 0 of 56 | 5 |
| caddy | targeted+broader | 0 of 56 | 0 |
| caddy | changed-packages | 0 of 56 | 3 |
| caddy | ripple-cha | 0 of 56 | 0 |
| caddy | ripple-rta | 0 of 56 | 4 |
| chi | targeted | 0 of 56 | 3 |
| chi | targeted+broader | 22 of 56 | 0 |
| chi | changed-packages | 0 of 56 | 0 |
| chi | ripple-cha | 7 of 56 | 0 |
| chi | ripple-rta | 7 of 56 | 0 |
| cli | targeted | 0 of 56 | 8 |
| cli | targeted+broader | 0 of 56 | 0 |
| cli | changed-packages | 0 of 56 | 8 |
| cli | ripple-cha | 0 of 56 | 0 |
| cli | ripple-rta | 0 of 56 | 0 |
| fzf | targeted | 0 of 56 | 9 |
| fzf | targeted+broader | 1 of 56 | 0 |
| fzf | changed-packages | 0 of 56 | 0 |
| fzf | ripple-cha | 0 of 56 | 0 |
| fzf | ripple-rta | 0 of 56 | 0 |
| gin | targeted | 0 of 56 | 1 |
| gin | targeted+broader | 0 of 56 | 0 |
| gin | changed-packages | 0 of 56 | 0 |
| gin | ripple-cha | 0 of 56 | 0 |
| gin | ripple-rta | 0 of 56 | 2 |
| hugo | targeted | 0 of 56 | 7 |
| hugo | targeted+broader | 0 of 56 | 0 |
| hugo | changed-packages | 0 of 56 | 18 |
| hugo | ripple-cha | 0 of 56 | 1 |
| hugo | ripple-rta | 0 of 56 | 6 |
| lazygit | targeted | 0 of 56 | 10 |
| lazygit | targeted+broader | 0 of 56 | 10 |
| lazygit | changed-packages | 0 of 56 | 10 |
| lazygit | ripple-cha | 0 of 56 | 10 |
| lazygit | ripple-rta | 0 of 56 | 12 |
| prometheus | targeted | 0 of 56 | 8 |
| prometheus | targeted+broader | 0 of 56 | 0 |
| prometheus | changed-packages | 0 of 56 | 6 |
| prometheus | ripple-cha | 0 of 56 | 1 |
| prometheus | ripple-rta | 0 of 56 | 6 |
| restic | targeted | 0 of 56 | 3 |
| restic | targeted+broader | 0 of 56 | 2 |
| restic | changed-packages | 0 of 56 | 5 |
| restic | ripple-cha | 0 of 56 | 2 |
| restic | ripple-rta | 0 of 56 | 2 |

## After the evaluation

Two later changes to the planner were checked against the same 560 faults, by planning each one again and comparing the targeted tests with the
stored failing tests. The planner was changed because of these faults, so the result shows that nothing got worse. It is not a new
measurement, and the tables above are not changed.

- Tests that start their own test program are tied to its `TestMain`.
- Functions that start-up code keeps in a variable, slice, map or field and calls from there are followed.

The targeted tests now miss 1 of 3,063 failing tests, the one of Caddy.

| Repository | Targeted tests over all 56 faults, before | After |
|---|---|---|
| Prometheus | 11,709 | 12,959 |
| Hugo | 64,796 | 65,026 |
| chi | 2,309 | 2,138 |
| The other seven | 34,498 | 34,498 |

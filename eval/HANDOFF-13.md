# Hand-over of ticket #13 (evaluate chi, restic and GitHub CLI; compare with ripple; write the report)

**State: unfinished.** The evaluator is built and unit-tested; no final results exist. Nothing in `eval/handoff/` is a result to
publish. `eval/results/chi-seed1*` is still the older #25 run (old CLI, older operators) and must be replaced. `REPORT.md` is not written.

## Done
- Evaluator (`eval/`): repos `chi`, `restic`, `cli` in `repos` (`main.go`); stages (`-stages suite,ripple,plan`); ripple adapter (`ripple.go`);
  new type operators; per-approach scoring (`score.go`); combined tables (`-summary`, `summary.go`); README "Evaluation" section.
- Unit tests with hand-computed answers (`go test ./eval`, no Docker/network): tags, operators rotation, ripple parsing and selection under `go test -run` rules,
  plan hash, scoring and aggregation with failed analyses.
- The fixed CLI (PR #26, `800fc35`) is merged into the branch. `cmd/` and `internal/` are untouched by this work.
- Baselines (5 unchanged runs each): chi 153 stable tests, 0 excluded; restic 690 stable, 27 excluded; cli 2047 stable, 7 excluded.
- chi: sample of 30 drawn (seed 1, new operators); all 30 suite outcomes and all 60 ripple runs (cha, rta) finished; plans of the fixed CLI for breakages 1-7 only.

## Not done
- Plans of the fixed CLI for chi 8-30, and everything for restic and cli: sampling (n=20), ripple, suites, plans.
- `-verify` (chi full; restic/cli a subset, e.g. `-verify-n 5`).
- Causes of every missed failure; ripple hand-checks; `eval/results/REPORT.md`; per-repo findings files; proposed targets; link from README.
- No score of any kind has been looked at, deliberately.

## Run from a clean machine
Needs Linux, Docker, git, network, host Go >= 1.27.3 (cli's go.mod needs it; `GOTOOLCHAIN=local`), about 16 GB RAM. Run from the repo root.
Seed 1 everywhere. Repos (full hashes are recorded in results): chi `https://github.com/go-chi/chi.git` `7a71d40`; restic `https://github.com/restic/restic.git` `c1812b9f`;
cli `https://github.com/cli/cli.git` `0c8853fe5` (root module only); ripple `https://github.com/urechandro/ripple.git` `7b51a4da7b1b1de556efa886d114d3ad49c7ab14`.
Docker images by digest: default `golang@sha256:d82c8c8d...adeb0` (Go 1.26.12, `main.go`/`run.go`); cli uses `golang@sha256:dc0963f3...84b0` (golang:1.27.3-bookworm).
```
export GOTOOLCHAIN=local
go build -o /tmp/rv-eval ./eval
W=$HOME/eval-work   # any directory; shared by the three runs
# optional: reuse the finished chi stages (same seed, n, commit; same sampling code)
mkdir -p $W/chi/suites $W/chi/ripple
cp eval/handoff/chi/{baseline,breakages,meta}.json $W/chi/
cp eval/handoff/chi/suites/*.json $W/chi/suites/ ; cp eval/handoff/chi/ripple/*.json $W/chi/ripple/
# optional: reuse the restic and cli baselines (delete nothing else)
mkdir -p $W/restic $W/cli; cp eval/handoff/restic/baseline.json $W/restic/; cp eval/handoff/cli/baseline.json $W/cli/
# one after another (the machine was shared and loaded; analyses also take a lock in $W)
/tmp/rv-eval -repo chi    -seed 1 -n 30 -work $W -out eval/results -verify
/tmp/rv-eval -repo restic -seed 1 -n 20 -work $W -out eval/results
/tmp/rv-eval -repo cli    -seed 1 -n 20 -work $W -out eval/results
# afterwards, a determinism check on a subset: add -verify -verify-n 5
/tmp/rv-eval -summary chi,restic,cli -seed 1 -out eval/results     # tables for REPORT.md
```
Caveats for the restore: the restored chi files make sense only for that exact sample (`breakages.json`, `meta.json` n=30). The baseline files are
valid whatever n is, but `meta.json` of restic/cli must not be copied (it said n=30). The chi plans of the fixed CLI are in `handoff/chi/analyses-fixed-cli/`
(the evaluator keeps plans in `<work>/chi/analyses/<12 hex of the CLI source trees>/`, `NNN.json` plus `plans/NNN.json` raw plans, which are not in the hand-over);
copying them back needs the raw plans too, so just rerun the plan stage (chi plans take about 20 s each on a quiet machine).
Resume works at any time: finished stages of finished breakages are skipped.

## n = 20 for restic and cli (decided from time, before any score was seen)
The brief allows cutting n (not below 20) if a repository would take over ~6 h. Estimates: restic's CLI took 10 min wall (4.2 GB) for a constant change on a loaded
machine (a removal is about twice that), plus 2 ripple runs (about 1-2 min each when quiet), a ~1-min suite and the compile checks of sampling; cli's CLI took 1.5 min (3.6 GB)
but each compile check of sampling is ~4 min quiet, its suite 3-4 min, and a ripple run 1-3 min. Both exceed 6 h for n=30, so both use n=20 (5 per category).
The load was extreme (load average 50-90 from other users) and made it worse. An aborted n=30 sampling was thrown away unscored. chi keeps n=30 (finished).
Sampling rules are fixed, seed 1 only; second seed (2) was not started.

## Design decisions and reasons
- **Stages** (`suites/`, `ripple/`, `analyses/<CLI hash>/`): the suite outcome and ripple selections do not depend on the CLI; plans are kept per CLI version, so a CLI change repeats only plans. Results are assembled from disk (`assemble`), scoring is recomputed each time.
- **Plan hash** ignores exactly the top-level `analysis_ms` (`planHash`); a nested field of that name would count. `-verify-n K` re-plans only K breakages and skips re-sampling (needs a Docker compile check per candidate).
- **Host environment of the CLI and ripple**: `GOMAXPROCS=8 GOMODCACHE=<work>/<repo>/gomod GOPROXY=off GOTOOLCHAIN=local GOENV=off GOFLAGS=` (static analysis only, no network; the module cache is the one the container filled). Recorded in the results.
- **One analysis at a time** across all evaluator processes (`flock` on `<work>/.analysis.lock`; lock wait is not in the time). Ripple build is locked too (`_ripple/.setup.lock`).
- **Timeouts**: limits raised (suite 40 min, analyses 90 min, sampling compile check 30 min). A suite, CLI or ripple run that hits its limit (or cannot start) is repeated up to 3 times in all; if it still fails it is reported as `inconclusive` (suite) or `analysis_failed` (CLI/ripple), never as a catch or a miss. In the aborted sampling two cli candidates were rejected as "compile check timed out" at the old 10-min limit under load; that is why the limit was raised.
- **Type operators** (new; rules fixed): `tag-rename` (renames the key in an existing json/yaml/toml/mapstructure tag: `name` -> `name_x`; skips `-` and empty names), `tag-omitempty` (drops `,omitempty` as a whole option), `embedded-drop` (removes an embedded field); `struct-tag` now only adds `json:"-"` to untagged exported fields (it used to append `_x` to the last option, which did not rename the key when options existed); `field-type`, `field-order`, `type-definition`, `interface-method` unchanged. Reason: all 7 chi type breakages of #25 were behaviour-neutral. On chi no existing json/yaml tags exist, and `embedded-drop`/`field-type` candidates were rejected as not compiling, so chi's type category is still mostly layout changes (field-order 2, struct-tag 2, type-definition 2, interface-method 1): do not expect chi to show the effect; restic and cli should.
- **Sampling rotation**: the operator that takes the first turn in a category is drawn with the seed (`first`), so with more operators than the share the alphabetically last is not dropped for good.
- **ripple, how it was run**: built at the pinned commit; `ripple -json -method M -depth -1` with no `-run` (it only lists; nothing is executed), default `-skip integration`, in the working tree (it finds the change with `git diff HEAD`). Both methods are measured, `ripple-cha` (README's CI recommendation: "conservative, never misses") and `ripple-rta` (README: slower, more precise). The brief asked for the mode it recommends for precision: that is rta by the README, but its CI recommendation is cha; report both and say so.
- **ripple adapter** (`RippleSelect`): a package without `run_filter` runs all its tests; with a filter, a test runs iff the filter, as an unanchored regular expression, matches its top-level name (so `TestA` also runs `TestAB`; closure names such as `TestX$1` match nothing; an invalid regexp runs nothing). Skipped (`integration`) packages run nothing. Examples and fuzz tests are never named by ripple, only selected by whole-package runs or accidental matches. Packages outside the root module are ignored.
- **ripple failure**: exit != 0, unparsable output, or a `warning:` line about the root module (ripple prints warnings and goes on with a partial program) is a failed analysis, reported apart. Warnings naming a nested module's files or directory (chi `_examples/*`, cli `script/ghmock` and others; they cannot be loaded without network) are dropped (`RootModuleWarnings`) and counted as `ignored_warnings`.
- **Scoring per approach**: a failed CLI analysis (exit 1/2) removes only targeted and targeted+broader for that breakage; changed-packages and ripple are still scored. An approach's breakage count (`scored_breakages`) is its own denominator.
- **Timings**: wall time is unreliable (load average 25-90 from other users; one ripple run took 2672 s). User + system CPU time and peak memory are the robust numbers; take a controlled timing on a quiet machine (3 runs per tool on one breakage per repo) and say so in the report.

## Known issues and observations (no score looked at)
- Baseline exclusions, with reasons found by rerunning in the same container: restic `cmd/restic` TestMount, TestMountSameTimestamps (no `fusermount`), TestStdinFromCommand, TestStdinFromCommandNoOutput (no `python`); `internal/fs` TestNodeRestoreAt (writes into the read-only source directory), TestLchown (chown needs root; not re-investigated); 22 tests skipped in every run (external services, Windows). cli: `pkg/cmd/codespace` TestGenerateAutomaticSSHKeys, TestPendingOperationDisallowsSSH, TestSelectSSHKeys (ssh needs a passwd entry for uid 1000, absent in the container); 4 skipped in every run. Full lists are in the `baseline.json` files. Git is present in both images.
- ripple's `-depth -1` selects almost the whole chi suite for most breakages (151 of 153 tests in several cha runs), rta fewer (91-95); that is a share-selected result, to be reported as is.
- ripple prints closure names (`TestMuxBasic$1$1`) in its test lists because the call graph reaches closures; they match no test. Whether a real test is lost this way is for the adapter's hand-checks (not done).
- Machine: other users' jobs gave load averages of 25-90; containers `tera24-umami-pg` and `tera26-pg` (not mine) were seen running earlier, but both were absent from `docker ps -a` after my runs stopped; I never touched them (my docker calls only name `rv-eval-*`).
- Trial CLI times (older CLI, loaded machine, not scored): restic 10 min 27 s, 4.2 GB; cli 1 min 34 s, 3.6 GB; fixed CLI on cli 115 s. The CLI on chi took 126-386 s per plan under load (20 s quiet).
- Git history of this branch has two commits with the same message ("a run that hits its time limit..."); the first did not compile (missing constant), the second fixes it.

## How REPORT.md should be produced
Run the three evaluations; each writes `eval/results/<repo>-seed1.{json,md}`. `go run ./eval -summary chi,restic,cli -seed 1` prints the combined tables
(outcomes; metrics per repository and approach with time and memory; by category; per-breakage concentration; whole-suite selections), generated only from the JSON files.
Write the causes by hand in `eval/results/<repo>-seed1-causes.json` (`"<breakage>:<dir>::<Test>"`) before the `.md` is regenerated; a miss without one prints NOT EXPLAINED.
REPORT.md (hand-written around the generated tables): what was measured; one table; by category; every miss of our tool grouped by cause; ripple's misses and strengths (checked by hand against its raw output; the adapter must not be the cause); limits (breakages may not resemble bugs; these repos only; small samples; misses cluster; targeted+broader can be perfect by selecting everything); n=20 decision, raised limits and load stated; reproduction; proposed targets marked as proposals. Link the per-repository results from it and link REPORT.md from README.

## Saved files
`eval/handoff/` (all partial, home paths replaced): `chi/{baseline,breakages,meta}.json` (baseline, the 30-breakage sample with diffs, run identity); `chi/suites/NNN.json` (failing/not-observed tests per breakage);
`chi/ripple/<mode>-NNN.json` (ripple run: exit, time, memory, warnings, info, selected tests); `chi/analyses-fixed-cli/` (7 plans' summaries and the environment of the fixed CLI);
`restic/baseline.json`, `cli/baseline.json`; `logs/` (run logs; times are loaded-machine times).
Work-directory layout of a live run: `<work>/<repo>/{src,gocache,gomod,reverberations,baseline.json,breakages.json,meta.json,suites,ripple,analyses/<hash>/}`, `<work>/_ripple/`.

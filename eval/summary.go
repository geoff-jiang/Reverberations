package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// summarize reads the results JSON of several repositories and writes the
// combined tables of the report. Nothing in it is computed from anything but the
// results files, so the tables in REPORT.md can be regenerated and compared.
func summarize(dir string, repoNames []string, seed uint64) (string, error) {
	var all []*Results
	for _, name := range repoNames {
		var r Results
		if err := readJSON(filepath.Join(dir, fmt.Sprintf("%s-seed%d.json", name, seed)), &r); err != nil {
			return "", fmt.Errorf("%s: %v", name, err)
		}
		all = append(all, &r)
	}
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f, a...) }

	w("### Breakages and outcomes\n\n| Repository | Tests in the suite | Breakages | A test failed (scored) | No test failed (uncaught) | CLI analysis failed | Inconclusive | Failing tests, summed |\n|---|---|---|---|---|---|---|---|\n")
	for _, r := range all {
		fail := 0
		for _, rec := range r.Breakages {
			if rec.Score.Status != statusUnsure {
				fail += rec.Score.Failing
			}
		}
		t := r.Totals
		w("| %s | %d | %d | %d | %d | %d | %d | %d |\n", r.Repo, len(r.Baseline.Universe), t.Breakages, t.Scored, t.Uncaught, t.AnalysisFailed, t.Inconclusive, fail)
	}

	overall(&b, all)

	w("\n### Metrics per repository and approach\n\n")
	w("| Repository | Approach | Missed failures | Breakages with any miss | Suite selected, median | Suite selected, mean | Unexplained misses | Analysis failed | Analysis time, median (max) | Peak memory, median (max) |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range all {
		for _, a := range r.Totals.Approaches {
			cost := "-"
			switch {
			case a.Name == Targeted || a.Name == WithBroader:
				cost = costCells(r.Cost) // one analysis serves both tiers
			case a.Name == RippleCHA || a.Name == RippleRTA:
				cost = costCells(r.RippleCost[a.Name])
			}
			un := "n/a"
			if a.HasPlan {
				un = fmt.Sprint(a.Unexplained)
			}
			w("| %s | %s | %d of %d (%s) | %d of %d | %s | %s | %s | %d | %s |\n", r.Repo, a.Name, a.Missed, a.Failing, pct(a.MissShare), a.BreakagesWithMiss, a.Scored, pct(a.SelectedMedian), pct(a.SelectedMean), un, a.AnalysisFailed, cost)
		}
	}

	w("\n### Missed failing tests by category of breakage\n\nEach cell: missed failing tests / failing tests, over the breakages of that category where a test failed.\n\n")
	w("| Repository | Category | Breakages (scored) | Targeted | Targeted+broader | Changed pkgs | ripple-cha | ripple-rta |\n|---|---|---|---|---|---|---|---|\n")
	for _, r := range all {
		for _, cat := range Categories {
			var n, sc, fail int
			miss := map[string]int{}
			for _, rec := range r.Breakages {
				if rec.Category != cat {
					continue
				}
				n++
				if rec.Score.Status == statusScored || (rec.Score.Status == statusFailed && rec.Score.Failing > 0) {
					sc++
					fail += rec.Score.Failing
					for name, a := range rec.Score.Approaches {
						miss[name] += len(a.Missed)
					}
				}
			}
			cell := func(name string) string { return fmt.Sprintf("%d / %d", miss[name], fail) }
			w("| %s | %s | %d (%d) | %s | %s | %s | %s | %s |\n", r.Repo, cat, n, sc, cell(Targeted), cell(WithBroader), cell(ChangedOnly), cell(RippleCHA), cell(RippleRTA))
		}
	}

	w("\n### Per breakage: how many breakages each approach missed something on, and how concentrated the misses are\n\n")
	w("For each approach: breakages with any miss, the largest number of missed tests in one breakage, and the breakages that hold the misses (`id: missed`; at most 8, most first).\n\n")
	w("| Repository | Approach | Breakages with a miss | Largest single breakage | Breakages (missed tests) |\n|---|---|---|---|---|\n")
	for _, r := range all {
		for _, a := range r.Totals.Approaches {
			type pair struct{ id, n int }
			var ps []pair
			for _, rec := range r.Breakages {
				if x, ok := rec.Score.Approaches[a.Name]; ok && len(x.Missed) > 0 && rec.Score.Failing > 0 {
					ps = append(ps, pair{rec.ID, len(x.Missed)})
				}
			}
			sort.SliceStable(ps, func(i, j int) bool { return ps[i].n > ps[j].n })
			var parts []string
			for i, p := range ps {
				if i == 8 {
					parts = append(parts, fmt.Sprintf("... %d more", len(ps)-8))
					break
				}
				parts = append(parts, fmt.Sprintf("%d: %d", p.id, p.n))
			}
			largest := 0
			if len(ps) > 0 {
				largest = ps[0].n
			}
			w("| %s | %s | %d of %d | %d | %s |\n", r.Repo, a.Name, len(ps), a.Scored, largest, strings.Join(parts, ", "))
		}
	}

	w("\n### How much of the suite each approach selected when it selected everything\n\nBreakages (of those with a selection) where the approach selected the whole suite, or no test at all.\n\n")
	w("| Repository | Approach | Whole suite | No test |\n|---|---|---|---|\n")
	for _, r := range all {
		for _, a := range r.Totals.Approaches {
			var whole, none int
			for _, rec := range r.Breakages {
				if x, ok := rec.Score.Approaches[a.Name]; ok {
					if x.Share >= 0.9999 {
						whole++
					}
					if x.Selected == 0 {
						none++
					}
				}
			}
			w("| %s | %s | %d of %d | %d |\n", r.Repo, a.Name, whole, a.Selections, none)
		}
	}
	return b.String(), nil
}

func costCells(c Cost) string {
	return fmt.Sprintf("%.0f s (%.0f s) | %.1f GB (%.1f GB)", c.WallMedianS, c.WallMaxS, c.RSSMedianMB/1024, c.RSSMaxMB/1024)
}

// overall adds up the repositories. A failed analysis counts as a miss of every
// failing test of its breakage. The mean over the repositories gives each the same
// weight, whatever its number of failing tests.
func overall(b *strings.Builder, all []*Results) {
	w := func(f string, a ...any) { fmt.Fprintf(b, f, a...) }
	w("\n### All repositories together\n\nA failed analysis counts as a miss of all failing tests of its breakage.\n\n")
	w("| Approach | Failing tests selected | Share | Mean of the repositories' shares | Breakages with every failing test selected | Suite selected, mean of the repositories' medians | First-run failures, all counted |\n|---|---|---|---|---|---|---|\n")
	for _, name := range ApproachNames {
		var missed, failing, caught, scored, firstMissed, firstFailing int
		var shares, sizes []float64
		for _, r := range all {
			a, ok := approach(r.Totals, name)
			if !ok {
				continue
			}
			m, f := a.Missed+a.FailedFailing, a.Failing+a.FailedFailing
			missed, failing = missed+m, failing+f
			for _, rec := range r.Breakages {
				if rec.Score.Failing == 0 || rec.Score.Status == statusUnsure {
					continue
				}
				scored++
				if x, ok := rec.Score.Approaches[name]; ok && len(x.Missed) == 0 {
					caught++
				}
			}
			if f > 0 {
				shares = append(shares, 1-float64(m)/float64(f))
			}
			sizes = append(sizes, a.SelectedMedian)
			first := r.Totals
			if r.FirstRun != nil {
				first = *r.FirstRun
			}
			if a, ok := approach(first, name); ok {
				firstMissed, firstFailing = firstMissed+a.Missed+a.FailedFailing, firstFailing+a.Failing+a.FailedFailing
			}
		}
		if failing == 0 {
			continue
		}
		w("| %s | %d of %d | %s | %s | %d of %d | %s | %d of %d |\n", name, failing-missed, failing, pct(1-float64(missed)/float64(failing)),
			pct(mean(shares)), caught, scored, pct(mean(sizes)), firstFailing-firstMissed, firstFailing)
	}
}

func approach(t Totals, name string) (ApproachTotals, bool) {
	for _, a := range t.Approaches {
		if a.Name == name {
			return a, true
		}
	}
	return ApproachTotals{}, false
}

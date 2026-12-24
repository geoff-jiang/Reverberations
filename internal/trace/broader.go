package trace

import (
	"maps"
	"slices"
	"strings"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// Mark ties a package to a change that no single function explains (or that
// has no trace). Why is a verb phrase ("has changed code"). Own marks affect
// the package's own tests only; others also affect every package importing it.
type Mark struct {
	Package, Why string
	Own          bool
}

// Generic is the Why of a plain change; any more specific Why replaces it.
const Generic = "has changed code"

// broader lists every directory with tests that is, or imports, a marked
// package, with one shortest import chain each. A reverse walk from the marked
// packages visits importers in sorted order, so the chosen chain is stable.
func (l *loaded) broader(modPath string, marks []Mark) []plan.BroaderPackage {
	type m struct {
		why  string
		self bool // a test of this directory is affected whatever it imports
		deep bool // importers are affected too
	}
	by := map[string]*m{}
	for _, k := range marks {
		pkg := strings.TrimSuffix(k.Package, "_test")
		e := by[pkg]
		if e == nil {
			e = &m{}
			by[pkg] = e
		}
		e.self, e.deep = true, e.deep || !k.Own
		if e.why == "" || e.why == Generic {
			e.why = k.Why
		}
	}
	rev := map[string][]string{}
	for a, imps := range l.edges {
		for _, i := range imps {
			rev[i] = append(rev[i], a)
		}
	}
	toward := map[string]string{} // next package on the way to a marked one
	var queue []string
	for _, p := range slices.Sorted(maps.Keys(by)) {
		if by[p].deep {
			toward[p] = ""
			queue = append(queue, p)
		}
	}
	for i := 0; i < len(queue); i++ {
		importers := rev[queue[i]]
		slices.Sort(importers)
		for _, a := range importers {
			if _, ok := toward[a]; !ok {
				toward[a] = queue[i]
				queue = append(queue, a)
			}
		}
	}
	rank := map[string]int{} // BFS order stands in for distance
	for i, p := range queue {
		rank[p] = i
	}
	chainFrom := func(p string) []string {
		c := []string{p}
		for n := toward[p]; n != ""; n = toward[n] {
			c = append(c, n)
		}
		return c
	}
	var out []plan.BroaderPackage
	for _, d := range slices.Sorted(maps.Keys(l.testEdges)) {
		var chain []string
		if by[d] != nil {
			chain = []string{d}
		} else {
			var best string
			for _, n := range slices.Concat(l.edges[d], l.testEdges[d]) {
				if r, ok := rank[n]; ok && (best == "" || r < rank[best]) {
					best = n
				}
			}
			if best == "" {
				continue
			}
			chain = append([]string{d}, chainFrom(best)...)
		}
		end := chain[len(chain)-1]
		reason := "this package " + by[end].why
		if len(chain) > 1 {
			names := make([]string, len(chain))
			for i, c := range chain {
				names[i] = shorten(modPath, c)
			}
			reason = strings.Join(names, " -> ") + "; " + names[len(names)-1] + " " + by[end].why
		}
		out = append(out, plan.BroaderPackage{Package: d, Reason: reason, Chain: chain})
	}
	return out
}

// shorten drops the module path prefix from a package path.
func shorten(modPath, p string) string {
	if p == modPath {
		return "."
	}
	return strings.TrimPrefix(p, modPath+"/")
}

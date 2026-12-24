package analyze

import (
	"path/filepath"

	"github.com/geoff-jiang/Reverberations/internal/trace"
)

// trace finds the callers of the changed functions. With none changed it loads nothing.
func (m *mapper) trace() {
	if len(m.plan.ChangedFunctions) == 0 {
		return
	}
	var seeds []trace.Seed
	for _, f := range m.plan.ChangedFunctions {
		seeds = append(seeds, trace.Seed{Package: f.Package, Receiver: f.Receiver, Name: f.Name})
	}
	res := trace.Run(filepath.Join(m.root, filepath.FromSlash(m.modRel)), m.root, m.modPath, seeds)
	m.plan.Affected = res.Affected
	m.plan.Gaps = append(m.plan.Gaps, res.Gaps...)
	m.plan.Target(m.modRel, res.ImportedBy)
}

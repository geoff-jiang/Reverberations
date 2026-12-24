package analyze

import (
	"path/filepath"

	"github.com/geoff-jiang/Reverberations/internal/trace"
)

// trace finds the callers of the changed functions and the import-connected
// test packages. It loads nothing unless a Go package is involved.
func (m *mapper) trace() {
	if len(m.plan.ChangedFunctions) == 0 && len(m.plan.ChangedDeclarations) == 0 && len(m.marks) == 0 {
		return
	}
	var seeds []trace.Seed
	for _, f := range m.plan.ChangedFunctions {
		seeds = append(seeds, trace.Seed{Package: f.Package, Receiver: f.Receiver, Name: f.Name})
	}
	var decls []trace.Decl
	for _, d := range m.plan.ChangedDeclarations {
		decls = append(decls, trace.Decl{Kind: d.Kind, Package: d.Package, Name: d.Name})
	}
	res := trace.Run(filepath.Join(m.root, filepath.FromSlash(m.modRel)), m.root, m.modPath, seeds, decls, m.marks)
	m.plan.Affected = res.Affected
	m.plan.Gaps = append(m.plan.Gaps, res.Gaps...)
	m.plan.Target(m.modRel, res.ImportedBy)
	m.plan.Broaden(m.modRel, res.Broader, res.ImportedBy != nil)
}

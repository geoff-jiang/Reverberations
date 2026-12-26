package analyze

import (
	"path"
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
		if !f.Removed { // removed code is traced in the base version
			seeds = append(seeds, trace.Seed{Package: f.Package, Receiver: f.Receiver, Name: f.Name})
		}
	}
	var decls []trace.Decl
	for _, d := range m.plan.ChangedDeclarations {
		if !d.Removed {
			decls = append(decls, trace.Decl{Kind: d.Kind, Package: d.Package, Name: d.Name})
		}
	}
	removed, cleanup := m.baseVersion()
	defer cleanup()
	res := trace.Run(filepath.Join(m.root, filepath.FromSlash(m.modRel)), m.root, m.modPath, m.goEnv, seeds, decls, m.marks, removed)
	if m.baseOK {
		m.read = res.Files
	}
	m.plan.Affected = res.Affected
	m.plan.Gaps = append(m.plan.Gaps, res.Gaps...)
	m.plan.Notes = append(m.plan.Notes, res.Notes...)
	m.plan.Targeted.Gone = res.Gone
	m.plan.Target(m.modRel, res.ImportedBy, res.BaseImportedBy)
	m.plan.Broaden(m.modRel, res.Broader, res.ImportedBy != nil)
}

// baseVersion exports the base commit and returns what to trace in it, or nil
// when nothing was removed. It is the only place the base is exported or loaded,
// so a change that removes nothing costs nothing. A base that cannot be used
// becomes a gap. cleanup removes the export.
func (m *mapper) baseVersion() (removed *trace.Removed, cleanup func()) {
	cleanup = func() {}
	if len(m.rSeeds) == 0 && len(m.rDecls) == 0 {
		m.baseOK = true
		return nil, cleanup
	}
	gap := func(reason string) {
		m.gap(path.Join(m.modRel, "go.mod"), 0, "base version: "+reason+", so tests that reached the removed code were not traced")
	}
	snap, err := m.g.snapshot(m.g.base)
	if err != nil {
		gap("cannot export the base commit (" + err.Error() + ")")
		return nil, cleanup
	}
	m.scrub = append(m.scrub, snap.dir)
	owner, modPath, err := findModule(diskModules(snap.dir), m.modRel)
	switch {
	case err != nil || owner != m.modRel:
		snap.cleanup()
		gap("the module did not exist there")
		return nil, cleanup
	case modPath != m.modPath:
		snap.cleanup()
		gap("the module path was " + modPath + ", not " + m.modPath)
		return nil, cleanup
	}
	for _, l := range snap.gitlinks {
		if m.inModule(l) {
			m.gap(l, 0, "submodule: its files are not part of the base snapshot, so code that uses them was analyzed without them")
		}
	}
	dir := filepath.Join(snap.dir, filepath.FromSlash(m.modRel))
	env, cleanEnv, err := goEnv(dir)
	if err != nil {
		snap.cleanup()
		gap("cannot read the Go environment (" + err.Error() + ")")
		return nil, func() {}
	}
	m.baseOK = true
	return &trace.Removed{Dir: dir, Root: snap.dir, Env: env, Seeds: m.rSeeds, Decls: m.rDecls}, func() { cleanEnv(); snap.cleanup() }
}

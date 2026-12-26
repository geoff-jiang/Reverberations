// Package analyze compares two versions of a module (by default HEAD and the working tree) and builds a plan.
package analyze

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/plan"
	"github.com/geoff-jiang/Reverberations/internal/trace"
)

// Root returns the root directory of the Git repository containing dir.
func Root(dir string) (string, error) {
	root, _, err := repository(dir)
	return root, err
}

// repository returns the root of the Git repository containing dir and the
// path of dir in it ("" or "a/b/").
func repository(dir string) (root, prefix string, err error) {
	out, err := git{dir: dir}.run("rev-parse", "--show-toplevel", "--show-prefix")
	if err != nil {
		return "", "", fmt.Errorf("not inside a Git repository (%v)", err)
	}
	root, prefix, _ = strings.Cut(strings.TrimSuffix(string(out), "\n"), "\n")
	return root, prefix, nil
}

// Plan analyzes the Go module containing dir, which must be inside a Git repository.
// It compares base (a revision) with the working tree, or with
// head when that is not nil.
func Plan(dir, base string, head *string) (*plan.Plan, error) {
	p, _, err := makePlan(dir, base, head)
	return p, err
}

// makePlan also returns the files it read, see trace.Result.Files.
func makePlan(dir, base string, head *string) (p *plan.Plan, read []string, err error) {
	start := time.Now()
	root, prefix, err := repository(dir)
	if err != nil {
		return nil, nil, err
	}
	g := git{dir: root}
	if g.base, err = g.commit(base); err != nil {
		return nil, nil, err
	}
	p = &plan.Plan{
		SchemaVersion: plan.SchemaVersion,
		Limits:        plan.StandingLimits,
		Compared:      plan.Compared{Base: base, BaseCommit: g.base, Head: "working tree"},
	}
	if head != nil {
		if g.head, err = g.commit(*head); err != nil {
			return nil, nil, err
		}
		p.Compared.Head, p.Compared.HeadCommit = *head, g.head
	}
	g, cleanup, err := g.withPrivateIndex()
	if err != nil {
		return nil, nil, err
	}
	defer cleanup()
	// hroot is where the head side is read: the checkout, or a snapshot of the head commit.
	hroot := root
	var snap *snapshot
	if head != nil {
		if snap, err = g.snapshot(g.head); err != nil {
			return nil, nil, err
		}
		defer snap.cleanup()
		hroot = snap.dir
	}
	modRel, modPath, err := findModule(diskModules(hroot), strings.TrimSuffix(prefix, "/"))
	if err != nil {
		return nil, nil, err
	}
	p.Module = modPath
	files, err := g.changedFiles()
	if err != nil {
		return nil, nil, err
	}
	modDir := filepath.Join(hroot, filepath.FromSlash(modRel))
	genv, cleanEnv, err := goEnv(modDir)
	if err != nil {
		return nil, nil, err
	}
	defer cleanEnv()
	ctx, err := goBuildContext(modDir)
	if err != nil {
		return nil, nil, err
	}
	m := &mapper{g: g, root: hroot, modRel: modRel, modPath: modPath, plan: p, ctx: ctx, goEnv: genv}
	if snap != nil {
		m.scrub = append(m.scrub, hroot)
		for _, l := range snap.gitlinks {
			if m.inModule(l) {
				m.gap(l, 0, "submodule: its files are not part of the head snapshot, so code that uses them was analyzed without them")
			}
		}
	}
	for _, f := range files {
		m.file(f)
	}
	m.removals()
	m.trace()
	for i := range p.Gaps { // tools may print a snapshot's real path; output names the repository's files
		for _, dir := range m.scrub {
			p.Gaps[i].Reason = strings.ReplaceAll(p.Gaps[i].Reason, dir+string(filepath.Separator), "")
			p.Gaps[i].Reason = strings.ReplaceAll(p.Gaps[i].Reason, dir, ".")
		}
	}
	p.Finalize(len(files))
	p.AnalysisMS = time.Since(start).Milliseconds()
	if m.embedsErr != "" || m.embedsOpen {
		return p, nil, nil // what is missing can be a file that Git ignores
	}
	return p, m.read, nil
}

// commit resolves rev to a commit id. The revision cannot be taken for an option.
func (g git) commit(rev string) (string, error) {
	out, err := g.run("rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	if err != nil {
		if rev == "HEAD" {
			return "", fmt.Errorf("the repository has no commits yet, so there is no HEAD to compare against; make an initial commit first")
		}
		return "", fmt.Errorf("invalid revision %q: it does not name a commit in this repository", rev)
	}
	return strings.TrimSpace(string(out)), nil
}

// inModule reports whether the repository path p is inside the analyzed module's directory.
func (m *mapper) inModule(p string) bool {
	return m.modRel == "" || strings.HasPrefix(p, m.modRel+"/")
}

// moduleReader returns the go.mod of the repository directory dir ("" is the root), if there is one.
type moduleReader func(dir string) ([]byte, bool)

// diskModules reads go.mod files under root.
func diskModules(root string) moduleReader {
	return func(dir string) ([]byte, bool) {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(dir), "go.mod"))
		return b, err == nil
	}
}

// baseModules reads go.mod files of the base commit.
func (g git) baseModules() moduleReader {
	return func(dir string) ([]byte, bool) {
		b, err := g.baseBlob(path.Join(dir, "go.mod"))
		return b, err == nil
	}
}

// findModule walks from rel (cwd relative to the repo root) up to the root looking for go.mod.
func findModule(read moduleReader, rel string) (modRel, modPath string, err error) {
	for {
		if b, ok := read(rel); ok {
			sc := bufio.NewScanner(bytes.NewReader(b))
			for sc.Scan() {
				fields := strings.Fields(sc.Text())
				if len(fields) >= 2 && fields[0] == "module" {
					p := fields[1]
					if u, err := strconv.Unquote(p); err == nil {
						p = u
					}
					return rel, p, nil
				}
			}
			return "", "", fmt.Errorf("go.mod in %q has no module line", rel)
		}
		if rel == "" {
			return "", "", fmt.Errorf("not inside a Go module: no go.mod found between the current directory and the repository root")
		}
		if rel = path.Dir(rel); rel == "." {
			rel = ""
		}
	}
}

type mapper struct {
	g          git
	root       string
	modRel     string
	modPath    string
	plan       *plan.Plan
	ctx        build.Context
	embeds     map[string]string // absolute path of an embedded file -> importing package
	embedsDone bool
	embedsErr  string // why go list could not tell which files are embedded; "" when it could
	embedsOpen bool   // a package embeds something that is not there
	fullSuite  *plan.Recommendation
	marks      []trace.Mark      // packages whose tests the broader tier must consider
	read       []string          // see trace.Result.Files
	baseOK     bool              // the base version could be read, or was not needed
	scrub      []string          // temporary directories whose names must not reach the output
	goEnv      []string          // environment every go command of the head version gets, see goEnv
	pkgNames   map[string]string // import path -> package name, see packageNames

	// Removals are collected per file and settled once every changed file has
	// been read: a declaration that moved to another file of its package is not removed.
	removedFns   []removedFn
	removedDecls []removedDecl
	headFns      map[funcKey]bool // functions declared in the changed files at head
	headDecls    map[string]bool  // package + " " + declItem.key, likewise
	rSeeds       []trace.Seed     // the settled removals, to trace in the base version
	rDecls       []trace.Decl
}

// mark records that the package in module directory dir (slash path, "" for the
// module root) is involved in a change.
func (m *mapper) mark(dir, why string, own bool) {
	pkg := m.modPath
	if dir != "" && dir != "." {
		pkg += "/" + dir
	}
	m.marks = append(m.marks, trace.Mark{Package: pkg, Why: why, Own: own})
}

func (m *mapper) gap(file string, line int, reason string) {
	m.plan.Gaps = append(m.plan.Gaps, plan.Gap{File: file, Line: line, Reason: reason})
}

func (m *mapper) gapKind(kind, file, reason string) {
	m.plan.Gaps = append(m.plan.Gaps, plan.Gap{File: file, Reason: reason, Kind: kind})
}

// modFile reports a change to a file that affects how the whole module builds
// and recommends the full suite, with the exact command and where to run it.
func (m *mapper) modFile(file, what string) {
	m.gapKind(plan.KindModuleFile, file, what+" changed; dependencies or the build may differ for every package, run the full test suite")
	if m.fullSuite == nil {
		runFrom := m.modRel
		if runFrom == "" {
			runFrom = "."
		}
		m.plan.Recommendations = append(m.plan.Recommendations, plan.Recommendation{
			Kind:    "full_suite",
			Reason:  "module files changed (go.mod, go.sum, go.work or vendor); run the full test suite of module " + m.modPath,
			Command: "go test ./...",
			Argv:    []string{"go", "test", "./..."},
			RunFrom: runFrom,
		})
		m.fullSuite = &m.plan.Recommendations[len(m.plan.Recommendations)-1]
	}
	m.fullSuite.Files = append(m.fullSuite.Files, file)
}

// embedded returns the package that embeds abs through //go:embed, using the go
// command so patterns, build tags and hidden-file rules are resolved exactly.
func (m *mapper) embedded(abs string) (string, bool) {
	if !m.embedsDone {
		m.embedsDone = true
		m.embeds = map[string]string{}
		cmd := exec.Command("go", "list", "-e", "-json=ImportPath,Dir,EmbedPatterns,EmbedFiles,TestEmbedFiles,XTestEmbedFiles", "./...")
		cmd.Dir = filepath.Join(m.root, filepath.FromSlash(m.modRel))
		cmd.Env = append(os.Environ(), m.goEnv...)
		out, err := cmd.Output()
		if err != nil {
			m.embedsErr = err.Error()
			var ee *exec.ExitError
			if errors.As(err, &ee) && len(bytes.TrimSpace(ee.Stderr)) > 0 {
				m.embedsErr = strings.Join(strings.Fields(string(ee.Stderr)), " ")
			}
		} else {
			dec := json.NewDecoder(bytes.NewReader(out))
			for {
				var p struct {
					ImportPath, Dir                                            string
					EmbedPatterns, EmbedFiles, TestEmbedFiles, XTestEmbedFiles []string
				}
				if dec.Decode(&p) != nil {
					break
				}
				if len(p.EmbedPatterns) > 0 && len(p.EmbedFiles) == 0 {
					m.embedsOpen = true
				}
				for _, l := range [][]string{p.EmbedFiles, p.TestEmbedFiles, p.XTestEmbedFiles} {
					for _, f := range l {
						m.embeds[filepath.Join(p.Dir, filepath.FromSlash(f))] = p.ImportPath
					}
				}
			}
		}
	}
	pkg, ok := m.embeds[abs]
	return pkg, ok
}

// isWorkFile reports whether p is a go.work or go.work.sum at or above the module directory.
func (m *mapper) isWorkFile(p string) bool {
	base := path.Base(p)
	if base != "go.work" && base != "go.work.sum" {
		return false
	}
	d := path.Dir(p)
	return d == "." || m.modRel == d || strings.HasPrefix(m.modRel+"/", d+"/")
}

// file classifies one changed path; anything it cannot map becomes a gap.
func (m *mapper) file(f changedFile) {
	if m.isWorkFile(f.path) {
		m.modFile(f.path, path.Base(f.path))
		return
	}
	rel := f.path
	if m.modRel != "" {
		var ok bool
		if rel, ok = strings.CutPrefix(f.path, m.modRel+"/"); !ok {
			m.inAnalyzedModule(f.path, f.status == 'D')
			return
		}
	}
	switch {
	case rel == "go.mod" || rel == "go.sum":
		m.modFile(f.path, rel)
		return
	case strings.HasPrefix(rel, "vendor/"):
		m.modFile(f.path, "vendor directory")
		return
	}
	if !m.inAnalyzedModule(f.path, f.status == 'D') {
		return
	}
	abs := filepath.Join(m.root, filepath.FromSlash(f.path))
	if !strings.HasSuffix(rel, ".go") {
		if pkg, ok := m.embedded(abs); ok {
			m.marks = append(m.marks, trace.Mark{Package: pkg, Why: "embeds a changed file"})
			m.gapKind(plan.KindEmbeddedFile, f.path, "embedded into package "+pkg+" by //go:embed; it changes the compiled program, run the tests of that package and of packages that import it")
		} else if dir, ok := testDataOwner(rel); ok {
			m.mark(strings.TrimPrefix(dir, "./"), "has changed testdata", true)
			m.gapKind(plan.KindTestData, f.path, "test data file; the tests that read it cannot be traced, run the tests of "+dir+" (go test "+dir+")")
		} else if m.embedsErr != "" {
			m.gapKind(plan.KindNonGoFile, f.path, "not a Go file; the analysis cannot tell which tests depend on it, and the check for //go:embed files failed, so it may be embedded into a package ("+m.embedsErr+")")
		} else {
			m.gapKind(plan.KindNonGoFile, f.path, "not a Go file; the analysis cannot tell which tests depend on it")
		}
		return
	}
	// Any Go file marks its directory, loaded or not; a directory without
	// tests never reaches the plan. Test files affect only their own package.
	m.mark(path.Dir(rel), trace.Generic, strings.HasSuffix(rel, "_test.go"))
	if dir, ok := testDataOwner(rel); ok {
		m.mark(strings.TrimPrefix(dir, "./"), "has changed testdata", true)
		m.gapKind(plan.KindTestData, f.path, "Go file under testdata, which the go tool ignores; run the tests of "+dir+" (go test "+dir+")")
		return
	}
	for _, seg := range strings.Split(path.Dir(rel), "/") {
		if strings.HasPrefix(seg, "_") || (seg != "." && strings.HasPrefix(seg, ".")) {
			m.gap(f.path, 0, "in a directory the go tool ignores")
			return
		}
	}
	ctx := m.ctx
	if f.status == 'D' { // the file is only in the base commit: the go command's rules are applied to its content there
		blob, err := m.g.baseBlob(f.path)
		if err != nil {
			m.gap(f.path, 0, "cannot read the base version: "+err.Error())
			return
		}
		ctx.OpenFile = func(p string) (io.ReadCloser, error) {
			if p != abs {
				return nil, os.ErrNotExist
			}
			return io.NopCloser(bytes.NewReader(blob)), nil
		}
	}
	if ok, err := ctx.MatchFile(filepath.Dir(abs), filepath.Base(abs)); err != nil || !ok {
		reason := "cannot be read"
		if err == nil {
			reason = excludedReason(ctx, abs)
		}
		m.gapKind(plan.KindBuildExcluded, f.path, reason)
		return
	}
	if !ctx.CgoEnabled && importsC(ctx, abs) {
		m.gapKind(plan.KindBuildExcluded, f.path, "excluded by the active build configuration: requires cgo; CGO_ENABLED=0 (the file imports \"C\")")
		return
	}
	m.goFile(f, rel)
}

// importsC reports whether the Go file imports "C", which the go command skips when cgo is off.
func importsC(ctx build.Context, abs string) bool {
	src, err := readCtx(ctx, abs)
	if err != nil {
		return false
	}
	f, err := parser.ParseFile(token.NewFileSet(), abs, src, parser.ImportsOnly)
	if err != nil {
		return false
	}
	for _, im := range f.Imports {
		if im.Path.Value == `"C"` {
			return true
		}
	}
	return false
}

// inAnalyzedModule reports whether p belongs to the analyzed module (true), or records a
// gap naming the other module, or the absence of one, that it belongs to.
// A deleted file belongs to the module it had in the base commit.
func (m *mapper) inAnalyzedModule(p string, deleted bool) bool {
	dir := path.Dir(p)
	if dir == "." {
		dir = ""
	}
	read := diskModules(m.root)
	if deleted {
		read = m.g.baseModules()
	}
	owner, ownerPath, err := findModule(read, dir)
	if err == nil && owner == m.modRel {
		return true
	}
	if err != nil {
		m.gapKind(plan.KindOutsideModule, p, "outside the analyzed module")
		return false
	}
	where := owner
	if where == "" {
		where = "repository root"
	}
	kind := "module"
	if m.modRel == "" || strings.HasPrefix(owner, m.modRel+"/") {
		kind = "nested module"
	}
	m.gapKind(plan.KindOtherModule, p, "belongs to "+kind+" "+ownerPath+" ("+where+"), which was not analyzed; run its tests separately")
	return false
}

// testDataOwner returns the package directory (./dir) whose tests own the
// testdata directory that rel is under.
func testDataOwner(rel string) (string, bool) {
	segs := strings.Split(rel, "/")
	for i, s := range segs[:len(segs)-1] {
		if s == "testdata" {
			if i == 0 {
				return "./", true
			}
			return "./" + strings.Join(segs[:i], "/"), true
		}
	}
	return "", false
}

func (m *mapper) pkgPath(rel, pkgName string) string {
	p := m.modPath
	if d := path.Dir(rel); d != "." {
		p += "/" + d
	}
	if strings.HasSuffix(rel, "_test.go") && strings.HasSuffix(pkgName, "_test") {
		p += "_test"
	}
	return p
}

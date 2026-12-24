// Package analyze compares the working tree with HEAD and builds a plan.
package analyze

import (
	"bufio"
	"fmt"
	"go/build"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// Plan analyzes the Go module containing dir, which must be inside a Git repository.
func Plan(dir string) (*plan.Plan, error) {
	probe := git{dir}
	out, err := probe.run("rev-parse", "--show-toplevel", "--show-prefix")
	if err != nil {
		return nil, fmt.Errorf("not inside a Git repository (%v)", err)
	}
	lines := strings.SplitN(strings.TrimSuffix(string(out), "\n"), "\n", 2)
	root, prefix := lines[0], ""
	if len(lines) > 1 {
		prefix = lines[1]
	}
	g := git{root}
	sha, err := g.run("rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return nil, fmt.Errorf("the repository has no commits yet, so there is no HEAD to compare against; make an initial commit first")
	}
	modRel, modPath, err := findModule(root, strings.TrimSuffix(prefix, "/"))
	if err != nil {
		return nil, err
	}
	files, err := g.changedFiles()
	if err != nil {
		return nil, err
	}
	p := &plan.Plan{
		SchemaVersion: plan.SchemaVersion,
		Module:        modPath,
		Compared:      plan.Compared{Base: "HEAD", BaseCommit: strings.TrimSpace(string(sha)), Head: "working tree"},
	}
	m := &mapper{g: g, root: root, modRel: modRel, modPath: modPath, plan: p}
	for _, f := range files {
		m.file(f)
	}
	m.trace()
	p.Finalize(len(files))
	return p, nil
}

// findModule walks from rel (cwd relative to the repo root) up to the root looking for go.mod.
func findModule(root, rel string) (modRel, modPath string, err error) {
	for {
		f, err := os.Open(filepath.Join(root, filepath.FromSlash(rel), "go.mod"))
		if err == nil {
			defer f.Close()
			sc := bufio.NewScanner(f)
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
	g       git
	root    string
	modRel  string
	modPath string
	plan    *plan.Plan
}

func (m *mapper) gap(file string, line int, reason string) {
	m.plan.Gaps = append(m.plan.Gaps, plan.Gap{File: file, Line: line, Reason: reason})
}

// file classifies one changed path; anything it cannot map becomes a gap.
func (m *mapper) file(f changedFile) {
	rel := f.path
	if m.modRel != "" {
		var ok bool
		if rel, ok = strings.CutPrefix(f.path, m.modRel+"/"); !ok {
			m.gap(f.path, 0, "outside the analyzed module")
			return
		}
	}
	for d := path.Dir(rel); d != "."; d = path.Dir(d) {
		if _, err := os.Stat(filepath.Join(m.root, filepath.FromSlash(m.modRel), filepath.FromSlash(d), "go.mod")); err == nil {
			m.gap(f.path, 0, "inside a nested module, which is not analyzed")
			return
		}
	}
	switch {
	case rel == "go.mod" || rel == "go.sum":
		m.gap(f.path, 0, rel+" changed; dependencies may differ, consider the full test suite")
		return
	case !strings.HasSuffix(rel, ".go"):
		m.gap(f.path, 0, "not a Go file")
		return
	case f.status == 'D':
		m.gap(f.path, 0, "Go file deleted")
		return
	}
	for _, seg := range strings.Split(path.Dir(rel), "/") {
		if seg == "testdata" || strings.HasPrefix(seg, "_") || (seg != "." && strings.HasPrefix(seg, ".")) {
			m.gap(f.path, 0, "in a directory the go tool ignores")
			return
		}
	}
	abs := filepath.Join(m.root, filepath.FromSlash(f.path))
	if ok, err := build.Default.MatchFile(filepath.Dir(abs), filepath.Base(abs)); err != nil || !ok {
		m.gap(f.path, 0, "excluded by the build configuration (or unreadable)")
		return
	}
	m.goFile(f, rel)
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

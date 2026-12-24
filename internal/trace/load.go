// Package trace loads a module with full type information, builds an
// interface-aware call graph (VTA), and finds the functions that reach a set
// of seed functions. It knows nothing about diffs.
package trace

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// loaded is the module's packages plus what the walk needs from them.
type loaded struct {
	pkgs       []*packages.Package
	inModule   map[string]bool     // package paths (test variants merged, _test kept) in the module
	importedBy map[string][]string // package -> module packages whose imports reach it, itself included
}

// basePath drops the " [x.test]" suffix go list gives test variants.
func basePath(p string) string {
	if i := strings.Index(p, " "); i > 0 {
		return p[:i]
	}
	return p
}

// useModuleToolchain makes go/packages use the toolchain the module selects:
// go/packages asks the go on PATH for its version, which ignores toolchain
// switching (golang/go#68495) and reports spurious type errors for the standard
// library. It changes this process's environment because go/packages finds the
// go command through it, not through packages.Config.Env.
func useModuleToolchain(dir string) error {
	cmd := exec.Command("go", "env", "GOROOT")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return fmt.Errorf("go env GOROOT: %s", strings.TrimSpace(string(ee.Stderr)))
		}
		return err
	}
	goroot := strings.TrimSpace(string(out))
	os.Setenv("GOROOT", goroot)
	os.Setenv("PATH", filepath.Join(goroot, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	os.Setenv("GOTOOLCHAIN", "local")
	return nil
}

func load(dir, modPath string) (*loaded, []plan.Gap) {
	if err := useModuleToolchain(dir); err != nil {
		return nil, []plan.Gap{{File: "go.mod", Reason: "the module's Go toolchain could not be selected, so callers were not traced: " + err.Error()}}
	}
	pkgs, err := packages.Load(&packages.Config{
		Dir:   dir,
		Mode:  packages.LoadAllSyntax | packages.NeedModule | packages.NeedForTest,
		Tests: true,
	}, "./...")
	if err != nil {
		return nil, []plan.Gap{{File: "go.mod", Reason: "packages could not be loaded, so callers were not traced: " + err.Error()}}
	}
	l := &loaded{pkgs: pkgs, inModule: map[string]bool{}}
	// Errors anywhere, dependencies included, can leave the call graph incomplete.
	var gaps []plan.Gap
	seen := map[string]bool{}
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		for _, e := range p.Errors {
			file, line := splitPos(e.Pos)
			if file == "" {
				file = basePath(p.PkgPath)
			}
			reason := fmt.Sprintf("package %s failed to load or type-check, so callers may be missing: %s", basePath(p.PkgPath), e.Msg)
			if k := file + reason; !seen[k] {
				seen[k] = true
				gaps = append(gaps, plan.Gap{File: file, Line: line, Reason: reason})
			}
		}
	})
	direct := map[string]map[string]bool{}
	for _, p := range pkgs {
		if p.Module == nil || p.Module.Path != modPath || strings.HasSuffix(p.PkgPath, ".test") && p.Name == "main" {
			continue
		}
		a := basePath(p.PkgPath)
		l.inModule[a] = true
		if direct[a] == nil {
			direct[a] = map[string]bool{}
		}
		for _, i := range p.Imports {
			direct[a][basePath(i.PkgPath)] = true
		}
	}
	rev := map[string]map[string]bool{}
	for a := range direct {
		seen := map[string]bool{a: true}
		var walk func(string)
		walk = func(x string) {
			for y := range direct[x] {
				if !seen[y] {
					seen[y] = true
					walk(y)
				}
			}
		}
		walk(a)
		for y := range seen {
			if rev[y] == nil {
				rev[y] = map[string]bool{}
			}
			rev[y][a] = true
		}
	}
	l.importedBy = map[string][]string{}
	for y, set := range rev {
		if !l.inModule[y] {
			continue
		}
		for a := range set {
			l.importedBy[y] = append(l.importedBy[y], a)
		}
		sort.Strings(l.importedBy[y])
	}
	return l, gaps
}

// splitPos splits "file:line:col" as go/packages reports it.
func splitPos(pos string) (string, int) {
	parts := strings.Split(pos, ":")
	if len(parts) < 3 {
		return "", 0
	}
	n := 0
	fmt.Sscanf(parts[len(parts)-2], "%d", &n)
	return strings.Join(parts[:len(parts)-2], ":"), n
}

// Package trace loads a module with full type information, notes what
// each of its functions names, and finds the functions and tests that reach a
// set of seed functions. It knows nothing about diffs.
package trace

import (
	"errors"
	"fmt"
	"go/version"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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
	edges      map[string][]string // package -> module packages its non-test files import (sorted)
	testEdges  map[string][]string // test directory -> module packages its test variants import (sorted)
}

// basePath drops the " [x.test]" suffix go list gives test variants.
func basePath(p string) string {
	if i := strings.Index(p, " "); i > 0 {
		return p[:i]
	}
	return p
}

// builtWith is the Go version this tool was compiled with: its go/types cannot
// check code of a newer Go.
var builtWith = runtime.Version()

// goErr is go's own message, without the go/packages or exec wrapping.
func goErr(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return strings.TrimSpace(string(ee.Stderr))
	}
	msg := err.Error()
	if i := strings.Index(msg, "stderr: "); i >= 0 {
		msg = msg[i+len("stderr: "):]
	}
	return strings.TrimSpace(msg)
}

const noToolchain = "the Go toolchain this module selects is not available, so callers were not traced: %s. Install that Go version, or allow go to download it (GOTOOLCHAIN=auto with network access), then run again"

// useModuleToolchain makes go/packages use the toolchain the module selects:
// go/packages asks the go on PATH for its version, which ignores toolchain
// switching (golang/go#68495) and reports spurious type errors for the standard
// library. It changes this process's environment because go/packages finds the
// go command through it, not through packages.Config.Env: the caller must call
// restore when the load is over, so that the next module, which may select
// another toolchain, is looked at with the environment the user gave. A
// non-empty gap reason means the analysis must not go on (restore is a no-op then).
func useModuleToolchain(dir string) (reason string, restore func()) {
	cmd := exec.Command("go", "env", "GOROOT", "GOVERSION")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return fmt.Sprintf(noToolchain, goErr(err)), func() {}
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n") // GOROOT may contain spaces
	if len(lines) != 2 {
		return "go env did not report GOROOT and GOVERSION, so callers were not traced: " + strings.TrimSpace(string(out)), func() {}
	}
	goroot, selected := strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1])
	// patch releases share a language version, so only a newer major.minor matters
	if version.IsValid(builtWith) && version.Compare(version.Lang(builtWith), version.Lang(selected)) < 0 {
		return fmt.Sprintf("this tool was built with %[1]s but the module selects %[2]s (go.mod or GOTOOLCHAIN), whose standard library it cannot type-check, so callers were not traced. Rebuild the tool with %[2]s or newer (for example GOTOOLCHAIN=%[2]s go install ./cmd/reverberations) and run again", builtWith, selected), func() {}
	}
	type saved struct {
		key, val string
		set      bool
	}
	var was []saved
	for _, k := range []string{"GOROOT", "PATH", "GOTOOLCHAIN"} {
		v, ok := os.LookupEnv(k)
		was = append(was, saved{k, v, ok})
	}
	os.Setenv("GOROOT", goroot)
	os.Setenv("PATH", filepath.Join(goroot, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	os.Setenv("GOTOOLCHAIN", "local")
	return "", func() {
		for _, e := range was {
			if e.set {
				os.Setenv(e.key, e.val)
			} else {
				os.Unsetenv(e.key)
			}
		}
	}
}

// maxErrors and maxNames keep one broken dependency from flooding the plan.
const (
	maxErrors = 3
	maxNames  = 5
)

// where renders an error position relative to the repository root, or the
// package when the file is outside it (module cache, build cache, GOROOT).
func where(pos, dir, root, pkg string) (string, int) {
	file, line := splitPos(pos)
	if file == "" {
		return pkg, 0
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	if rel, err := filepath.Rel(root, realPath(file)); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel), line
	}
	return pkg, 0
}

// brokenGaps reports packages that cannot be analyzed: each root cause (a
// package with errors, dependencies included) once, then the module packages
// the analysis lost, which may have no errors of their own.
// side prefixes every reason ("" for head, "base version: " for the base).
func brokenGaps(pkgs []*packages.Package, dir, root, modPath, side string) []plan.Gap {
	var gaps []plan.Gap
	unusable := map[string]bool{}
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		pkg := basePath(p.PkgPath)
		if p.Module != nil && p.Module.Path == modPath && (p.IllTyped || p.Types == nil) && !(strings.HasSuffix(p.PkgPath, ".test") && p.Name == "main") {
			unusable[pkg] = true
		}
		for i, e := range p.Errors {
			if i == maxErrors {
				gaps = append(gaps, plan.Gap{File: pkg, Reason: side + fmt.Sprintf("%d more error(s) in package %s not shown", len(p.Errors)-maxErrors, pkg)})
				break
			}
			file, line := where(e.Pos, dir, root, pkg)
			msg := strings.ReplaceAll(e.Msg, root+string(filepath.Separator), "")
			gaps = append(gaps, plan.Gap{File: file, Line: line, Reason: side + fmt.Sprintf("package %s failed to load or type-check, so callers and import-connected test packages may be missing: %s", pkg, msg)})
		}
	})
	if len(unusable) > 0 {
		names := make([]string, 0, len(unusable))
		for n := range unusable {
			names = append(names, n)
		}
		sort.Strings(names)
		shown := names
		more := ""
		if len(shown) > maxNames {
			shown, more = shown[:maxNames], fmt.Sprintf(" and %d more", len(names)-maxNames)
		}
		reason := fmt.Sprintf("%d module package(s) have no usable type information and were skipped, so callers in or through them, and packages importing them, are missing: %s%s", len(names), strings.Join(shown, ", "), more)
		if len(gaps) == 0 {
			reason += ". The loader reported no error for them; check that the Go version and build environment match the module"
		}
		gaps = append(gaps, plan.Gap{File: names[0], Reason: side + reason})
	}
	return gaps
}

// load loads the module in dir. side is "" for the head version and
// "base version: " for the base, and prefixes every gap it reports.
func load(dir, root, modPath string, goEnv []string, side string) (*loaded, []plan.Gap) {
	modFile := relFile(realPath(root))(filepath.Join(dir, "go.mod")) // of a nested module too
	reason, restore := useModuleToolchain(dir)
	defer restore()
	if reason != "" {
		return nil, []plan.Gap{{File: modFile, Reason: side + reason}}
	}
	pkgs, err := packages.Load(&packages.Config{
		Dir:   dir,
		Env:   append(os.Environ(), goEnv...), // after useModuleToolchain, which changes the process environment
		Mode:  packages.LoadAllSyntax | packages.NeedModule | packages.NeedForTest,
		Tests: true,
	}, "./...")
	if err != nil {
		return nil, []plan.Gap{{File: modFile, Reason: side + "packages could not be loaded, so callers were not traced: " + goErr(err) + ". If go.mod needs a newer Go than is installed, install it or allow go to download it (GOTOOLCHAIN=auto with network access)"}}
	}
	l := &loaded{pkgs: pkgs, inModule: map[string]bool{}, edges: map[string][]string{}, testEdges: map[string][]string{}}
	gaps := brokenGaps(pkgs, dir, realPath(root), modPath, side)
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
	// The broader tier needs the real edges: test imports belong to their own
	// test binary only, so they must not connect the package's importers.
	for _, p := range pkgs {
		if p.Module == nil || p.Module.Path != modPath || strings.HasSuffix(p.PkgPath, ".test") && p.Name == "main" {
			continue
		}
		m, key := l.edges, p.PkgPath
		if d := strings.TrimSuffix(p.PkgPath, "_test"); strings.HasSuffix(p.ID, " ["+d+".test]") {
			m, key = l.testEdges, d // "p [p.test]" or "p_test [p.test]", not a dependency rebuilt for another test
		}
		m[key] = m[key] // creates the key: a directory with tests counts even without imports
		for _, i := range p.Imports {
			m[key] = append(m[key], basePath(i.PkgPath))
		}
	}
	for _, m := range []map[string][]string{l.edges, l.testEdges} {
		for k, v := range m {
			sort.Strings(v)
			m[k] = slices.Compact(v)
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

// localFiles returns the files for Result.Files, sorted.
func (l *loaded) localFiles() []string {
	files := map[string]bool{}
	packages.Visit(l.pkgs, nil, func(p *packages.Package) {
		m := p.Module
		switch {
		case m == nil:
			return // the standard library
		case m.Dir == "": // go says nothing about the module of a package in a vendor directory
		case m.Main || m.Replace != nil && m.Replace.Version == "":
			files[m.GoMod] = true
		default:
			return // a released version
		}
		for _, f := range p.GoFiles {
			if m.Dir == "" || strings.HasPrefix(f, m.Dir+string(filepath.Separator)) { // go test's generated main is elsewhere
				files[f] = true
			}
		}
	})
	return slices.Sorted(maps.Keys(files))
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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/gotest"
)

// ripple (https://github.com/urechandro/ripple) is the comparison tool. It is
// run as its README recommends for a CI check: `ripple -json -method M -depth -1`
// (no -run: it only says which tests it would run; this evaluator runs nothing
// on the host). Both call graph methods are measured; see rippleModes.
const (
	rippleURL    = "https://github.com/urechandro/ripple.git"
	rippleCommit = "7b51a4da7b1b1de556efa886d114d3ad49c7ab14" // 7b51a4d
	rippleDepth  = "-1"                                       // full transitive dependency walk
)

// Approach names of the two ripple modes.
const (
	RippleCHA = "ripple-cha"
	RippleRTA = "ripple-rta"
)

// rippleModes maps an approach to ripple's -method value.
var rippleModes = []struct{ Approach, Method string }{{RippleCHA, "cha"}, {RippleRTA, "rta"}}

// RippleOutput is the part of `ripple -json` that the evaluator reads.
type RippleOutput struct {
	ChangedFiles []struct {
		Path    string   `json:"path"`
		Symbols []string `json:"symbols"`
		Source  string   `json:"source"`
	} `json:"changed_files"`
	AffectedPackages []struct {
		ImportPath string   `json:"import_path"`
		Tests      []string `json:"tests"`
		RunFilter  string   `json:"run_filter"`
		Skipped    string   `json:"skipped"`
	} `json:"affected_packages"`
}

// ParseRipple reads ripple's stdout. Before the JSON document it prints
// "warning: ..." lines (also on success); they are returned apart. The document
// starts at the first line that is exactly "{".
func ParseRipple(stdout []byte) (out RippleOutput, warnings []string, err error) {
	text := string(stdout)
	start := -1
	if strings.HasPrefix(text, "{\n") {
		start = 0
	} else if i := strings.Index(text, "\n{\n"); i >= 0 {
		start = i + 1
	}
	if start < 0 {
		return out, nil, errors.New("no JSON document in the output")
	}
	for _, l := range strings.Split(text[:start], "\n") {
		if l = strings.TrimSpace(l); l != "" {
			warnings = append(warnings, l)
		}
	}
	if err := json.Unmarshal([]byte(text[start:]), &out); err != nil {
		return out, warnings, fmt.Errorf("the output is not JSON: %v", err)
	}
	return out, warnings, nil
}

// RippleInfo summarises what ripple said and what its commands would run.
type RippleInfo struct {
	Symbols        []string `json:"changed_symbols"`
	SymbolSource   []string `json:"symbol_sources"`
	Packages       int      `json:"packages"`               // affected packages it would run
	Whole          int      `json:"whole_packages"`         // of those, without a -run filter: every test
	Filtered       int      `json:"filtered_packages"`      // with a -run filter
	Skipped        int      `json:"skipped_packages"`       // matched -skip, not run
	Names          int      `json:"named_tests"`            // names in all filters
	NamesNoMatch   int      `json:"names_matching_nothing"` // names whose own pattern matches no test of the package
	NoMatchSamples []string `json:"names_matching_nothing_samples,omitempty"`
	BadFilters     int      `json:"invalid_filters"` // go test would stop with an invalid regexp
	Selected       int      `json:"selected_tests"`
}

// RippleSelect says which tests of the universe ripple's commands run, by the
// rules of `go test`: a package without a filter runs all its tests; a package
// with one runs the tests whose name MATCHES the filter as a regular expression
// (unanchored, so TestA also runs TestAB, and a name such as "TestX$1", which
// ripple reports for a closure, matches nothing). A skipped package runs
// nothing. Packages outside the module (module is its path) are ignored.
func RippleSelect(out RippleOutput, universe []Test, module string) (map[Test]bool, RippleInfo) {
	var info RippleInfo
	byDir := map[string][]string{}
	for _, t := range universe {
		byDir[t.Dir] = append(byDir[t.Dir], t.Name)
	}
	seenSym := map[string]bool{}
	for _, f := range out.ChangedFiles {
		for _, s := range f.Symbols {
			if !seenSym[s] {
				seenSym[s] = true
				info.Symbols = append(info.Symbols, s)
			}
		}
		info.SymbolSource = append(info.SymbolSource, f.Source)
	}
	sel := map[Test]bool{}
	for _, p := range out.AffectedPackages {
		if p.ImportPath != module && !strings.HasPrefix(p.ImportPath, module+"/") {
			continue // another module of the repository: not in the suite
		}
		if p.Skipped != "" {
			info.Skipped++
			continue
		}
		dir := gotest.PkgDir(p.ImportPath, module)
		info.Packages++
		if p.RunFilter == "" {
			info.Whole++
			for _, n := range byDir[dir] {
				sel[Test{dir, n}] = true
			}
			continue
		}
		info.Filtered++
		re, err := regexp.Compile(p.RunFilter)
		if err != nil {
			info.BadFilters++
			continue
		}
		for _, n := range byDir[dir] {
			if re.MatchString(n) {
				sel[Test{dir, n}] = true
			}
		}
		for _, name := range p.Tests {
			info.Names++
			one, err := regexp.Compile(name)
			matched := false
			if err == nil {
				for _, n := range byDir[dir] {
					if one.MatchString(n) {
						matched = true
						break
					}
				}
			}
			if !matched {
				info.NamesNoMatch++
				if len(info.NoMatchSamples) < 5 {
					info.NoMatchSamples = append(info.NoMatchSamples, dir+"::"+name)
				}
			}
		}
	}
	info.Selected = len(sel)
	return sel, info
}

// RippleRun is one run of ripple on the working tree.
type RippleRun struct {
	CLIRun
	Warnings []string    `json:"warnings,omitempty"`         // ripple's own "warning:" lines about the root module, up to 5
	Ignored  int         `json:"ignored_warnings,omitempty"` // warnings about the nested modules of the repository (not analyzed here, and no network to load them)
	Info     *RippleInfo `json:"info,omitempty"`
	Failure  string      `json:"failure,omitempty"` // why this run is a failed analysis
}

// setupRipple builds ripple at the pinned commit, once for all repositories.
func (e *evaluator) setupRipple(root string) error {
	dir := filepath.Join(root, "_ripple")
	e.ripple = filepath.Join(dir, "ripple")
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Evaluations of several repositories may start together: one builds, the others wait.
	lock, err := os.OpenFile(filepath.Join(dir, ".setup.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close() // closing releases the lock
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(src, ".git")); err != nil {
		log.Printf("cloning %s", rippleURL)
		if _, err := e.sh(dir, "git", "clone", "-q", rippleURL, "src"); err != nil {
			return err
		}
	}
	if head, err := e.sh(src, "git", "rev-parse", "HEAD"); err != nil || strings.TrimSpace(head) != rippleCommit {
		if _, err := e.sh(src, "git", "checkout", "-q", "--detach", rippleCommit); err != nil {
			return err
		}
	} else if _, err := os.Stat(e.ripple); err == nil {
		return nil // already built at this commit
	}
	// ripple's own modules go to a cache of their own; building it is the only
	// thing here that needs the network, and it does not run any ripple code.
	env := append(os.Environ(), "GOMODCACHE="+filepath.Join(dir, "gomod"), "GOTOOLCHAIN=local", "GOFLAGS=-mod=mod")
	cmd := exec.CommandContext(e.ctx, "go", "build", "-o", e.ripple, ".")
	cmd.Dir, cmd.Env = src, env
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("building ripple: %v\n%s", err, tail(string(out), 1500))
	}
	return nil
}

// runRipple runs ripple with one call graph method on the working tree and
// turns its answer into a selection. A run that ends in an error, an unparsable
// document, or load errors that left a package out of its graph is a failed
// analysis: reported apart, never a miss-free result.
func (e *evaluator) runRipple(method string, universe []Test) (RippleRun, map[Test]bool, error) {
	unlock, err := e.lockAnalysis()
	if err != nil {
		return RippleRun{}, nil, err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(e.ctx, cliLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.ripple, "-json", "-method", method, "-depth", rippleDepth)
	cmd.Dir = e.src
	cmd.Env = append(os.Environ(), e.cliEnv...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	err = cmd.Run()
	r := RippleRun{CLIRun: CLIRun{WallMS: time.Since(start).Milliseconds(), Stdout: out.Bytes(), Stderr: tail(errb.String(), 600)}}
	if e.ctx.Err() != nil {
		return r, nil, e.ctx.Err()
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee) && ee.ExitCode() >= 0:
		r.Exit = ee.ExitCode()
	default:
		r.Exit = -1
		r.Stderr = tail(err.Error()+" "+r.Stderr, 600)
	}
	if ps := cmd.ProcessState; ps != nil {
		r.UserMS, r.SysMS = ps.UserTime().Milliseconds(), ps.SystemTime().Milliseconds()
		if ru, ok := ps.SysUsage().(*syscall.Rusage); ok {
			r.MaxRSSMB = ru.Maxrss / 1024
		}
	}
	if r.Exit != 0 {
		r.Failure = fmt.Sprintf("exit %d", r.Exit)
		return r, nil, nil
	}
	doc, all, perr := ParseRipple(out.Bytes())
	warns := RootModuleWarnings(all, e.src, e.nestedModules())
	r.Ignored = len(all) - len(warns)
	for _, w := range warns {
		if len(r.Warnings) < 5 {
			r.Warnings = append(r.Warnings, tail(w, 300))
		}
	}
	if err := os.WriteFile(filepath.Join(e.work, "ripple", fmt.Sprintf("ripple-%s-%03d.out", method, e.cur)), out.Bytes(), 0o644); err != nil {
		return r, nil, err
	}
	if perr != nil {
		r.Failure = perr.Error()
		return r, nil, nil
	}
	sel, info := RippleSelect(doc, universe, e.module)
	r.Info = &info
	if len(warns) > 0 {
		// a load or call graph error: ripple went on with a partial program
		r.Failure = fmt.Sprintf("%d warning(s) on stdout, ripple continued with a partial program; first: %s", len(warns), r.Warnings[0])
		return r, nil, nil
	}
	return r, sel, nil
}

// RootModuleWarnings keeps the warnings that are about the root module. ripple
// walks every go.mod of the repository, and the evaluation has no network to load
// the nested modules (chi's _examples, say); a warning that names a file or a
// directory inside one of them (nested: their directories, relative to root)
// says nothing about the root module and is dropped.
func RootModuleWarnings(warnings []string, root string, nested []string) []string {
	var keep []string
	for _, w := range warnings {
		inNested := false
		for _, n := range nested {
			if strings.Contains(w, filepath.Join(root, n)+"/") || strings.HasSuffix(w, filepath.Join(root, n)) || strings.Contains(w, filepath.Join(root, n)+": ") {
				inNested = true
			}
		}
		if !inNested {
			keep = append(keep, w)
		}
	}
	return keep
}

// nestedModules lists the directories (relative to the checkout) of every go.mod
// but the root one, as ripple would find them.
func (e *evaluator) nestedModules() []string {
	if e.nested != nil {
		return *e.nested
	}
	list := []string{}
	_ = filepath.WalkDir(e.src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "node_modules", "testdata":
				return filepath.SkipDir
			}
		} else if d.Name() == "go.mod" && filepath.Dir(p) != e.src {
			rel, _ := filepath.Rel(e.src, filepath.Dir(p))
			list = append(list, filepath.ToSlash(rel))
		}
		return nil
	})
	e.nested = &list
	return list
}

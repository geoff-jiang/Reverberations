// split <module dir> <edited package dir>: how fast can loading be when libraries come from compiled summaries
// and only the project is read from source; then, how long the edited package alone takes.
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/tools/go/gcexportdata"
	"golang.org/x/tools/go/packages"
)

type imp func(string) (*types.Package, error)

func (f imp) Import(p string) (*types.Package, error) { return f(p) }

func main() {
	t := time.Now()
	lap := func(n string) { fmt.Printf("  %-44s %5.2fs\n", n, time.Since(t).Seconds()); t = time.Now() }
	dir := os.Args[1]
	pkgs, err := packages.Load(&packages.Config{Dir: dir, Tests: true, Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports | packages.NeedDeps | packages.NeedModule | packages.NeedForTest | packages.NeedTypesSizes}, "./...")
	if err != nil {
		panic(err)
	}
	lap("go list: which packages and files")
	var ext []string
	var mod []*packages.Package
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		if p.Module != nil && p.Module.Main {
			mod = append(mod, p)
		} else if p.PkgPath != "unsafe" && !strings.HasSuffix(p.PkgPath, ".test") {
			ext = append(ext, p.PkgPath)
		}
	})
	c := exec.Command("go", append([]string{"list", "-export", "-f", "{{.ImportPath}} {{.Export}}"}, ext...)...)
	c.Dir = dir
	out, err := c.Output()
	if err != nil {
		panic(err)
	}
	exp := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if a, b, ok := strings.Cut(l, " "); ok {
			exp[a] = b
		}
	}
	lap("where the library summaries are (cacheable)")
	fset := token.NewFileSet()
	ext0 := map[string]*types.Package{"unsafe": types.Unsafe}
	var mu sync.Mutex
	external := func(p string) (*types.Package, error) {
		mu.Lock()
		defer mu.Unlock()
		if q := ext0[p]; q != nil && q.Complete() {
			return q, nil
		}
		b, err := os.ReadFile(exp[p])
		if err != nil {
			return nil, err
		}
		r, err := gcexportdata.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		return gcexportdata.Read(r, fset, ext0, p)
	}
	type st struct {
		done chan bool
		pkg  *types.Package
	}
	state := map[*packages.Package]*st{}
	for _, p := range mod {
		state[p] = &st{done: make(chan bool)}
	}
	sem := make(chan bool, runtime.GOMAXPROCS(0))
	var errs int
	check := func(p *packages.Package) *types.Package {
		files := make([]*ast.File, len(p.CompiledGoFiles))
		for i, f := range p.CompiledGoFiles {
			files[i], _ = parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}, Implicits: map[ast.Node]types.Object{}, Scopes: map[ast.Node]*types.Scope{}}
		cfg := types.Config{Sizes: p.TypesSizes, Error: func(err error) {
			mu.Lock()
			if errs == 0 {
				fmt.Println(p.ID, err)
			}
			errs++
			mu.Unlock()
		}, Importer: imp(func(path string) (*types.Package, error) {
			if q := p.Imports[path]; q != nil {
				if s := state[q]; s != nil {
					return s.pkg, nil
				}
				path = q.PkgPath
			}
			return external(path)
		})}
		q, _ := cfg.Check(p.PkgPath, fset, files, info)
		return q
	}
	var wg sync.WaitGroup
	for _, p := range mod {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, q := range p.Imports {
				if s := state[q]; s != nil {
					<-s.done
				}
			}
			sem <- true
			state[p].pkg = check(p)
			<-sem
			close(state[p].done)
		}()
	}
	wg.Wait()
	lap(fmt.Sprintf("read and check %d project packages (%d errors)", len(mod), errs))
	n := 0
	for _, p := range mod {
		if len(p.CompiledGoFiles) > 0 && filepath.Dir(p.CompiledGoFiles[0]) == filepath.Join(dir, os.Args[2]) {
			check(p)
			n++
		}
	}
	lap(fmt.Sprintf("check only the edited package (%d builds of it)", n))
}

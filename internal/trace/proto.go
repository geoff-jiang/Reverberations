package trace

import (
	"fmt"
	"go/types"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/callgraph/cha"
	"golang.org/x/tools/go/callgraph/vta"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// TRIAL CODE, see trial/faster-planning/README.md. The PROTO environment variable
// selects how the call graph is made. Unset, or "full", is the released method.
//
//	rtas  the proposed method: only the module's own functions, linked by what each
//	      one names, and then checked forwards from every test (keepReal)
//	rta   the same with the module also read from summaries (ruled out: slow after deep edits)
//	ref2  rtas without the check from the test's side (picks too many tests)
//	ref   ref2 without the fixes for rebuilt packages and init functions (misses more)
//	modr  VTA over the module only, plus what functions name
//	mod   VTA over the module only (misses more)
//
// LAP=1 prints the time of each step to standard error.
var fromSource = os.Getenv("PROTO") == "rtas"
var proto = strings.Replace(os.Getenv("PROTO"), "rtas", "rta", 1)
var t0 = time.Now()

func lap(n string) {
	if os.Getenv("LAP") != "" {
		fmt.Fprintf(os.Stderr, "  %-14s %5.2fs\n", n, time.Since(t0).Seconds())
	}
	t0 = time.Now()
}

func full() bool { return proto == "" || proto == "full" }

func protoMode() packages.LoadMode {
	if full() || fromSource {
		return packages.LoadAllSyntax
	}
	return packages.LoadSyntax
}

func protoSSA(pkgs []*packages.Package) *ssa.Program {
	var prog *ssa.Program
	if full() {
		prog, _ = ssautil.AllPackages(pkgs, ssa.InstantiateGenerics)
	} else {
		prog, _ = ssautil.Packages(pkgs, ssa.InstantiateGenerics)
	}
	return prog
}

func protoGraph(prog *ssa.Program, all map[*ssa.Function]bool) *callgraph.Graph {
	var g *callgraph.Graph
	if proto == "ref" || proto == "ref2" || proto == "rta" {
		g = callgraph.New(nil)
	} else {
		g = vta.CallGraph(all, cha.CallGraph(prog))
	}
	if proto != "" && proto != "full" && proto != "mod" {
		mentions(prog, all, g, proto != "ref" && proto != "modr")
	}
	return g
}

// fact is what one function's own body says. It depends on no other function,
// so a package's facts could be kept until the package changes.
type meth struct {
	name string
	fn   int
}
type fact struct {
	out  []int  // functions it names: calls, passes, stores; also through package variables
	made []meth // methods of the types it turns into interfaces
	inv  []string
}
type factBase struct {
	id    map[*ssa.Function]int
	fns   []*ssa.Function
	facts []fact
	ext   map[string]bool // method names code outside the module may call
}

var fb *factBase

func (b *factBase) idx(f *ssa.Function) int {
	i, ok := b.id[f]
	if !ok {
		i = len(b.fns)
		b.id[f] = i
		b.fns = append(b.fns, f)
		b.facts = append(b.facts, fact{})
	}
	return i
}

func globalRoot(v ssa.Value) *ssa.Global {
	for {
		switch x := v.(type) {
		case *ssa.Global:
			return x
		case *ssa.FieldAddr:
			v = x.X
		case *ssa.IndexAddr:
			v = x.X
		default:
			return nil
		}
	}
}

// raw is what a stretch of instructions names.
type raw struct {
	fns  map[*ssa.Function]bool
	made map[*ssa.Function]bool
	gls  map[string]bool
	inv  map[string]bool
}

func newRaw() *raw {
	return &raw{map[*ssa.Function]bool{}, map[*ssa.Function]bool{}, map[string]bool{}, map[string]bool{}}
}
func (r *raw) add(o *raw) {
	for k := range o.fns {
		r.fns[k] = true
	}
	for k := range o.made {
		r.made[k] = true
	}
	for k := range o.gls {
		r.gls[k] = true
	}
	for k := range o.inv {
		r.inv[k] = true
	}
}

func mentions(prog *ssa.Program, all map[*ssa.Function]bool, g *callgraph.Graph, fix bool) {
	b := &factBase{id: map[*ssa.Function]int{}, ext: map[string]bool{"Unwrap": true, "Is": true, "As": true, "Timeout": true, "Temporary": true}}
	fb = b
	memo := map[types.Type][]*ssa.Function{}
	methods := func(t types.Type) []*ssa.Function {
		if types.IsInterface(t) {
			return nil
		}
		if m, ok := memo[t]; ok {
			return m
		}
		var out []*ssa.Function
		ms := prog.MethodSets.MethodSet(t)
		for i := 0; i < ms.Len(); i++ {
			if f := prog.MethodValue(ms.At(i)); f != nil {
				out = append(out, f)
			}
		}
		memo[t] = out
		return out
	}
	var ops []*ssa.Value
	read := func(r *raw, in ssa.Instruction, except *ssa.Global) {
		ops = in.Operands(ops[:0])
		for _, op := range ops {
			switch v := (*op).(type) {
			case *ssa.Function:
				r.fns[v] = true
			case *ssa.Global:
				if v != except {
					r.gls[v.String()] = true
				}
			}
		}
		if mi, ok := in.(*ssa.MakeInterface); ok {
			for _, m := range methods(mi.X.Type()) {
				r.made[m] = true
			}
		}
		if c, ok := in.(ssa.CallInstruction); ok && c.Common().IsInvoke() {
			r.inv[c.Common().Method.Name()] = true
		}
	}
	initial := map[string]*raw{}
	raws := map[*ssa.Function]*raw{}
	todo := make([]*ssa.Function, 0, len(all))
	for f := range all {
		todo = append(todo, f)
	}
	queued := map[*ssa.Function]bool{}
	for _, f := range todo {
		queued[f] = true
	}
	twins := map[string][]*ssa.Function{}
	for len(todo) > 0 {
		f := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if len(f.Blocks) == 0 {
			continue
		}
		twins[f.String()] = append(twins[f.String()], f)
		r := newRaw()
		raws[f] = r
		isInit := f.Synthetic == "package initializer"
		part := newRaw()
		for _, bl := range f.Blocks {
			for _, in := range bl.Instrs {
				var to *ssa.Global
				if st, ok := in.(*ssa.Store); ok && isInit {
					to = globalRoot(st.Addr)
				}
				read(part, in, to)
				if to != nil {
					if initial[to.String()] == nil {
						initial[to.String()] = newRaw()
					}
					initial[to.String()].add(part)
					r.add(part)
					part = newRaw()
				}
			}
		}
		r.add(part)
		for _, m := range []map[*ssa.Function]bool{r.fns, r.made} {
			for x := range m {
				if !queued[x] { // a wrapper made just now
					queued[x] = true
					todo = append(todo, x)
				}
			}
		}
	}
	if fix {
		// what init functions do to a package variable belongs to its initial value
		for f, r := range raws {
			if f.Parent() != nil || len(f.Name()) < 5 || f.Name()[:5] != "init#" {
				continue
			}
			seen := map[*ssa.Function]bool{f: true}
			q := []*ssa.Function{f}
			gls := map[string]bool{}
			for len(q) > 0 && len(seen) < 2000 {
				x := q[0]
				q = q[1:]
				xr := raws[x]
				if xr == nil {
					continue
				}
				for k := range xr.gls {
					gls[k] = true
				}
				for y := range xr.fns {
					if !seen[y] {
						seen[y] = true
						q = append(q, y)
					}
				}
			}
			for k := range gls {
				if initial[k] == nil {
					initial[k] = newRaw()
				}
				initial[k].fns[f] = true
			}
			_ = r
		}
	}
	whole := map[string]*raw{} // a variable's initial value, with the variables it is made from
	var value func(k string, seen map[string]bool, into *raw)
	value = func(k string, seen map[string]bool, into *raw) {
		if seen[k] {
			return
		}
		seen[k] = true
		if r := initial[k]; r != nil {
			into.add(&raw{r.fns, r.made, nil, r.inv})
			for y := range r.gls {
				value(y, seen, into)
			}
		}
	}
	for f, r := range raws {
		if f.Synthetic != "package initializer" {
			for k := range r.gls {
				if whole[k] == nil {
					whole[k] = newRaw()
					value(k, map[string]bool{}, whole[k])
				}
				r.add(whole[k])
			}
		}
	}
	twin := func(x *ssa.Function) []*ssa.Function {
		if fix && len(x.Blocks) == 0 {
			return twins[x.String()] // rebuilt for another test: the source is in the plain package
		}
		return []*ssa.Function{x}
	}
	for f, r := range raws {
		i := b.idx(f)
		var fc fact
		for x := range r.fns {
			for _, t := range twin(x) {
				fc.out = append(fc.out, b.idx(t))
			}
		}
		for x := range r.made {
			for _, t := range twin(x) {
				fc.made = append(fc.made, meth{x.Name(), b.idx(t)})
			}
		}
		for k := range r.inv {
			fc.inv = append(fc.inv, k)
		}
		b.facts[i] = fc
	}
	for i := range b.facts {
		from := g.CreateNode(b.fns[i])
		seen := map[int]bool{i: true}
		link := func(j int) {
			if !seen[j] {
				seen[j] = true
				callgraph.AddEdge(from, nil, g.CreateNode(b.fns[j]))
			}
		}
		for _, j := range b.facts[i].out {
			link(j)
		}
		for _, m := range b.facts[i].made {
			link(m.fn)
		}
	}
	// names of the methods of every interface outside the module
	mod := map[*types.Package]bool{}
	for f := range raws {
		if f.Pkg != nil {
			mod[f.Pkg.Pkg] = true
		}
	}
	seenP := map[*types.Package]bool{}
	var visit func(p *types.Package)
	visit = func(p *types.Package) {
		if seenP[p] {
			return
		}
		seenP[p] = true
		if !mod[p] {
			for _, n := range p.Scope().Names() {
				if tn, ok := p.Scope().Lookup(n).(*types.TypeName); ok {
					if it, ok := tn.Type().Underlying().(*types.Interface); ok {
						for k := 0; k < it.NumMethods(); k++ {
							b.ext[it.Method(k).Name()] = true
						}
					}
				}
			}
		}
		for _, q := range p.Imports() {
			visit(q)
		}
	}
	for p := range mod {
		visit(p)
	}
}

// canReach walks forward from a test and says whether it can run a target. A
// method counts only when the test can make a value of its type and something
// it can run calls a method of that name through an interface.
func (b *factBase) canReach(start []*ssa.Function, target map[*ssa.Function]bool) bool {
	seen := make([]bool, len(b.fns))
	inv := map[string]bool{}
	wait := map[string][]int{}
	var q []int
	hit := false
	push := func(i int) {
		if !seen[i] {
			seen[i] = true
			hit = hit || target[b.fns[i]]
			q = append(q, i)
		}
	}
	for _, f := range start {
		if i, ok := b.id[f]; ok {
			push(i)
		}
	}
	for len(q) > 0 && !hit {
		x := q[len(q)-1]
		q = q[:len(q)-1]
		fc := &b.facts[x]
		for _, j := range fc.out {
			push(j)
		}
		for _, k := range fc.inv {
			if !inv[k] {
				inv[k] = true
				for _, j := range wait[k] {
					push(j)
				}
				delete(wait, k)
			}
		}
		for _, m := range fc.made {
			if b.ext[m.name] || inv[m.name] {
				push(m.fn)
			} else {
				wait[m.name] = append(wait[m.name], m.fn)
			}
		}
	}
	return hit
}

func keepReal(out []plan.Affected, heads map[plan.Function][]*ssa.Function, target map[*ssa.Function]bool) []plan.Affected {
	if proto != "rta" {
		return out
	}
	defer lap("test side")
	keep := make([]bool, len(out))
	sem := make(chan bool, runtime.GOMAXPROCS(0))
	var wg sync.WaitGroup
	for i := range out {
		if !out[i].IsTest {
			keep[i] = true
			continue
		}
		wg.Add(1)
		sem <- true
		go func() {
			keep[i] = fb.canReach(heads[out[i].Function], target)
			<-sem
			wg.Done()
		}()
	}
	wg.Wait()
	var kept []plan.Affected
	for i, k := range keep {
		if k {
			kept = append(kept, out[i])
		}
	}
	return kept
}

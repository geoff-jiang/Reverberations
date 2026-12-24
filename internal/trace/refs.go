package trace

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"

	"golang.org/x/tools/go/packages"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// Decl names a changed constant, variable, type, struct field or interface
// method. Name is "X", "T.F" or "I.M"; Package ends in _test for external tests.
type Decl struct{ Kind, Package, Name string }

// posKey identifies a declaration by where its name is written. Objects differ
// between a package and its test variants, but the source position does not.
type posKey struct {
	file string
	off  int
}

type declInfo struct {
	Decl
	at     posKey
	file   string // absolute
	line   int
	parent posKey // field or method: the type declaring it
	hasPar bool
}

// ref is something that refers to a declaration: a function or another declaration.
type ref struct {
	fn   Seed
	decl posKey
	isFn bool
}

// refIndex is built in one pass over the module's syntax. Reverse edges: for a
// declaration, who refers to it. Nothing is scanned again per changed declaration.
type refIndex struct {
	fset  *token.FileSet
	l     *loaded
	cache map[token.Pos]posKey
	decls map[posKey]*declInfo
	byID  map[[2]string]posKey // package, name
	rev   map[posKey][]ref     // target -> referrers
	// whole: type -> functions and declarations that use a value of it as a
	// whole (conversion, ==, composite literal, passed as an interface).
	whole map[posKey][]ref
}

func recvOf(sig *types.Signature) string {
	r := sig.Recv()
	if r == nil {
		return ""
	}
	recv, t := "", types.Unalias(r.Type())
	if p, ok := t.(*types.Pointer); ok {
		recv, t = "*", types.Unalias(p.Elem())
	}
	if n, ok := t.(*types.Named); ok {
		recv += n.Obj().Name()
	}
	return recv
}

func (x *refIndex) key(pos token.Pos) posKey {
	k, ok := x.cache[pos]
	if !ok {
		p := x.fset.PositionFor(pos, false)
		k = posKey{p.Filename, p.Offset}
		x.cache[pos] = k
	}
	return k
}

func buildRefs(l *loaded) *refIndex {
	x := &refIndex{l: l, cache: map[token.Pos]posKey{}, decls: map[posKey]*declInfo{}, byID: map[[2]string]posKey{},
		rev: map[posKey][]ref{}, whole: map[posKey][]ref{}}
	done := map[string]bool{}
	for _, p := range l.pkgs {
		if p.TypesInfo == nil || !l.inModule[basePath(p.PkgPath)] {
			continue
		}
		x.fset = p.Fset
		for _, f := range p.Syntax {
			name := p.Fset.PositionFor(f.Pos(), false).Filename
			if done[name] { // a package and its test variants share files
				continue
			}
			done[name] = true
			for _, d := range f.Decls {
				x.decl(p, d)
			}
		}
	}
	return x
}

func (x *refIndex) declare(kind, pkg, name string, id *ast.Ident) *declInfo {
	p := x.fset.PositionFor(id.Pos(), false)
	d := &declInfo{Decl: Decl{kind, pkg, name}, at: x.key(id.Pos()), file: p.Filename, line: p.Line}
	x.decls[d.at] = d
	if id.Name != "_" {
		x.byID[[2]string{pkg, name}] = d.at
	}
	return d
}

func (x *refIndex) decl(p *packages.Package, d ast.Decl) {
	pkg, info := basePath(p.PkgPath), p.TypesInfo
	switch d := d.(type) {
	case *ast.FuncDecl:
		if fn, ok := info.Defs[d.Name].(*types.Func); ok {
			x.add([]ref{{fn: Seed{pkg, recvOf(fn.Signature()), d.Name.Name}, isFn: true}}, x.collect(p, d))
		}
	case *ast.GenDecl:
		var prev *ast.ValueSpec // const specs without values repeat the previous spec's
		for _, sp := range d.Specs {
			switch sp := sp.(type) {
			case *ast.ValueSpec:
				kind, nodes := "var", []ast.Node{sp}
				if d.Tok == token.CONST {
					kind = "const"
					if len(sp.Values) == 0 && prev != nil {
						nodes = append(nodes, prev)
					} else {
						prev = sp
					}
				}
				var owners []ref
				for _, n := range sp.Names {
					owners = append(owners, ref{decl: x.declare(kind, pkg, n.Name, n).at})
				}
				var c refs
				for _, n := range nodes {
					c.merge(x.collect(p, n))
				}
				x.add(owners, c)
			case *ast.TypeSpec:
				t := x.declare("type", pkg, sp.Name.Name, sp.Name)
				x.members(p, t, sp)
				x.add([]ref{{decl: t.at}}, x.collect(p, sp))
			}
		}
	}
}

// members declares the fields of a struct type and the methods of an interface.
func (x *refIndex) members(p *packages.Package, t *declInfo, sp *ast.TypeSpec) {
	var list *ast.FieldList
	kind := "field"
	switch s := sp.Type.(type) {
	case *ast.StructType:
		list = s.Fields
	case *ast.InterfaceType:
		list, kind = s.Methods, "method"
	}
	if list == nil {
		return
	}
	for _, f := range list.List {
		ids := f.Names
		if len(ids) == 0 {
			if e := EmbeddedIdent(f.Type); e != nil && kind == "field" {
				ids = []*ast.Ident{e}
			}
		}
		for _, id := range ids {
			m := x.declare(kind, t.Package, sp.Name.Name+"."+id.Name, id)
			m.parent, m.hasPar = t.at, true
		}
	}
}

// EmbeddedIdent is the identifier that names an embedded field: T, *T, pkg.T, T[int].
// The analyze package names the fields it compares by the same rule.
func EmbeddedIdent(e ast.Expr) *ast.Ident {
	for {
		switch t := e.(type) {
		case *ast.StarExpr:
			e = t.X
		case *ast.ParenExpr:
			e = t.X
		case *ast.IndexExpr:
			e = t.X
		case *ast.IndexListExpr:
			e = t.X
		case *ast.SelectorExpr:
			return t.Sel
		case *ast.Ident:
			return t
		default:
			return nil
		}
	}
}

// refs are the declarations one piece of syntax refers to (set semantics).
type refs struct{ use, whole map[posKey]bool }

func (r *refs) merge(o refs) {
	for k := range o.use {
		r.addUse(k)
	}
	for k := range o.whole {
		r.addWhole(k)
	}
}
func (r *refs) addUse(k posKey) {
	if r.use == nil {
		r.use = map[posKey]bool{}
	}
	r.use[k] = true
}
func (r *refs) addWhole(k posKey) {
	if r.whole == nil {
		r.whole = map[posKey]bool{}
	}
	r.whole[k] = true
}

func (x *refIndex) add(owners []ref, c refs) {
	for _, o := range owners {
		for k := range c.use {
			x.rev[k] = append(x.rev[k], o)
		}
		for k := range c.whole {
			x.whole[k] = append(x.whole[k], o)
		}
	}
}

// own reports whether obj belongs to the analyzed module.
func (x *refIndex) own(obj types.Object) bool {
	return obj != nil && obj.Pkg() != nil && x.l.inModule[basePath(obj.Pkg().Path())]
}

// target records a reference to obj when it is a declaration this index tracks:
// a package-level constant, variable or type, a struct field, an interface method.
func (x *refIndex) target(c *refs, obj types.Object) {
	if !x.own(obj) {
		return
	}
	switch o := obj.(type) {
	case *types.Var:
		if o.IsField() {
			obj = o.Origin()
		} else if o.Parent() != o.Pkg().Scope() {
			return
		}
	case *types.Const, *types.TypeName:
		if obj.Parent() != obj.Pkg().Scope() {
			return
		}
	case *types.Func:
		if r := o.Signature().Recv(); r == nil || !types.IsInterface(r.Type()) {
			return // functions and concrete methods are followed by the call graph
		}
		obj = o.Origin()
	default:
		return
	}
	c.addUse(x.key(obj.Pos()))
}

// named adds the module's named types inside t. deep also looks inside struct
// fields, elements and type arguments: what a reflective reader of t sees.
func (x *refIndex) named(t types.Type, deep bool, seen map[types.Type]bool, add func(posKey)) {
	if t == nil || seen[t] {
		return
	}
	seen[t] = true
	switch t := types.Unalias(t).(type) {
	case *types.Named:
		if o := t.Origin().Obj(); x.own(o) && o.Parent() == o.Pkg().Scope() {
			add(x.key(o.Pos()))
		}
		if deep {
			x.named(t.Underlying(), deep, seen, add)
			for i := 0; i < t.TypeArgs().Len(); i++ {
				x.named(t.TypeArgs().At(i), deep, seen, add)
			}
		}
	case *types.Pointer:
		x.named(t.Elem(), deep, seen, add)
	case *types.Slice:
		x.named(t.Elem(), deep, seen, add)
	case *types.Array:
		x.named(t.Elem(), deep, seen, add)
	case *types.Chan:
		x.named(t.Elem(), deep, seen, add)
	case *types.Map:
		x.named(t.Key(), deep, seen, add)
		x.named(t.Elem(), deep, seen, add)
	case *types.Struct:
		for i := 0; deep && i < t.NumFields(); i++ {
			x.named(t.Field(i).Type(), deep, seen, add)
		}
	}
}

// collect finds everything n refers to. A reference is any identifier that
// resolves to a tracked declaration (this covers selectors, keyed literal keys,
// conversions, type switches and constraints), a field passed over on the way to
// a promoted one, an unkeyed composite literal (it names every field), and any
// expression whose type mentions a named type.
func (x *refIndex) collect(p *packages.Package, n ast.Node) refs {
	info := p.TypesInfo
	var c refs
	whole := func(t types.Type) { x.named(t, true, map[types.Type]bool{}, c.addWhole) }
	typeOf := func(e ast.Expr) types.Type {
		if tv, ok := info.Types[e]; ok {
			return tv.Type
		}
		return nil
	}
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			x.target(&c, info.Uses[n])
		case *ast.SelectorExpr:
			if sel := info.Selections[n]; sel != nil && len(sel.Index()) > 1 {
				t := sel.Recv()
				for _, i := range sel.Index()[:len(sel.Index())-1] {
					if ptr, ok := types.Unalias(t).Underlying().(*types.Pointer); ok {
						t = ptr.Elem()
					}
					st, ok := types.Unalias(t).Underlying().(*types.Struct)
					if !ok {
						break
					}
					x.target(&c, st.Field(i))
					t = st.Field(i).Type()
				}
			}
		case *ast.CompositeLit:
			t := typeOf(n)
			if t == nil {
				break
			}
			if ptr, ok := t.Underlying().(*types.Pointer); ok { // an elided &T in []*T{{...}}
				t = ptr.Elem()
			}
			if st, ok := t.Underlying().(*types.Struct); ok && len(n.Elts) > 0 {
				if _, keyed := n.Elts[0].(*ast.KeyValueExpr); !keyed {
					for i := 0; i < st.NumFields(); i++ {
						x.target(&c, st.Field(i))
					}
				}
			}
		case *ast.CallExpr:
			if tv, ok := info.Types[n.Fun]; ok && tv.IsType() && len(n.Args) == 1 {
				whole(tv.Type)
				whole(typeOf(n.Args[0]))
			} else if ft := typeOf(n.Fun); ft != nil {
				sig, _ := ft.Underlying().(*types.Signature)
				if sig == nil {
					break
				}
				for i, a := range n.Args {
					pt := paramType(sig, i)
					if at := typeOf(a); pt != nil && at != nil && types.IsInterface(pt) && !types.IsInterface(at) {
						whole(at)
					}
				}
			}
		case *ast.BinaryExpr:
			if n.Op == token.EQL || n.Op == token.NEQ {
				whole(typeOf(n.X))
			}
		}
		if e, ok := n.(ast.Expr); ok {
			x.named(typeOf(e), false, map[types.Type]bool{}, c.addUse)
		}
		return true
	})
	return c
}

func paramType(sig *types.Signature, i int) types.Type {
	n := sig.Params().Len()
	switch {
	case sig.Variadic() && i >= n-1:
		if s, ok := sig.Params().At(n - 1).Type().(*types.Slice); ok {
			return s.Elem()
		}
	case i < n:
		return sig.Params().At(i).Type()
	}
	return nil
}

// chains: functions that refer to a changed declaration, each with the
// declaration frames from the one it refers to down to the changed one.
type chains map[Seed][]plan.Function

// reach follows references from each changed declaration through other
// declarations (a constant defined from another, a type that embeds another,
// a variable initialised from another) until it meets functions. perRoot keeps
// the chains by the changed declaration's package, best is the shortest per
// function, and unref lists declarations nothing in the loaded module refers to.
func (x *refIndex) reach(decls []Decl, rel func(string) string) (best chains, perRoot map[string]chains, unref []Decl) {
	best, perRoot = chains{}, map[string]chains{}
	frame := func(d *declInfo) plan.Function {
		return plan.Function{Package: d.Package, Name: d.Name, File: rel(d.file), Line: d.line, Kind: d.Kind}
	}
	for _, r := range decls {
		at, ok := x.byID[[2]string{r.Package, r.Name}]
		if !ok || x.decls[at].Kind != r.Kind {
			unref = append(unref, r)
			continue
		}
		parent := map[posKey]posKey{at: at}
		queue := []posKey{at}
		found := map[Seed]posKey{}
		for i := 0; i < len(queue); i++ {
			t, d := queue[i], x.decls[queue[i]]
			owners := x.rev[t]
			if d.hasPar { // a field or method change is also a change of its type's layout or method set
				owners = slices.Concat(owners, x.whole[d.parent])
			}
			for _, o := range owners {
				if o.isFn {
					if _, ok := found[o.fn]; !ok {
						found[o.fn] = t
					}
				} else if _, ok := parent[o.decl]; !ok {
					parent[o.decl] = t
					queue = append(queue, o.decl)
				}
			}
		}
		if len(found) == 0 {
			unref = append(unref, r)
			continue
		}
		if perRoot[r.Package] == nil {
			perRoot[r.Package] = chains{}
		}
		for fn, t := range found {
			var ch []plan.Function
			for k := t; ; k = parent[k] {
				ch = append(ch, frame(x.decls[k]))
				if k == at {
					break
				}
			}
			for _, m := range []chains{best, perRoot[r.Package]} {
				if old, ok := m[fn]; !ok || len(ch) < len(old) || len(ch) == len(old) && chainLess(ch, old) {
					m[fn] = ch
				}
			}
		}
	}
	return best, perRoot, unref
}

func chainLess(a, b []plan.Function) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i].File+a[i].Name < b[i].File+b[i].Name
		}
	}
	return false
}

// relFile renders file relative to the repository root (already symlink-resolved).
func relFile(root string) func(string) string {
	return func(file string) string {
		if r, err := filepath.Rel(root, realPath(file)); err == nil {
			return filepath.ToSlash(r)
		}
		return file
	}
}

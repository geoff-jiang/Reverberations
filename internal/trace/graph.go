package trace

import (
	"cmp"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"runtime"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

// graph says what each function of the module names: the functions it calls or
// hands to others, the package-level variables it uses, the types whose values
// it turns into interfaces, and the interface methods it calls. Bodies outside
// the module are not looked at: a function or a value handed to a library
// counts as used by whoever hands it over (see closure).
//
// Node numbers follow the printed names, so nothing that is computed from the
// graph depends on map or pointer order.
type graph struct {
	nodes []node
	slots []slot
	types []madeType
	rev   [][]int32 // who may lead to a node, over every kind of edge but filled
	// filledBy lists what may lead to a node in some programs only: for what runs
	// while a package starts, the variables of other packages that it may change;
	// for a TestMain or a test, what starts the test program again.
	filledBy [][]int32
	mains    map[int32][]int32 // the owner number of a TestMain -> its nodes
	roots    map[int32][]int32 // the owner number of a test -> its nodes
}

// node is a function, or a package-level variable with its initial value.
type node struct {
	fn     *ssa.Function // nil for a variable
	frame  plan.Function // of the declared function it belongs to; of the variable
	hidden bool          // compiler-generated: never printed
	init   bool          // runs a package's package-level declarations
	start  bool          // may run while a package starts, before any test
	owner  int32         // the test whose code this is, see owners; 0 when it is none
	out    []int32       // nodes it names
	slots  []int32       // interface methods it calls
	types  []int32       // types it turns into interfaces
	muts   []int32       // variables it may change, directly or through a pointer
	given  []int32       // of out, the functions it hands to code outside the module
	calls  []int32       // of out, the functions that may run when it runs, and not only later
	shown  []int32       // of types, those whose values it passes on in a call
	filled []int32       // of a variable: what may change it while another package starts
	shape  int32         // of a function: that of its signature
	invoke []int32       // the shapes (see builder.shape) of the functions that it calls as values, and of what it hands to code outside the module
	held   []method      // types whose values it keeps or returns, each with the shape of the interface
	byName bool          // finds methods by reflection
	again  bool          // starts the running program again, see startsItself
	helps  []int32       // the tests that it runs in a process of their own, by owner number
	pkg    string        // set when it runs while a package starts: only programs with that package have it
}

// slot is a method of an interface that module code calls.
type slot struct{ impl []method }

// method is a method of a type (of a slot: the type and the node; of a type:
// the slot and the node).
type method struct{ of, node int32 }

// madeType is a type of which module code makes a value that reaches an interface.
type madeType struct {
	slots []method // its methods that module code calls through an interface
	ext   []int32  // its methods that an interface outside the module has
	named []int32  // its exported methods, which reflection finds
}

// facts are what a stretch of instructions names, before nodes have numbers.
type facts struct {
	fns, given, calls map[*ssa.Function]bool
	vars, muts        map[*ssa.Global]bool
	slots             map[int32]bool
	types, shown      map[int32]bool
	byName, again     bool
	invoke            map[int32]bool // shapes
	held              map[method]bool
	helps             map[string]bool // the values of -test.run flags
}

func newFacts() *facts {
	return &facts{map[*ssa.Function]bool{}, map[*ssa.Function]bool{}, map[*ssa.Function]bool{}, map[*ssa.Global]bool{}, map[*ssa.Global]bool{},
		map[int32]bool{}, map[int32]bool{}, map[int32]bool{}, false, false, map[int32]bool{}, map[method]bool{}, map[string]bool{}}
}

func (f *facts) add(o *facts) {
	for k := range o.fns {
		f.fns[k] = true
	}
	for k := range o.given {
		f.given[k] = true
	}
	for k := range o.calls {
		f.calls[k] = true
	}
	for k := range o.vars {
		f.vars[k] = true
	}
	for k := range o.muts {
		f.muts[k] = true
	}
	for k := range o.slots {
		f.slots[k] = true
	}
	for k := range o.types {
		f.types[k] = true
	}
	for k := range o.shown {
		f.shown[k] = true
	}
	for k := range o.invoke {
		f.invoke[k] = true
	}
	for k := range o.held {
		f.held[k] = true
	}
	for k := range o.helps {
		f.helps[k] = true
	}
	f.byName, f.again = f.byName || o.byName, f.again || o.again
}

// slotKey is an interface method that module code calls.
type slotKey struct {
	iface *types.Interface
	id    string // types.Func.Id
}

type builder struct {
	w     *walker
	prog  *ssa.Program
	ids   map[*types.Package]string // package IDs, which tell the variants built for tests apart
	facts map[*ssa.Function]*facts
	vars  map[*ssa.Global]*facts // of the initial values
	blank []blankVar
	todo  []*ssa.Function
	seen  map[*ssa.Function]bool
	uses  map[*ssa.Parameter]use // see param
	busy  map[ssa.Value]bool     // parameters and local variables being looked at

	reach    typeutil.Map // type -> []int32: the made types a value of it leads to
	made     typeutil.Map // type -> int32
	madeList []types.Type
	methods  [][]*types.Selection // by made type: the methods worth following
	slotIDs  map[slotKey]int32
	slotList []slotKey
	shapes   typeutil.Map // signature or interface type -> int32
	ifaces   typeutil.Map // interface type -> *types.Interface, one for all identical ones
	outside  map[string][]outsideIface
}

// blankVar is an initial value that no variable keeps: var _ = register(f).
type blankVar struct {
	pkg   *ssa.Package
	facts *facts
}

// buildSSA makes function bodies for the module's packages only, including the
// copies of them that go test builds for some tests. Other packages get their
// declarations.
func buildSSA(l *loaded) (*ssa.Program, []*packages.Package) {
	var fset *token.FileSet
	if len(l.pkgs) > 0 {
		fset = l.pkgs[0].Fset
	} else {
		fset = token.NewFileSet()
	}
	prog := ssa.NewProgram(fset, ssa.InstantiateGenerics)
	var own []*packages.Package
	packages.Visit(l.pkgs, nil, func(p *packages.Package) {
		if p.Types == nil || p.IllTyped {
			return
		}
		if l.inModule[basePath(p.PkgPath)] {
			own = append(own, p)
			prog.CreatePackage(p.Types, p.Syntax, p.TypesInfo, true)
		} else {
			prog.CreatePackage(p.Types, nil, nil, true)
		}
	})
	prog.Build()
	return prog, own
}

// buildGraph fills w.g from the bodies of the module's packages.
func buildGraph(w *walker, own []*packages.Package) {
	b := &builder{w: w, prog: w.prog, ids: map[*types.Package]string{}, facts: map[*ssa.Function]*facts{}, vars: map[*ssa.Global]*facts{},
		seen: map[*ssa.Function]bool{}, uses: map[*ssa.Parameter]use{}, busy: map[ssa.Value]bool{}, slotIDs: map[slotKey]int32{}, outside: outsideIfaces(w.l)}
	for _, p := range own {
		b.ids[p.Types] = p.ID
	}
	for _, p := range own {
		sp := b.prog.Package(p.Types)
		if sp == nil {
			continue
		}
		for _, m := range sp.Members {
			switch m := m.(type) {
			case *ssa.Function:
				b.queue(m)
			case *ssa.Type:
				if n, ok := types.Unalias(m.Type()).(*types.Named); ok && !types.IsInterface(n) {
					for i := range n.NumMethods() {
						b.queue(b.prog.FuncValue(n.Method(i)))
					}
				}
			}
		}
	}
	b.drain()
	w.g = b.number()
}

func (b *builder) queue(f *ssa.Function) {
	if f != nil && !b.seen[f] {
		b.seen[f] = true
		b.todo = append(b.todo, f)
	}
}

func (b *builder) drain() {
	for len(b.todo) > 0 {
		f := b.todo[len(b.todo)-1]
		b.todo = b.todo[:len(b.todo)-1]
		if len(f.Blocks) == 0 || !b.w.walkable(f) {
			continue
		}
		fc := newFacts()
		if f.Synthetic == initializer {
			b.initializer(f, fc)
		} else {
			for _, bl := range f.Blocks {
				for _, in := range bl.Instrs {
					b.read(fc, in)
				}
			}
		}
		for _, a := range f.AnonFuncs { // code in a closure belongs to its enclosing function
			fc.fns[a] = true
		}
		b.facts[f] = fc
		for g := range fc.fns {
			b.queue(g)
		}
	}
}

// read adds what one instruction names.
func (b *builder) read(fc *facts, in ssa.Instruction) {
	var call *ssa.CallCommon
	if c, ok := in.(ssa.CallInstruction); ok {
		call = c.Common()
		if call.IsInvoke() {
			if _, ok := types.Unalias(call.Value.Type()).(*types.TypeParam); !ok { // else a generic body: its instances have the concrete call
				fc.slots[b.slot(call.Value.Type(), call.Method)] = true
			}
		}
	}
	fc.byName = fc.byName || call != nil && findsMethods(call)
	fc.again = fc.again || startsItself(in, call)
	toOutside := call != nil && !b.toModule(call)
	if call != nil && !call.IsInvoke() && call.StaticCallee() == nil {
		b.invokes(fc, call.Value.Type())
	}
	var ops [8]*ssa.Value
	for i, op := range in.Operands(ops[:0]) {
		if toOutside && i > 0 && *op != nil {
			b.invokes(fc, (*op).Type())
		}
		b.value(fc, in, *op, toOutside && i > 0)
		if c, ok := (*op).(*ssa.Const); ok && c.Value != nil && c.Value.Kind() == constant.String {
			text := constant.StringVal(c.Value)
			fc.again = fc.again || text == "/proc/self/exe"
			if _, name, ok := strings.Cut(text, "-test.run="); ok && name != "" {
				fc.helps[name] = true
			}
		}
	}
	switch in := in.(type) {
	case *ssa.MakeInterface:
		shown := b.useOf(in, false)&run != 0
		b.make(fc, in.X.Type(), shown)
		if shown { // http.HandlerFunc(f)
			b.invokes(fc, in.X.Type())
		} else {
			for _, t := range b.reach.At(in.X.Type()).([]int32) {
				fc.held[method{b.shape(in.Type()), t}] = true
			}
		}
	case *ssa.ChangeInterface:
		if b.useOf(in, false)&run != 0 {
			b.invokes(fc, in.X.Type())
		}
	}
}

// findsMethods reports whether a call asks reflection for a method.
func findsMethods(c *ssa.CallCommon) bool {
	var f *types.Func
	if c.IsInvoke() {
		f = c.Method
	} else if g := c.StaticCallee(); g != nil {
		f, _ = g.Object().(*types.Func)
	}
	return f != nil && f.Pkg() != nil && f.Pkg().Path() == "reflect" && (f.Name() == "Method" || f.Name() == "MethodByName")
}

// invokes records that a function value of type t may be called, or that code
// outside the module gets an interface value of type t and may call its methods.
func (b *builder) invokes(fc *facts, t types.Type) {
	switch u := t.Underlying().(type) {
	case *types.Signature:
		fc.invoke[b.shape(u)] = true
	case *types.Interface:
		if u.NumMethods() > 0 { // else it says nothing about which values these are
			fc.invoke[b.shape(u)] = true
		}
	}
}

// shape numbers the signature, without its receiver, or the interface under t.
func (b *builder) shape(t types.Type) int32 {
	t = t.Underlying()
	if s, ok := t.(*types.Signature); ok && (s.Recv() != nil || s.TypeParams().Len() > 0) {
		t = types.NewSignatureType(nil, nil, nil, s.Params(), s.Results(), s.Variadic())
	}
	id, ok := b.shapes.At(t).(int32)
	if !ok {
		id = int32(b.shapes.Len())
		b.shapes.Set(t, id)
	}
	return id
}

// startsItself reports whether in asks for the file of the running program, or
// runs commands that may be the program itself. In a test that is the test
// program, whose TestMain can do anything else, such as run the real main.
// What is done with the file is not looked at.
func startsItself(in ssa.Instruction, call *ssa.CallCommon) bool {
	if at, ok := in.(*ssa.IndexAddr); ok { // os.Args[0]
		load, ok := at.X.(*ssa.UnOp)
		if !ok {
			return false
		}
		args, ok := load.X.(*ssa.Global)
		first, isConst := at.Index.(*ssa.Const)
		return ok && isConst && first.Int64() == 0 && args.String() == "os.Args"
	}
	if call == nil || call.StaticCallee() == nil {
		return false
	}
	switch call.StaticCallee().String() {
	case "os.Executable", "github.com/rogpeppe/go-internal/testscript.Run", "github.com/rogpeppe/go-internal/testscript.RunT":
		return true
	}
	return false
}

// use says what becomes of a value: it may run (a function is called, a library
// gets a value and calls its methods), or it is returned. With neither it is
// only kept, as in a table.
type use uint8

const (
	run use = 1 << iota
	returned
)

// useOf follows v through the functions of the module that it is handed to. fn
// says that v is a function, or holds one, and is not only a value with
// methods: module code that calls a method of a value names it, see node.slots.
func (b *builder) useOf(v ssa.Value, fn bool) (u use) {
	if refs := v.Referrers(); refs != nil {
		for _, in := range *refs {
			u |= b.usedBy(in, v, fn)
		}
	}
	return u
}

func (b *builder) usedBy(in ssa.Instruction, v ssa.Value, fn bool) use {
	switch in := in.(type) {
	case ssa.CallInstruction:
		return b.usedByCall(in, v, fn)
	case *ssa.Return:
		return returned
	case *ssa.Store:
		if in.Addr == v {
			return run
		}
		if to, ok := in.Addr.(*ssa.Alloc); ok {
			return b.usedLocal(to, fn)
		}
	case *ssa.Phi:
		return run
	case *ssa.MakeClosure, *ssa.MakeInterface, *ssa.ChangeType, *ssa.ChangeInterface, *ssa.TypeAssert, *ssa.Extract:
		if in.(ssa.Value) == v {
			return 0
		}
		_, closure := in.(*ssa.MakeClosure)
		return b.useOf(in.(ssa.Value), fn || closure)
	}
	return 0
}

// usedLocal is the use of what a local variable holds.
func (b *builder) usedLocal(a *ssa.Alloc, fn bool) (u use) {
	if b.busy[a] { // it holds a closure that uses it
		return 0
	}
	b.busy[a] = true
	defer delete(b.busy, a)
	for _, in := range *a.Referrers() {
		switch in := in.(type) {
		case *ssa.Store:
			if in.Val == a {
				return run
			}
		case *ssa.UnOp:
			u |= b.useOf(in, fn)
		case *ssa.MakeClosure: // the closure uses it when it runs
			u |= b.useOf(in, true)
		case *ssa.DebugRef:
		default:
			return run
		}
	}
	return u
}

func (b *builder) usedByCall(in ssa.CallInstruction, v ssa.Value, fn bool) use {
	c := in.Common()
	if c.Value == v {
		if c.IsInvoke() && !fn {
			return 0
		}
		return run
	}
	f := c.StaticCallee()
	if f == nil || len(f.Blocks) == 0 || !b.w.walkable(f) || len(f.Params) != len(c.Args) {
		return run
	}
	var u use
	for i, a := range c.Args {
		if a != v {
			continue
		}
		p := b.param(f.Params[i], fn)
		u |= p & run
		if p&returned != 0 {
			if r, ok := in.(*ssa.Call); ok {
				u |= b.useOf(r, true)
			}
		}
	}
	return u
}

// param is the use of a parameter. What is found while a recursion is
// still open may lack something, so only the outermost answer is kept, and run.
func (b *builder) param(p *ssa.Parameter, fn bool) use {
	if u, ok := b.uses[p]; ok {
		return u
	}
	if b.busy[p] {
		return 0
	}
	b.busy[p] = true
	u := b.useOf(p, fn || isFunc(p.Type()))
	delete(b.busy, p)
	if len(b.busy) == 0 || u&run != 0 {
		b.uses[p] = u
	}
	return u
}

func isFunc(t types.Type) bool { _, ok := t.Underlying().(*types.Signature); return ok }

// value adds an operand of in. given says that it goes to code outside the module.
func (b *builder) value(fc *facts, in ssa.Instruction, v ssa.Value, given bool) {
	switch v := v.(type) {
	case *ssa.Function:
		if v.Synthetic == initializer {
			return // a package's initializer calls those of its imports
		}
		if v.Pkg == nil || b.w.walkable(v) {
			fc.fns[v] = true
			if b.usedBy(in, v, true)&run != 0 {
				fc.calls[v] = true
			}
			if given {
				fc.given[v] = true
			}
		}
		if !b.w.walkable(v) || v.Pkg == nil {
			// A library function or method with type arguments can call their
			// methods without being handed a value.
			for _, t := range v.TypeArgs() {
				b.make(fc, t, true)
			}
		}
	case *ssa.MakeClosure, *ssa.ChangeType:
		if given { // a method value, or a function converted to a named type, is named where it is made
			var inner ssa.Value
			if c, ok := v.(*ssa.MakeClosure); ok {
				inner = c.Fn
			} else {
				inner = v.(*ssa.ChangeType).X
			}
			b.value(fc, in, inner, true)
		}
	case *ssa.Global:
		if v.Pkg != nil && b.w.l.inModule[basePath(v.Pkg.Pkg.Path())] {
			fc.vars[v] = true
			if !readOnly(in) {
				fc.muts[v] = true
			}
		}
	}
}

// toModule reports whether a call certainly stays in the module.
func (b *builder) toModule(c *ssa.CallCommon) bool {
	if f := c.StaticCallee(); f != nil {
		return b.w.walkable(f)
	}
	_, builtin := c.Value.(*ssa.Builtin)
	return builtin || !c.IsInvoke() || c.Method.Pkg() != nil && b.w.l.inModule[basePath(c.Method.Pkg().Path())]
}

// readOnly reports whether in only loads a variable whose value gives no way
// to change what it holds. Everything else may be a change: a load of a map or
// a pointer is how a table is filled.
func readOnly(in ssa.Instruction) bool {
	switch in := in.(type) {
	case *ssa.FieldAddr, *ssa.IndexAddr:
		for _, r := range *in.(ssa.Value).Referrers() {
			if !readOnly(r) {
				return false
			}
		}
		return true
	case *ssa.UnOp:
		return in.Op == token.MUL && fixed(in.Type())
	}
	return false
}

// fixed reports whether a value of type t cannot be used to change anything.
func fixed(t types.Type) bool {
	if types.Identical(t, types.Universe.Lookup("error").Type()) {
		return true
	}
	switch u := t.Underlying().(type) {
	case *types.Basic, *types.Signature:
		return true
	case *types.Array:
		return fixed(u.Elem())
	case *types.Struct:
		for i := range u.NumFields() {
			if !fixed(u.Field(i).Type()) {
				return false
			}
		}
		return true
	}
	return false
}

// initializer reads a package initializer, which evaluates the initial values
// of the package-level variables one after the other. Each value belongs to the
// variable it is stored in, so that only code that uses the variable is linked
// to it. Blocks are visited in topological order (an initializer has no loops),
// so everything up to a store belongs to the variable stored to.
func (b *builder) initializer(f *ssa.Function, all *facts) {
	part, last := newFacts(), newFacts()
	var lastTuple ssa.Value
	flush := func() { all.add(part); part = newFacts() }
	for _, bl := range topological(f) {
		for _, in := range bl.Instrs {
			st, isStore := in.(*ssa.Store)
			var to *ssa.Global
			if isStore {
				to = globalRoot(st.Addr)
			}
			if c, ok := in.(*ssa.Call); ok {
				if g := c.Call.StaticCallee(); g != nil && g.Synthetic == initializer {
					continue // of an imported package
				} else if g != nil && strings.HasPrefix(g.Name(), "init#") {
					all.fns[g] = true
					continue
				}
			}
			if to == nil || to.Pkg != f.Pkg {
				b.read(part, in)
				if v, ok := in.(ssa.Value); ok && v.Referrers() != nil && len(*v.Referrers()) == 0 { // the value of a variable called _
					if _, ok := in.(*ssa.Call); ok || len(part.fns) > 0 {
						b.blank = append(b.blank, blankVar{f.Pkg, part})
					}
					flush()
				}
				continue
			}
			b.value(part, in, st.Val, false)
			if b.vars[to] == nil {
				b.vars[to] = newFacts()
			}
			tuple := tupleOf(st.Val)
			if tuple != nil && tuple == lastTuple { // var a, b = f()
				b.vars[to].add(last)
			}
			b.vars[to].add(part)
			if tuple == nil || tuple != lastTuple {
				last, lastTuple = part, tuple
			}
			flush()
		}
	}
	flush()
}

// tupleOf is the call with several results that v is one of, or nil.
func tupleOf(v ssa.Value) ssa.Value {
	for {
		switch x := v.(type) {
		case *ssa.Extract:
			return x.Tuple
		case *ssa.MakeInterface:
			v = x.X
		case *ssa.ChangeInterface:
			v = x.X
		case *ssa.ChangeType:
			v = x.X
		default:
			return nil
		}
	}
}

func topological(f *ssa.Function) []*ssa.BasicBlock {
	seen := make([]bool, len(f.Blocks))
	var out []*ssa.BasicBlock
	var visit func(*ssa.BasicBlock)
	visit = func(bl *ssa.BasicBlock) {
		if seen[bl.Index] {
			return
		}
		seen[bl.Index] = true
		for _, s := range bl.Succs {
			visit(s)
		}
		out = append(out, bl)
	}
	visit(f.Blocks[0])
	slices.Reverse(out)
	return out
}

// globalRoot is the variable that addr is, or is a part of.
func globalRoot(addr ssa.Value) *ssa.Global {
	for {
		switch x := addr.(type) {
		case *ssa.Global:
			return x
		case *ssa.FieldAddr:
			addr = x.X
		case *ssa.IndexAddr:
			addr = x.X
		default:
			return nil
		}
	}
}

// slot numbers an interface method that is called.
func (b *builder) slot(t types.Type, m *types.Func) int32 {
	it, ok := b.ifaces.At(t).(*types.Interface)
	if !ok {
		it = t.Underlying().(*types.Interface)
		if same, ok := b.ifaces.At(it).(*types.Interface); ok {
			it = same
		} else {
			b.ifaces.Set(it, it)
		}
		b.ifaces.Set(t, it)
	}
	k := slotKey{it, m.Id()}
	id, ok := b.slotIDs[k]
	if !ok {
		id = int32(len(b.slotList))
		b.slotIDs[k] = id
		b.slotList = append(b.slotList, k)
	}
	return id
}

// make records that a value of type t becomes an interface. Whoever gets it can
// reach, by reflection, the values inside it (shown says that a call gets it): encoding/json calls UnmarshalJSON
// of a field's type, fmt calls String of an element's.
func (b *builder) make(fc *facts, t types.Type, shown bool) {
	ids, ok := b.reach.At(t).([]int32)
	if !ok {
		seen := typeutil.Map{}
		b.inside(t, &seen, &ids)
		b.reach.Set(t, ids)
	}
	for _, id := range ids {
		fc.types[id] = true
		if shown {
			fc.shown[id] = true
		}
	}
}

func (b *builder) inside(t types.Type, seen *typeutil.Map, ids *[]int32) {
	t = types.Unalias(t)
	if seen.At(t) != nil {
		return
	}
	seen.Set(t, true)
	in := func(t types.Type) { b.inside(t, seen, ids) }
	switch u := t.(type) {
	case *types.Named:
		for i := range u.TypeArgs().Len() {
			in(u.TypeArgs().At(i))
		}
		if p := u.Obj().Pkg(); p == nil || !b.w.l.inModule[basePath(p.Path())] {
			return // a type of a library holds the module's types only as type arguments or behind interfaces
		}
		if types.IsInterface(u) {
			return
		}
		b.addMade(u, ids)
		b.addMade(types.NewPointer(u), ids)
		in(u.Underlying())
	case *types.Pointer:
		in(u.Elem())
	case *types.Slice:
		in(u.Elem())
	case *types.Array:
		in(u.Elem())
	case *types.Chan:
		in(u.Elem())
	case *types.Map:
		in(u.Key())
		in(u.Elem())
	case *types.Signature: // a function called by reflection: its arguments are made, its results looked into
		for _, tuple := range []*types.Tuple{u.Params(), u.Results()} {
			for i := range tuple.Len() {
				in(tuple.At(i).Type())
			}
		}
	case *types.Struct:
		b.addMade(u, ids) // methods of embedded fields
		for i := range u.NumFields() {
			if f := u.Field(i); f.Exported() || f.Embedded() { // reflection cannot call methods of the others
				in(f.Type())
			}
		}
	}
}

// addMade numbers a type that has methods worth following.
func (b *builder) addMade(t types.Type, ids *[]int32) {
	id, ok := b.made.At(t).(int32)
	if !ok {
		id = -1
		var keep []*types.Selection
		ms := b.prog.MethodSets.MethodSet(t)
		for i := range ms.Len() {
			m := ms.At(i).Obj().(*types.Func)
			own := m.Pkg() != nil && b.w.l.inModule[basePath(m.Pkg().Path())]
			if own || types.IsInterface(m.Signature().Recv().Type()) { // else a library's method, promoted
				keep = append(keep, ms.At(i))
			}
		}
		if len(keep) > 0 && !b.generic(t) {
			id = int32(len(b.madeList))
			b.madeList = append(b.madeList, t)
			b.methods = append(b.methods, keep)
			for _, s := range keep {
				b.queue(b.prog.MethodValue(s))
			}
		}
		b.made.Set(t, id)
	}
	if id >= 0 {
		*ids = append(*ids, id)
	}
}

// generic reports whether t is a type of a generic body, not of an instance.
func (b *builder) generic(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := t.(*types.Named)
	if !ok {
		return false
	}
	if n.TypeArgs().Len() == 0 {
		return n.TypeParams().Len() > 0
	}
	for i := range n.TypeArgs().Len() {
		a := types.Unalias(n.TypeArgs().At(i))
		if _, ok := a.(*types.TypeParam); ok || b.generic(a) {
			return true
		}
	}
	return false
}

// outsideIface is an interface that code outside the module mentions. In
// generic code the method's name has to do.
type outsideIface struct {
	t       *types.Interface
	generic bool
}

// outsideIfaces lists those interfaces by the names of their methods, also the
// ones inside function bodies: errors.Is asks for interface{ Is(error) bool }.
func outsideIfaces(l *loaded) map[string][]outsideIface {
	var pkgs []*packages.Package
	packages.Visit(l.pkgs, nil, func(p *packages.Package) {
		if p.TypesInfo != nil && !l.inModule[basePath(p.PkgPath)] {
			pkgs = append(pkgs, p)
		}
	})
	found := make([][]outsideIface, len(pkgs))
	each(len(pkgs), func(i int) {
		p := pkgs[i]
		for _, f := range p.Syntax {
			for _, d := range f.Decls {
				var generic bool
				ast.Inspect(d, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.FuncDecl:
						generic = n.Type.TypeParams != nil || n.Recv != nil && len(n.Recv.List) == 1 && indexed(n.Recv.List[0].Type)
					case *ast.TypeSpec:
						generic = generic || n.TypeParams != nil
					case *ast.InterfaceType:
						if t, ok := p.TypesInfo.Types[n].Type.(*types.Interface); ok && t.NumMethods() > 0 {
							found[i] = append(found[i], outsideIface{t, generic})
						}
					}
					return true
				})
			}
		}
	})
	out := map[string][]outsideIface{}
	var known typeutil.Map
	add := func(o outsideIface) {
		if known.At(o.t) != nil {
			return
		}
		known.Set(o.t, true)
		for i := range o.t.NumMethods() {
			id := o.t.Method(i).Id()
			out[id] = append(out[id], o)
		}
	}
	add(outsideIface{t: types.Universe.Lookup("error").Type().Underlying().(*types.Interface)})
	for _, fs := range found {
		for _, o := range fs {
			add(o)
		}
	}
	return out
}

// indexed reports whether a receiver type has type parameters: T[P] or *T[P].
func indexed(e ast.Expr) bool {
	if s, ok := e.(*ast.StarExpr); ok {
		e = s.X
	}
	switch e.(type) {
	case *ast.IndexExpr, *ast.IndexListExpr:
		return true
	}
	return false
}

// each runs f(0) to f(n-1), as many at a time as there are processors.
func each(n int, f func(int)) {
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(n, runtime.GOMAXPROCS(0)) {
		wg.Go(func() {
			for i := range next {
				f(i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

// sortKey orders nodes by what is printed, then by what tells apart the nodes
// that print the same: closures, instances, and copies of a package built for tests.
type sortKey struct {
	fn     *ssa.Function
	global *ssa.Global
	blank  *facts
	node   node
	name   string
	pkg    string // of a variable or an init function
	ids    string
	pos    int
}

// number gives every function and variable its node.
func (b *builder) number() *graph {
	var keys []sortKey
	for f := range b.facts {
		c := canon(f)
		k := sortKey{fn: f, name: f.String(), pos: b.prog.Fset.PositionFor(f.Pos(), false).Offset}
		k.node = node{fn: f, hidden: hidden(c), init: f.Synthetic == initializer}
		if !k.node.hidden {
			k.node.frame = b.w.fn(c)
		}
		if c.Pkg != nil {
			k.pkg = basePath(c.Pkg.Pkg.Path())
			k.ids = b.ids[c.Pkg.Pkg]
		} else {
			if o := f.Object(); o != nil {
				k.ids = b.ids[o.Pkg()]
			}
			if len(f.Params) > 0 {
				k.ids += " " + b.ids[pkgOf(f.Params[0].Type())]
			}
			for _, v := range f.FreeVars {
				k.ids += " " + b.ids[pkgOf(v.Type())]
			}
		}
		keys = append(keys, k)
	}
	globals := map[*ssa.Global]bool{}
	for g := range b.vars {
		globals[g] = true
	}
	for _, fc := range b.facts {
		for g := range fc.vars {
			globals[g] = true
		}
	}
	for g := range globals {
		pos := b.prog.Fset.PositionFor(g.Pos(), false)
		k := sortKey{global: g, name: g.String(), pkg: basePath(g.Pkg.Pkg.Path()), pos: pos.Offset, ids: b.ids[g.Pkg.Pkg]}
		k.node.hidden = !g.Pos().IsValid() // init$guard
		k.node.frame = plan.Function{Package: basePath(g.Pkg.Pkg.Path()), Name: g.Name(), File: b.w.rel(pos.Filename), Line: pos.Line, Kind: "var"}
		keys = append(keys, k)
	}
	for i, v := range b.blank {
		keys = append(keys, sortKey{blank: v.facts, name: v.pkg.Pkg.Path(), pkg: basePath(v.pkg.Pkg.Path()), ids: b.ids[v.pkg.Pkg], pos: i, node: node{hidden: true}})
	}
	slices.SortFunc(keys, func(x, y sortKey) int {
		a, b := &x.node, &y.node
		if a.hidden != b.hidden {
			if a.hidden {
				return 1
			}
			return -1
		}
		if !a.hidden && a.frame != b.frame {
			if less(a.frame, b.frame) {
				return -1
			}
			if less(b.frame, a.frame) {
				return 1
			}
		}
		return cmp.Or(strings.Compare(a.frame.Kind, b.frame.Kind), strings.Compare(x.name, y.name), strings.Compare(x.ids, y.ids), cmp.Compare(x.pos, y.pos))
	})

	g := &graph{nodes: make([]node, len(keys)), slots: make([]slot, len(b.slotList)), types: make([]madeType, len(b.madeList))}
	fnID, varID := map[*ssa.Function]int32{}, map[*ssa.Global]int32{}
	for i, k := range keys {
		g.nodes[i] = k.node
		switch {
		case k.fn != nil:
			fnID[k.fn] = int32(i)
		case k.global != nil:
			varID[k.global] = int32(i)
		}
	}
	fnIDs := func(m map[*ssa.Function]bool) (ids []int32) {
		for f := range m {
			if i, ok := fnID[f]; ok {
				ids = append(ids, i)
			}
		}
		slices.Sort(ids)
		return ids
	}
	varIDs := func(m map[*ssa.Global]bool) (ids []int32) {
		for v := range m {
			ids = append(ids, varID[v])
		}
		slices.Sort(ids)
		return ids
	}
	helps := map[int32]map[string]bool{}
	for i, k := range keys {
		fc := k.blank
		if k.fn != nil {
			fc = b.facts[k.fn]
		} else if k.global != nil {
			fc = b.vars[k.global]
		}
		if fc == nil {
			continue
		}
		n := &g.nodes[i]
		n.out = append(fnIDs(fc.fns), varIDs(fc.vars)...)
		slices.Sort(n.out)
		n.given, n.calls, n.muts = fnIDs(fc.given), fnIDs(fc.calls), varIDs(fc.muts)
		if k.fn != nil {
			n.shape = b.shape(k.fn.Signature)
		}
		n.invoke = sortedKeys(fc.invoke)
		for h := range fc.held {
			n.held = append(n.held, h)
		}
		slices.SortFunc(n.held, func(a, b method) int { return cmp.Or(cmp.Compare(a.of, b.of), cmp.Compare(a.node, b.node)) })
		n.byName, n.again = fc.byName, fc.again
		if len(fc.helps) > 0 {
			helps[int32(i)] = fc.helps
		}
		n.slots, n.types, n.shown = sortedKeys(fc.slots), sortedKeys(fc.types), sortedKeys(fc.shown)
		if k.fn == nil || isInitFunc(k.fn) {
			n.pkg = k.pkg
		}
	}
	b.link(g, fnID)
	b.w.owners(g)
	b.w.helpers(g, helps)
	g.startUp()
	g.reverse()
	return g
}

func pkgOf(t types.Type) *types.Package {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		return n.Obj().Pkg()
	}
	return nil
}

func sortedKeys(m map[int32]bool) []int32 {
	out := make([]int32, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// link connects the interface methods that are called with the methods of the
// types that are made, inside the module and outside it.
func (b *builder) link(g *graph, fnID map[*ssa.Function]int32) {
	byID := map[string][]int32{}
	for i, k := range b.slotList {
		byID[k.id] = append(byID[k.id], int32(i))
	}
	type links struct {
		slots []method
		ext   []int32
		named []int32
	}
	found := make([]links, len(b.methods))
	nodes := make([][]int32, len(b.methods)) // of the methods; -1 when there is none
	for t, sels := range b.methods {
		for _, sel := range sels {
			n, ok := fnID[b.prog.MethodValue(sel)]
			if !ok {
				n = -1
			}
			nodes[t] = append(nodes[t], n)
		}
	}
	each(len(b.methods), func(t int) {
		has := b.prog.MethodSets.MethodSet(b.madeList[t])
		known := map[*types.Interface]bool{}
		implements := func(i *types.Interface) bool {
			ok, done := known[i]
			if !done {
				ok = implementedBy(i, has)
				known[i] = ok
			}
			return ok
		}
		for k, sel := range b.methods[t] {
			n := nodes[t][k]
			if n < 0 {
				continue
			}
			id := sel.Obj().(*types.Func).Id()
			if sel.Obj().Exported() {
				found[t].named = append(found[t].named, n)
			}
			for _, s := range byID[id] {
				if implements(b.slotList[s].iface) {
					found[t].slots = append(found[t].slots, method{s, n})
				}
			}
			if slices.ContainsFunc(b.outside[id], func(o outsideIface) bool { return o.generic || implements(o.t) }) {
				found[t].ext = append(found[t].ext, n)
			}
		}
	})
	for t, f := range found {
		g.types[t] = madeType(f)
		for _, m := range f.slots {
			g.slots[m.of].impl = append(g.slots[m.of].impl, method{int32(t), m.node})
		}
	}
}

// implementedBy reports whether the methods in has are enough for i. It is
// types.Implements for a type whose method set is at hand, which matters in a
// module with thousands of copies of its packages built for tests.
func implementedBy(i *types.Interface, has *types.MethodSet) bool {
	if i.NumMethods() > has.Len() {
		return false
	}
	for k := range i.NumMethods() {
		m := i.Method(k)
		sel := has.Lookup(m.Pkg(), m.Name())
		if sel == nil || !types.Identical(sel.Type(), m.Type()) {
			return false
		}
	}
	return true
}

// startUp follows what runs while a package starts: its init functions and the
// initial values of its variables. When that can change a variable, code that
// uses the variable may meet what was put there, as in a table that init
// functions fill, so the variable leads to them. Functions that are only kept
// somewhere while a package starts do not run then: a table of handlers changes
// nothing. They do when code that runs calls a function value of their type that
// it can have from there (see closure.keep). What other packages put into such a
// table is known only after a first round, so there are two.
//
// TestMain does the same for the tests of its own package (see owners).
func (g *graph) startUp() {
	type found struct{ from, to int32 }
	var starts []int32
	for i := range g.nodes {
		n := &g.nodes[i]
		if isInitFunc(n.fn) || isTestMain(n) || n.fn == nil && len(n.out)+len(n.slots) > 0 {
			starts = append(starts, int32(i))
		}
	}
	scratch := sync.Pool{New: func() any { return newClosure(g) }}
	for range 2 {
		edges := make([][]found, len(starts))
		reached := make([][]int32, len(starts))
		each(len(starts), func(i int) {
			c := scratch.Get().(*closure)
			defer scratch.Put(c)
			s := starts[i]
			c.start(s)
			for _, n := range c.order {
				for _, v := range g.nodes[n].muts {
					if v != s {
						edges[i] = append(edges[i], found{v, s})
					}
				}
			}
			if !isTestMain(&g.nodes[s]) && (g.nodes[s].fn != nil || g.nodes[s].hidden) {
				reached[i] = slices.Clone(c.order)
			}
		})
		for i := range starts {
			for _, e := range edges[i] {
				if v := &g.nodes[e.from]; v.pkg == g.nodes[e.to].pkg || g.nodes[e.to].pkg == "" {
					v.out = append(v.out, e.to)
				} else {
					v.filled = append(v.filled, e.to)
				}
			}
			for _, n := range reached[i] {
				g.nodes[n].start = true
			}
		}
		for i := range g.nodes {
			n := &g.nodes[i]
			slices.Sort(n.out)
			slices.Sort(n.filled)
			n.out, n.filled = slices.Compact(n.out), slices.Compact(n.filled)
		}
	}
}

// isInitFunc reports whether f is one of the init functions people write.
func isInitFunc(f *ssa.Function) bool {
	return f != nil && f.Parent() == nil && strings.HasPrefix(f.Name(), "init#")
}

func isTestMain(n *node) bool { return n.owner < 0 && n.fn != nil && n.fn.Parent() == nil }

func (g *graph) reverse() {
	g.rev, g.filledBy = make([][]int32, len(g.nodes)), make([][]int32, len(g.nodes))
	byName := slices.ContainsFunc(g.nodes, func(n node) bool { return n.byName })
	for i := range g.nodes {
		n := &g.nodes[i]
		for _, j := range n.filled {
			g.filledBy[j] = append(g.filledBy[j], int32(i))
		}
		if n.again {
			for _, m := range g.mains {
				for _, j := range m {
					g.filledBy[j] = append(g.filledBy[j], int32(i))
				}
			}
		}
		for _, h := range n.helps {
			for _, j := range g.roots[h] {
				g.filledBy[j] = append(g.filledBy[j], int32(i))
			}
		}
		var to []int32
		to = append(to, n.out...)
		for _, s := range n.slots {
			for _, m := range g.slots[s].impl {
				to = append(to, m.node)
			}
		}
		for _, t := range n.types {
			to = append(to, g.types[t].ext...)
			if byName {
				to = append(to, g.types[t].named...)
			}
		}
		slices.Sort(to)
		for _, j := range slices.Compact(to) {
			// Code in a test runs only when that test does: another test, or the
			// generated main function, does not lead to it.
			if o := g.nodes[j].owner; o > 0 && o != n.owner {
				continue
			}
			g.rev[j] = append(g.rev[j], int32(i))
		}
	}
}

// closure finds everything a test can run. A function counts when something
// that runs names it. A method called through an interface counts when, in
// addition, something that runs makes a value of its type: that is what keeps
// a test from being tied to every implementation of an interface it uses.
type closure struct {
	g     *graph
	epoch uint32
	seen  []uint32 // by node; equal to epoch when reached
	live  []uint32 // by type
	calls []uint32 // by slot
	order []int32  // the nodes reached
	prev  []int32  // by node, in path
	mark  []uint32 // by node, in path; its own numbers
	turn  uint32
	// made lists the types whose methods reflection can find; byName says that
	// something that runs looks for them.
	made   []int32
	byName bool
	helps  []int32           // the tests, by owner number, that run in a process of their own
	kept   map[int32][]int32 // by shape: functions that are only kept somewhere, see keep
	called map[int32]bool    // the shapes that are called, see node.invoke
	looked map[int32]bool    // the nodes whose kept functions are noted
	now    bool              // only what runs at once counts, see start
	// linked are the packages of the test's program; nil stands for all.
	linked map[string]bool
}

func newClosure(g *graph) *closure {
	return &closure{g: g, seen: make([]uint32, len(g.nodes)), live: make([]uint32, len(g.types)), calls: make([]uint32, len(g.slots)),
		prev: make([]int32, len(g.nodes)), mark: make([]uint32, len(g.nodes))}
}

// start fills c with what runs when the node s does, at the start of a package.
func (c *closure) start(s int32) {
	c.now, c.linked = true, nil
	c.run([]int32{s}, c.g.nodes[s].owner, 0, nil)
	c.now = false
}

// run fills c from the nodes in from and reports whether it meets a target.
// Of the code that belongs to tests, only that of owner and main is entered, and
// that of the tests that it runs in another process.
func (c *closure) run(from []int32, owner, main int32, target []bool) bool {
	g, hit := c.g, false
	c.epoch++
	c.order, c.made, c.helps, c.byName = c.order[:0], c.made[:0], c.helps[:0], false
	push := func(i int32) {
		if c.seen[i] == c.epoch || !c.enters(i, owner, main) {
			return
		}
		c.seen[i] = c.epoch
		c.order = append(c.order, i)
		hit = hit || target != nil && target[i]
	}
	for _, i := range from {
		push(i)
	}
	if c.now {
		c.kept, c.called, c.looked = map[int32][]int32{}, map[int32]bool{}, map[int32]bool{}
	}
	named := 0 // of c.made, how many are done
	for k := 0; k < len(c.order); k++ {
		n := &g.nodes[c.order[k]]
		c.byName = c.byName || n.byName
		if c.now {
			for _, i := range n.calls {
				push(i)
			}
			for _, shape := range n.invoke {
				if !c.called[shape] {
					c.called[shape] = true
					for _, i := range c.kept[shape] {
						push(i)
					}
				}
			}
			c.keep(n, push)
		} else {
			for _, i := range n.out {
				push(i)
			}
			for _, i := range n.filled {
				push(i)
			}
			if n.again {
				for _, i := range g.mains[main] {
					push(i)
				}
			}
			for _, h := range n.helps {
				c.helps = append(c.helps, h)
				for _, i := range g.roots[h] {
					push(i)
				}
			}
		}
		for _, s := range n.slots {
			if c.calls[s] != c.epoch {
				c.calls[s] = c.epoch
				for _, m := range g.slots[s].impl {
					if c.live[m.of] == c.epoch {
						push(m.node)
					}
				}
			}
		}
		if c.now {
			for _, t := range n.shown {
				for _, i := range g.types[t].ext {
					push(i)
				}
				c.made = append(c.made, t)
			}
		}
		for _, t := range n.types {
			if c.live[t] != c.epoch {
				c.live[t] = c.epoch
				if !c.now {
					for _, i := range g.types[t].ext {
						push(i)
					}
					c.made = append(c.made, t)
				}
				for _, m := range g.types[t].slots {
					if c.calls[m.of] == c.epoch {
						push(m.node)
					}
				}
			}
		}
		for ; c.byName && named < len(c.made); named++ {
			for _, i := range g.types[c.made[named]].named {
				push(i)
			}
		}
	}
	return hit
}

// keep notes the functions that n names without running them, and those that the
// variables it uses may hold: the ones named by the code that makes the initial
// value, or by start-up code that can change the variable. Each runs once
// something calls a function value of its shape. It does the same for the methods
// of the values that n keeps as interfaces, which run once code outside the
// module gets such an interface.
func (c *closure) keep(n *node, push func(int32)) {
	hold := func(shape, i int32) {
		if c.called[shape] {
			push(i)
		} else {
			c.kept[shape] = append(c.kept[shape], i)
		}
	}
	add := func(n *node) {
		for _, i := range n.out {
			if f := &c.g.nodes[i]; f.fn == nil || isInitFunc(f.fn) || isTestMain(f) {
				continue
			}
			hold(c.g.nodes[i].shape, i)
		}
		for _, h := range n.held {
			for _, i := range c.g.types[h.node].ext {
				hold(h.of, i)
			}
		}
	}
	add(n)
	if n.fn == nil {
		return
	}
	var from func(i int32)
	from = func(i int32) { // i and what it runs
		if c.looked[i] {
			return
		}
		c.looked[i] = true
		add(&c.g.nodes[i])
		for _, j := range c.g.nodes[i].calls {
			from(j)
		}
	}
	for _, i := range n.out {
		v := &c.g.nodes[i]
		if v.fn != nil {
			continue
		}
		from(i)
		for _, by := range [][]int32{v.out, v.filled} {
			for _, j := range by {
				if s := &c.g.nodes[j]; s.fn == nil || isInitFunc(s.fn) { // a TestMain runs later
					from(j)
				}
			}
		}
	}
}

func (c *closure) enters(i, owner, main int32) bool {
	n := &c.g.nodes[i]
	return (n.owner == 0 || n.owner == owner || n.owner == main || slices.Contains(c.helps, n.owner)) && (n.pkg == "" || c.linked == nil || c.linked[n.pkg])
}

// path is a shortest way from the nodes in from to a target, over steps that
// are possible in the last run. A method is entered from the call that names
// it. Only when there is no such way does it follow from the place that makes
// the value, for a method that code outside the module calls.
func (c *closure) path(from []int32, owner, main int32, target []bool) []int32 {
	g := c.g
	for _, outside := range []bool{false, true} {
		c.turn++
		var queue []int32
		end := int32(-1)
		push := func(i, prev int32) {
			if c.mark[i] == c.turn || !c.enters(i, owner, main) {
				return
			}
			c.mark[i], c.prev[i] = c.turn, prev
			queue = append(queue, i)
			if end < 0 && target[i] {
				end = i
			}
		}
		for _, i := range from {
			push(i, -1)
		}
		for k := 0; k < len(queue) && end < 0; k++ {
			i := queue[k]
			n := &g.nodes[i]
			var next []int32
			next = append(append(next, n.out...), n.filled...)
			if n.again {
				next = append(next, g.mains[main]...)
			}
			for _, h := range n.helps {
				next = append(next, g.roots[h]...)
			}
			for _, s := range n.slots {
				for _, m := range g.slots[s].impl {
					if c.live[m.of] == c.epoch {
						next = append(next, m.node)
					}
				}
			}
			if outside {
				for _, t := range n.types {
					next = append(next, g.types[t].ext...)
					if c.byName {
						next = append(next, g.types[t].named...)
					}
				}
			}
			slices.Sort(next)
			for _, j := range next {
				push(j, i)
			}
		}
		if end >= 0 {
			var out []int32
			for i := end; i >= 0; i = c.prev[i] {
				out = append(out, i)
			}
			slices.Reverse(out)
			return out
		}
	}
	return nil
}

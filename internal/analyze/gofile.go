package analyze

import (
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/geoff-jiang/Reverberations/internal/plan"
	"github.com/geoff-jiang/Reverberations/internal/trace"
)

type funcKey struct{ pkg, recv, name string }

// span is the line range of a top-level declaration (doc comment included).
// fn is nil for anything that is not a function or method.
type span struct {
	start, end, declLine int
	fn                   *funcKey
	benign               bool // package clause or plain import: goFile compares these separately
	decl                 bool // constant, variable or type declaration: declItems compares these
}

// importSpec is one import: the name written before the path, if any, and the path.
type importSpec struct{ name, path string }

// bound is the name the spec is known by without asking the go command: the one
// written, else a guess from the path.
func (s importSpec) bound() string {
	if s.name != "" {
		return s.name
	}
	return importName(s.path)
}

// qualUse is a use of the qualifier name at a line.
type qualUse struct {
	name string
	line int
}

type parsed struct {
	lines   []string
	spans   []span
	pkgName string
	imports []importSpec
	uses    []qualUse // every x in x.Sel that no declaration of the file explains: a package qualifier, or a name of another file
	// comments holds the lines that contain only an ordinary comment: one that
	// cannot affect behaviour (not a directive or cgo preamble).
	comments map[int]bool
	// directives holds the lines of tool directives (//go:linkname, //export, ...).
	directives map[int]bool
	decls      []declItem
	fieldOrder map[string][]string // struct type -> its field names in order
}

func (m *mapper) parse(src []byte, rel string) (*parsed, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	pkg := m.pkgPath(rel, f.Name.Name)
	// Real positions: a //line directive must not move code away from the diff's lines.
	line := func(p token.Pos) int { return fset.PositionFor(p, false).Line }
	ps := &parsed{lines: strings.Split(string(src), "\n"), pkgName: f.Name.Name}
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		s := importSpec{path: p}
		if im.Name != nil {
			s.name = im.Name.Name
		}
		ps.imports = append(ps.imports, s)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil {
				ps.uses = append(ps.uses, qualUse{id.Name, line(id.Pos())})
			}
		}
		return true
	})
	ps.comments, ps.directives = map[int]bool{}, map[int]bool{}
	preamble := map[*ast.CommentGroup]bool{}
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && importsCDecl(g) {
			preamble[g.Doc] = true
		}
	}
	for _, g := range f.Comments {
		for _, c := range g.List {
			s, e := fset.PositionFor(c.Pos(), false), fset.PositionFor(c.End(), false)
			wholeLines := strings.TrimSpace(ps.lines[s.Line-1][:s.Column-1]) == "" && strings.TrimSpace(ps.lines[e.Line-1][e.Column-1:]) == ""
			if directive(c.Text) {
				for n := s.Line; n <= e.Line; n++ {
					ps.directives[n] = true
				}
			}
			if wholeLines && !preamble[g] && !directive(c.Text) {
				for n := s.Line; n <= e.Line; n++ {
					ps.comments[n] = true
				}
			}
		}
	}
	ps.decls, ps.fieldOrder = declItems(fset, src, f)
	ps.spans = append(ps.spans, span{start: line(f.Package), end: line(f.Name.End()), benign: true})
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			start := d.Pos()
			if d.Doc != nil {
				start = d.Doc.Pos()
			}
			ps.spans = append(ps.spans, span{start: line(start), end: line(d.End()), declLine: line(d.Pos()), fn: &funcKey{pkg, recvName(d), d.Name.Name}})
		case *ast.GenDecl:
			start := d.Pos()
			if d.Doc != nil {
				start = d.Doc.Pos()
			}
			ps.spans = append(ps.spans, span{start: line(start), end: line(d.End()), benign: plainImport(d) && !importsCDecl(d), decl: d.Tok != token.IMPORT})
		}
	}
	return ps, nil
}

// plainImport is an import declaration without blank or dot imports, which
// can run init code or change name resolution.
func plainImport(d *ast.GenDecl) bool {
	if d.Tok != token.IMPORT {
		return false
	}
	for _, sp := range d.Specs {
		if n := sp.(*ast.ImportSpec).Name; n != nil && (n.Name == "_" || n.Name == ".") {
			return false
		}
	}
	return true
}

// importsCDecl reports whether d imports "C"; the comment above it is a cgo preamble.
func importsCDecl(d *ast.GenDecl) bool {
	if d.Tok != token.IMPORT {
		return false
	}
	for _, sp := range d.Specs {
		if sp.(*ast.ImportSpec).Path.Value == `"C"` {
			return true
		}
	}
	return false
}

// directive reports whether a comment is read by a tool: build constraints,
// //go: pragmas (embed, generate, linkname, ...), //line and //export.
func directive(text string) bool {
	if body, ok := strings.CutPrefix(text, "/*"); ok {
		return strings.HasPrefix(body, "line ")
	}
	body := strings.TrimPrefix(text, "//")
	return strings.HasPrefix(body, "go:") || strings.HasPrefix(body, "line ") || strings.HasPrefix(body, "export ") ||
		strings.HasPrefix(strings.TrimSpace(body), "+build")
}

var majorVersion = regexp.MustCompile(`^v[0-9]+$`)

// importName guesses the local name of an unnamed import from its path.
func importName(p string) string {
	if d, b := path.Split(p); d != "" && majorVersion.MatchString(b) {
		return path.Base(d)
	}
	return path.Base(p)
}

func recvName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return ""
	}
	star := ""
	for t := d.Recv.List[0].Type; ; {
		switch x := t.(type) {
		case *ast.ParenExpr:
			t = x.X
		case *ast.StarExpr:
			star, t = "*", x.X
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		case *ast.Ident:
			return star + x.Name
		default:
			return star + "?"
		}
	}
}

// scan reports the functions touched by non-blank lines lo..hi, and the first
// line that is not wholly inside a function (0 if none).
func (ps *parsed) scan(lo, hi int) (fns []span, outside int) {
	for n := lo; n <= hi && n <= len(ps.lines); n++ {
		if n < 1 {
			continue
		}
		inFunc, inOther, benign, inDecl := false, false, false, false
		for _, s := range ps.spans {
			if s.start <= n && n <= s.end {
				if s.benign {
					benign = true
				} else if s.decl && !ps.directives[n] { // a directive line stays a gap: it changes how the declaration is built or linked
					inDecl = true
				} else if s.fn == nil {
					inOther = true
				} else {
					inFunc = true
					fns = append(fns, s)
					// A directive in the doc comment changes how the function is built or linked.
					if ps.directives[n] && n < s.declLine {
						inOther = true
					}
				}
			}
		}
		if ps.comments[n] && !inFunc {
			continue // an ordinary comment cannot change behaviour
		}
		// A blank line only matters inside a declaration, where it may be in a raw string.
		blank := strings.TrimSpace(ps.lines[n-1]) == ""
		if (benign || blank || inDecl) && !inFunc && !inOther {
			continue
		}
		if (!inFunc || inOther) && outside == 0 {
			outside = n
		}
	}
	return fns, outside
}

// removedFn is a function the base version had in a changed file and that the
// head version of that file lacks; removals() settles whether it is really gone.
type removedFn struct {
	key  funcKey
	file string
	line int
	test bool // declared in a _test.go file
}

// removedDecl is the same for a constant, variable, type, field or interface method.
type removedDecl struct {
	pkg  string
	it   declItem
	file string
	test bool
}

func (m *mapper) goFile(f changedFile, rel string) {
	if f.status == 'D' {
		m.deletedFile(f, rel)
		return
	}
	src, err := os.ReadFile(filepath.Join(m.root, filepath.FromSlash(f.path)))
	if err != nil {
		m.gap(f.path, 0, "cannot read file: "+err.Error())
		return
	}
	head, err := m.parse(src, rel)
	if err != nil {
		m.gap(f.path, 0, "cannot parse the head version: "+err.Error())
		return
	}
	if m.headFns == nil {
		m.headFns, m.headDecls = map[funcKey]bool{}, map[string]bool{}
	}
	headFn := map[funcKey]span{}
	for _, s := range head.spans {
		if s.fn != nil {
			m.headFns[*s.fn] = true
			if _, ok := headFn[*s.fn]; !ok {
				headFn[*s.fn] = s
			}
		}
	}
	pkg := m.pkgPath(rel, head.pkgName)
	for _, it := range head.decls {
		m.headDecls[pkg+" "+it.key] = true
	}
	var hunks []hunk
	if f.untracked || f.status == 'A' {
		hunks = []hunk{{newStart: 1, newCount: len(head.lines)}}
	} else if hunks, err = m.g.hunks(f.path); err != nil {
		m.gap(f.path, 0, "cannot diff: "+err.Error())
		return
	}
	if len(hunks) == 0 {
		m.gap(f.path, 0, "changed without any line difference (for example its mode)")
		return
	}
	var base *parsed
	if !f.untracked && f.status != 'A' {
		blob, err := m.g.baseBlob(f.path)
		if err == nil {
			base, err = m.parse(blob, rel)
		}
		if err != nil {
			m.gap(f.path, 0, "cannot parse the base version: "+err.Error())
		} else {
			m.header(f, rel, base, head)
		}
	}
	for _, h := range hunks {
		headOutside := 0
		if h.newCount > 0 {
			fns, outside := head.scan(h.newStart, h.newStart+h.newCount-1)
			for _, s := range fns {
				m.changedFn(f, rel, s)
			}
			if headOutside = outside; outside > 0 {
				m.gap(f.path, outside, "change outside any function (import, directive, comment or package clause)")
			}
		}
		if h.oldCount == 0 || base == nil {
			continue
		}
		fns, outside := base.scan(h.oldStart, h.oldStart+h.oldCount-1)
		for _, s := range fns {
			if hs, ok := headFn[*s.fn]; ok {
				m.changedFn(f, rel, hs) // lines were deleted from a function that is still there
			} else {
				m.removedFns = append(m.removedFns, removedFn{*s.fn, f.path, s.declLine, strings.HasSuffix(rel, "_test.go")})
			}
		}
		where := "base version lines " + itoa(h.oldStart) + "-" + itoa(h.oldStart+h.oldCount-1)
		if outside > 0 && h.newCount == 0 {
			m.gap(f.path, 0, "lines removed outside any function ("+where+")")
		} else if outside > 0 && headOutside == 0 {
			m.gap(f.path, 0, "code outside functions was replaced ("+where+")")
		}
	}
	m.declarations(f, rel, base, head, hunks)
}

// changedFn records a function of the head version that a hunk touches.
func (m *mapper) changedFn(f changedFile, rel string, s span) {
	if s.fn.name == "init" && s.fn.recv == "" {
		m.mark(path.Dir(rel), "has a changed init function", strings.HasSuffix(rel, "_test.go"))
		return
	}
	if s.fn.name == "TestMain" && s.fn.recv == "" && strings.HasSuffix(rel, "_test.go") {
		m.mark(path.Dir(rel), "has a changed TestMain", true)
	}
	m.plan.ChangedFunctions = append(m.plan.ChangedFunctions, plan.Function{
		Package: s.fn.pkg, Receiver: s.fn.recv, Name: s.fn.name, File: f.path, Line: s.declLine})
}

// deletedFile takes everything the base version of a deleted Go file declared
// as a removal candidate, and reports what cannot be traced to a declaration.
func (m *mapper) deletedFile(f changedFile, rel string) {
	blob, err := m.g.baseBlob(f.path)
	var base *parsed
	if err == nil {
		base, err = m.parse(blob, rel)
	}
	if err != nil {
		m.gap(f.path, 0, "cannot parse the base version of the deleted file: "+err.Error())
		return
	}
	test := strings.HasSuffix(rel, "_test.go")
	for _, s := range base.spans {
		if s.fn != nil {
			m.removedFns = append(m.removedFns, removedFn{*s.fn, f.path, s.declLine, test})
		}
	}
	pkg := m.pkgPath(rel, base.pkgName)
	for _, it := range base.decls {
		if it.parent == "" { // a removed type already says its fields and methods are gone
			m.removedDecls = append(m.removedDecls, removedDecl{pkg, it, f.path, test})
		}
	}
	for n := range base.lines {
		if l := strings.TrimSpace(base.lines[n]); constraint.IsGoBuild(l) || constraint.IsPlusBuild(l) {
			continue // the file was built; its constraint line says nothing more
		}
		if _, outside := base.scan(n+1, n+1); outside > 0 {
			m.gap(f.path, 0, "deleted file had code outside any function that cannot be traced (base version line "+itoa(n+1)+": a directive or other non-declaration)")
			return
		}
	}
}

// removals settles the removal candidates once every changed file has been
// read. A declaration that head has in another file of its package moved, it
// was not removed; the file that gained it reports it as changed. The rest are
// named (Removed) and handed to the base trace. init functions and TestMain
// cannot be told apart by name, so they only mark their package.
func (m *mapper) removals() {
	seen := map[funcKey]bool{}
	for _, r := range m.removedFns {
		k := r.key
		switch {
		case k.recv == "" && k.name == "init":
			m.markPkg(k.pkg, "had an init function that was removed", r.test)
			continue
		case k.recv == "" && k.name == "TestMain" && r.test:
			m.markPkg(k.pkg, "had a TestMain that was removed", true)
			continue
		case m.headFns[k] || seen[k]:
			continue
		}
		seen[k] = true
		m.plan.ChangedFunctions = append(m.plan.ChangedFunctions, plan.Function{
			Package: k.pkg, Receiver: k.recv, Name: k.name, File: r.file, Line: r.line, Removed: true})
		m.rSeeds = append(m.rSeeds, trace.Seed{Package: k.pkg, Receiver: k.recv, Name: k.name})
		m.markPkg(k.pkg, "has a removed function "+k.name, r.test)
	}
	seenDecl := map[string]bool{}
	for _, r := range m.removedDecls {
		id := r.pkg + " " + r.it.key
		if m.headDecls[id] || seenDecl[id] {
			continue
		}
		seenDecl[id] = true
		m.plan.ChangedDeclarations = append(m.plan.ChangedDeclarations, plan.Declaration{
			Kind: r.it.kind, Package: r.pkg, Name: r.it.name, File: r.file, Line: r.it.line, Removed: true})
		m.rDecls = append(m.rDecls, trace.Decl{Kind: r.it.kind, Package: r.pkg, Name: r.it.name})
		m.markPkg(r.pkg, "has a removed "+r.it.kind+" "+r.it.name, r.test)
	}
}

// markPkg is mark for a package path.
func (m *mapper) markPkg(pkg, why string, own bool) {
	m.marks = append(m.marks, trace.Mark{Package: pkg, Why: why, Own: own})
}

// header reports package clause and import changes that alter the meaning of
// code whose own lines did not change.
func (m *mapper) header(f changedFile, rel string, base, head *parsed) {
	if base.pkgName != head.pkgName {
		m.gap(f.path, 0, "package renamed from "+base.pkgName+" to "+head.pkgName)
	}
	m.reboundImports(f, rel, base, head)
}

// reboundImports finds code that an import added to the file makes mean
// something else although its own lines are the same: it names the package by
// a name that the old import bound to another package, as when a directory is
// swapped for one that declares the same package name. That code is changed.
// A dot or blank import cannot be told from its lines: its changed line is
// already reported by scan.
func (m *mapper) reboundImports(f changedFile, rel string, base, head *parsed) {
	had := map[importSpec]bool{}
	for _, s := range base.imports {
		had[s] = true
	}
	var added []importSpec
	kept := map[string]bool{} // names that unchanged imports go by
	for _, s := range head.imports {
		switch {
		case s.name == "_" || s.name == "." || s.path == "C":
		case !had[s]:
			added = append(added, s)
		default:
			kept[s.bound()] = true
		}
	}
	var cands []qualUse
	for _, u := range head.uses {
		if !kept[u.name] {
			cands = append(cands, u)
		}
	}
	if len(added) == 0 || len(cands) == 0 {
		return // an import added with the code that uses it needs nothing more
	}
	var unnamed []string
	for _, s := range added {
		if s.name == "" {
			unnamed = append(unnamed, s.path)
		}
	}
	names := m.packageNames(unnamed)
	goes := map[string]bool{} // names the added imports go by
	for _, s := range added {
		if s.name != "" {
			goes[s.name] = true
		} else {
			goes[names[s.path]] = true
		}
	}
	pkg := m.pkgPath(rel, head.pkgName)
	for _, u := range cands {
		if !goes[u.name] {
			continue
		}
		if fn := head.funcAt(u.line); fn != nil {
			m.changedFn(f, rel, *fn)
		} else if it := head.declAt(u.line); it != nil {
			m.plan.ChangedDeclarations = append(m.plan.ChangedDeclarations, plan.Declaration{Kind: it.kind, Package: pkg, Name: it.name, File: f.path, Line: it.line})
		}
	}
}

// funcAt is the function whose lines include line.
func (ps *parsed) funcAt(line int) *span {
	for i, s := range ps.spans {
		if s.fn != nil && s.start <= line && line <= s.end {
			return &ps.spans[i]
		}
	}
	return nil
}

// declAt is the smallest constant, variable, type, field or method whose lines include line.
func (ps *parsed) declAt(line int) *declItem {
	var in *declItem
	for i, it := range ps.decls {
		if it.start <= line && line <= it.end && (in == nil || it.end-it.start < in.end-in.start) {
			in = &ps.decls[i]
		}
	}
	return in
}

// packageNames asks the go command for the package name of each import path,
// since a path only says what the package is called by convention. A path it
// cannot resolve gets the name its last element suggests.
func (m *mapper) packageNames(paths []string) map[string]string {
	if m.pkgNames == nil {
		m.pkgNames = map[string]string{}
	}
	var todo []string
	for _, p := range paths {
		if _, ok := m.pkgNames[p]; !ok {
			todo = append(todo, p)
		}
	}
	if len(todo) > 0 {
		cmd := exec.Command("go", append([]string{"list", "-e", "-f", "{{.ImportPath}}\t{{.Name}}", "--"}, todo...)...)
		cmd.Dir = filepath.Join(m.root, filepath.FromSlash(m.modRel))
		cmd.Env = append(os.Environ(), m.goEnv...)
		out, _ := cmd.Output() // a path that does not resolve has no name, and is guessed below
		for _, line := range strings.Split(string(out), "\n") {
			if p, n, ok := strings.Cut(line, "\t"); ok && n != "" {
				m.pkgNames[p] = n
			}
		}
		for _, p := range todo {
			if _, ok := m.pkgNames[p]; !ok {
				m.pkgNames[p] = importName(p)
			}
		}
	}
	return m.pkgNames
}

func itoa(n int) string { return strconv.Itoa(n) }

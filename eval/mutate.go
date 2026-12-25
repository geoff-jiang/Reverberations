package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Categories of breakage, in the order shares are handed out.
const (
	CatFunction = "function"
	CatConst    = "constant"
	CatType     = "type"
	CatDeletion = "deletion"
)

var Categories = []string{CatFunction, CatConst, CatType, CatDeletion}

// Edit replaces the bytes [Start,End) of File (slash path, relative to the
// checkout) with New. Every breakage is one edit: small by construction.
type Edit struct {
	File  string `json:"file"`
	Start int    `json:"start"`
	End   int    `json:"end"`
	New   string `json:"new"`
}

// Candidate is a possible breakage. It becomes a breakage once it compiles.
type Candidate struct {
	Category string `json:"category"`
	Operator string `json:"operator"`
	Line     int    `json:"line"`
	Desc     string `json:"description"`
	Edit
}

func (c Candidate) key() string { return fmt.Sprintf("%s:%d", c.File, c.Line) }

// Apply returns src with the edit applied.
func (e Edit) Apply(src []byte) []byte {
	out := append([]byte(nil), src[:e.Start]...)
	out = append(out, e.New...)
	return append(out, src[e.End:]...)
}

// SourceFiles lists the non-test Go files of the root module of a checkout, sorted.
// shortcut: files with build constraints or GOOS/GOARCH suffixes are skipped, not
// mutated, so no breakage lands in a file the active build ignores; upgrade when a
// repository's code mostly lives behind constraints.
func SourceFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if p != root {
				if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor" {
					return filepath.SkipDir
				}
				if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
					return filepath.SkipDir // another module
				}
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || platformSuffix(name) {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if hasBuildConstraint(src) {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(files)
	return files, err
}

var knownOS = map[string]bool{"linux": true, "windows": true, "darwin": true, "freebsd": true, "openbsd": true, "netbsd": true, "plan9": true, "solaris": true, "js": true, "wasip1": true, "android": true, "ios": true, "aix": true, "dragonfly": true, "illumos": true}
var knownArch = map[string]bool{"amd64": true, "386": true, "arm": true, "arm64": true, "wasm": true, "riscv64": true, "ppc64": true, "ppc64le": true, "s390x": true, "mips": true, "mipsle": true, "loong64": true}

func platformSuffix(name string) bool {
	parts := strings.Split(strings.TrimSuffix(name, ".go"), "_")
	for _, p := range parts[1:] {
		if knownOS[p] || knownArch[p] {
			return true
		}
	}
	return false
}

func hasBuildConstraint(src []byte) bool {
	for _, l := range strings.Split(string(src), "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "//go:build") || strings.HasPrefix(l, "// +build") {
			return true
		}
		if strings.HasPrefix(l, "package ") {
			return false
		}
	}
	return false
}

// Enumerate lists every candidate breakage of the given files, in a fixed order
// (file, then position in the file, then operator).
func Enumerate(root string, files []string) ([]Candidate, error) {
	var all []Candidate
	for _, f := range files {
		src, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			return nil, err
		}
		cs, err := EnumerateSource(f, src)
		if err != nil {
			return nil, err
		}
		all = append(all, cs...)
	}
	return all, nil
}

// EnumerateSource lists the candidates of one file.
func EnumerateSource(file string, src []byte) ([]Candidate, error) {
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, file, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	m := &miner{file: file, src: src, fset: fset}
	for _, d := range af.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			m.funcDecl(d)
		case *ast.GenDecl:
			m.genDecl(d)
		}
	}
	sort.SliceStable(m.out, func(i, j int) bool {
		if m.out[i].Start != m.out[j].Start {
			return m.out[i].Start < m.out[j].Start
		}
		return m.out[i].Operator < m.out[j].Operator
	})
	return m.out, nil
}

type miner struct {
	file string
	src  []byte
	fset *token.FileSet
	out  []Candidate
}

func (m *miner) off(p token.Pos) int        { return m.fset.Position(p).Offset }
func (m *miner) line(p token.Pos) int       { return m.fset.Position(p).Line }
func (m *miner) text(a, b token.Pos) string { return string(m.src[m.off(a):m.off(b)]) }

func (m *miner) add(cat, op string, at token.Pos, start, end int, repl, desc string) {
	m.out = append(m.out, Candidate{Category: cat, Operator: op, Line: m.line(at), Desc: desc,
		Edit: Edit{File: m.file, Start: start, End: end, New: repl}})
}

// lineSpan widens [a,b) to whole lines when nothing else shares them, so that a
// deleted statement leaves no blank line behind; otherwise it returns [a,b).
func (m *miner) lineSpan(a, b int) (int, int) {
	s := a
	for s > 0 && (m.src[s-1] == ' ' || m.src[s-1] == '\t') {
		s--
	}
	if s > 0 && m.src[s-1] != '\n' {
		return a, b
	}
	e := b
	for e < len(m.src) && (m.src[e] == ' ' || m.src[e] == '\t') {
		e++
	}
	if e+1 < len(m.src) && m.src[e] == '/' && m.src[e+1] == '/' { // trailing comment
		for e < len(m.src) && m.src[e] != '\n' {
			e++
		}
	}
	if e < len(m.src) && m.src[e] != '\n' {
		return a, b
	}
	if e < len(m.src) {
		e++
	}
	return s, e
}

// --- functions -------------------------------------------------------------

var swapOp = map[token.Token]string{
	token.EQL: "!=", token.NEQ: "==", token.LSS: "<=", token.LEQ: "<", token.GTR: ">=", token.GEQ: ">",
	token.LAND: "||", token.LOR: "&&", token.ADD: "-", token.SUB: "+",
}

func (m *miner) funcDecl(fd *ast.FuncDecl) {
	if fd.Body == nil {
		return
	}
	name := fd.Name.Name
	if fd.Recv != nil && len(fd.Recv.List) > 0 {
		name = strings.TrimPrefix(m.text(fd.Recv.List[0].Type.Pos(), fd.Recv.List[0].Type.End()), "*") + "." + name
	}
	if len(fd.Body.List) > 0 {
		b := m.off(fd.Body.Lbrace) + 1
		m.add(CatFunction, "panic-body", fd.Pos(), b, m.off(fd.Body.Rbrace), "\n\tpanic(\"reverberations: injected\")\n", "body of "+name+" replaced by a panic")
	}
	m.block(fd.Body, fd.Type, name)
	if n := fd.Name.Name; n != "init" && n != "main" && n != "TestMain" {
		start := fd.Pos()
		if fd.Doc != nil {
			start = fd.Doc.Pos()
		}
		a, b := m.lineSpan(m.off(start), m.off(fd.End()))
		if b < len(m.src) && m.src[b] == '\n' { // the blank line after it goes too
			b++
		}
		m.add(CatDeletion, "delete-function", fd.Pos(), a, b, "", name+" is deleted")
	}
}

// block walks statements and expressions of a function body. fn is the type of
// the innermost enclosing function, for zero-value returns.
func (m *miner) block(body *ast.BlockStmt, fn *ast.FuncType, name string) {
	var walk func(n ast.Node, fn *ast.FuncType) bool
	walk = func(n ast.Node, fn *ast.FuncType) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			ast.Inspect(n.Body, func(c ast.Node) bool { return walk(c, n.Type) })
			return false
		case *ast.IfStmt:
			m.negate(n.Cond, name, "if")
		case *ast.ForStmt:
			if n.Cond != nil {
				m.negate(n.Cond, name, "for")
			}
		case *ast.BinaryExpr:
			if r, ok := swapOp[n.Op]; ok && !isStringLit(n.X) && !isStringLit(n.Y) {
				a := m.off(n.OpPos)
				m.add(CatFunction, "change-operator", n.OpPos, a, a+len(n.Op.String()), r, fmt.Sprintf("in %s, %s becomes %s", name, n.Op, r))
			}
		case *ast.BasicLit:
			m.literal(CatFunction, "change-literal", n, "in "+name)
		case *ast.ReturnStmt:
			m.zeroReturn(n, fn, name)
		case *ast.BlockStmt:
			m.statements(n.List, name)
		case *ast.CaseClause:
			m.statements(n.Body, name)
		case *ast.CommClause:
			m.statements(n.Body, name)
		case *ast.SwitchStmt:
			m.cases(n.Body, name, "switch")
		case *ast.TypeSwitchStmt:
			m.cases(n.Body, name, "type switch")
		case *ast.SelectStmt:
			m.cases(n.Body, name, "select")
		case *ast.CompositeLit:
			m.elements(n, name)
		}
		return true
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		return walk(n, fn)
	})
}

func isStringLit(e ast.Expr) bool {
	l, ok := e.(*ast.BasicLit)
	return ok && l.Kind == token.STRING
}

func (m *miner) negate(cond ast.Expr, name, what string) {
	a, b := m.off(cond.Pos()), m.off(cond.End())
	m.add(CatFunction, "negate-condition", cond.Pos(), a, b, "!("+string(m.src[a:b])+")", fmt.Sprintf("in %s, the %s condition is negated", name, what))
}

// literal changes an int, string or bool literal to a neighbouring value.
func (m *miner) literal(cat, op string, l *ast.BasicLit, where string) {
	a, b := m.off(l.Pos()), m.off(l.End())
	switch l.Kind {
	case token.INT:
		v, err := strconv.ParseInt(l.Value, 0, 64)
		if err != nil {
			return
		}
		m.add(cat, op, l.Pos(), a, b, strconv.FormatInt(v+1, 10), fmt.Sprintf("%s, %s becomes %d", where, l.Value, v+1))
	case token.STRING:
		if !strings.HasPrefix(l.Value, `"`) || len(l.Value) < 3 {
			return
		}
		m.add(cat, op, l.Pos(), a, b, l.Value[:len(l.Value)-1]+`x"`, fmt.Sprintf("%s, %s gains a trailing x", where, l.Value))
	}
}

func (m *miner) zeroReturn(r *ast.ReturnStmt, fn *ast.FuncType, name string) {
	if fn == nil || fn.Results == nil || len(r.Results) == 0 {
		return
	}
	var zeros []string
	for _, f := range fn.Results.List {
		z := zeroOf(f.Type)
		if z == "" {
			return
		}
		n := len(f.Names)
		if n == 0 {
			n = 1
		}
		for i := 0; i < n; i++ {
			zeros = append(zeros, z)
		}
	}
	if len(zeros) != len(r.Results) {
		return
	}
	a, b := m.off(r.Results[0].Pos()), m.off(r.Results[len(r.Results)-1].End())
	repl := strings.Join(zeros, ", ")
	if string(m.src[a:b]) == repl {
		return
	}
	m.add(CatFunction, "zero-return", r.Pos(), a, b, repl, fmt.Sprintf("in %s, return %s becomes return %s", name, string(m.src[a:b]), repl))
}

// zeroOf is the zero value of a result type, when the syntax alone tells it.
func zeroOf(t ast.Expr) string {
	switch t := t.(type) {
	case *ast.Ident:
		switch t.Name {
		case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "float32", "float64", "byte", "rune":
			return "0"
		case "string":
			return `""`
		case "bool":
			return "false"
		case "error", "any":
			return "nil"
		}
	case *ast.StarExpr, *ast.ArrayType, *ast.MapType, *ast.FuncType, *ast.ChanType, *ast.InterfaceType:
		if a, ok := t.(*ast.ArrayType); ok && a.Len != nil {
			return ""
		}
		return "nil"
	}
	return ""
}

// --- deletions -------------------------------------------------------------

// statements offers each removable statement of a list. Declarations and
// definitions are left alone: removing them mostly breaks the build.
func (m *miner) statements(list []ast.Stmt, name string) {
	for _, s := range list {
		kind := ""
		switch s := s.(type) {
		case *ast.ExprStmt:
			kind = "call"
		case *ast.IncDecStmt:
			kind = "increment"
		case *ast.DeferStmt:
			kind = "defer"
		case *ast.GoStmt:
			kind = "go"
		case *ast.SendStmt:
			kind = "send"
		case *ast.IfStmt:
			kind = "if"
		case *ast.ForStmt, *ast.RangeStmt:
			kind = "loop"
		case *ast.BranchStmt:
			kind = s.Tok.String()
		case *ast.ReturnStmt:
			if len(s.Results) == 0 {
				kind = "return"
			}
		case *ast.AssignStmt:
			if s.Tok != token.DEFINE {
				m.dropAssign(s, name)
			}
		}
		if kind == "" {
			continue
		}
		a, b := m.lineSpan(m.off(s.Pos()), m.off(s.End()))
		m.add(CatDeletion, "delete-statement", s.Pos(), a, b, "", fmt.Sprintf("in %s, the %s statement is deleted", name, kind))
	}
}

func (m *miner) dropAssign(s *ast.AssignStmt, name string) {
	a, b := m.lineSpan(m.off(s.Pos()), m.off(s.End()))
	m.add(CatFunction, "drop-assignment", s.Pos(), a, b, "", fmt.Sprintf("in %s, the assignment %q is dropped", name, oneLine(m.text(s.Pos(), s.End()))))
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 60 {
		s = s[:57] + "..."
	}
	return s
}

func (m *miner) cases(body *ast.BlockStmt, name, what string) {
	for _, s := range body.List {
		a, b := m.off(s.Pos()), m.off(s.End())
		var label string
		switch c := s.(type) {
		case *ast.CaseClause:
			label = "default"
			if c.List != nil {
				label = oneLine(m.text(c.List[0].Pos(), c.List[len(c.List)-1].End()))
			}
		case *ast.CommClause:
			label = "comm"
		}
		a, b = m.lineSpan(a, b)
		m.add(CatDeletion, "delete-case", s.Pos(), a, b, "", fmt.Sprintf("in %s, the case %s of a %s is deleted", name, label, what))
	}
}

func (m *miner) elements(c *ast.CompositeLit, name string) {
	for i, e := range c.Elts {
		a, b := m.off(e.Pos()), m.off(e.End())
		if m.line(e.Pos()) != m.line(c.Lbrace) && m.line(e.End()) != m.line(c.Rbrace) {
			// multi-line literal: the element and its comma go
			if b < len(m.src) && m.src[b] == ',' {
				b++
			}
			a, b = m.lineSpan(a, b)
		} else if i+1 < len(c.Elts) {
			b = m.off(c.Elts[i+1].Pos())
		} else if i > 0 {
			a = m.off(c.Elts[i-1].End())
		}
		m.add(CatDeletion, "delete-element", e.Pos(), a, b, "", fmt.Sprintf("in %s, the literal element %q is deleted", name, oneLine(m.text(e.Pos(), e.End()))))
	}
}

// --- package-level declarations --------------------------------------------

func (m *miner) genDecl(d *ast.GenDecl) {
	switch d.Tok {
	case token.CONST, token.VAR:
		cat := CatConst
		op := "const-literal"
		if d.Tok == token.VAR {
			op = "var-literal"
		}
		for _, sp := range d.Specs {
			vs := sp.(*ast.ValueSpec)
			for _, v := range vs.Values {
				ast.Inspect(v, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.FuncLit:
						// code inside a function literal is a function change
						m.block(n.Body, n.Type, vs.Names[0].Name)
						return false
					case *ast.BasicLit:
						m.literal(cat, op, n, d.Tok.String()+" "+vs.Names[0].Name)
					case *ast.CompositeLit:
						m.elements(n, vs.Names[0].Name) // a table of values
					}
					return true
				})
			}
		}
	case token.TYPE:
		for _, sp := range d.Specs {
			m.typeSpec(sp.(*ast.TypeSpec))
		}
	}
}

var widen = map[string]string{"int": "int64", "int64": "int32", "int32": "int64", "uint": "uint64", "uint32": "uint64", "uint64": "uint32", "int8": "int16", "uint8": "uint16", "uint16": "uint32", "float64": "float32", "float32": "float64"}

func (m *miner) typeSpec(ts *ast.TypeSpec) {
	switch t := ts.Type.(type) {
	case *ast.Ident:
		if r, ok := widen[t.Name]; ok && !ts.Assign.IsValid() {
			m.add(CatType, "type-definition", t.Pos(), m.off(t.Pos()), m.off(t.End()), r, fmt.Sprintf("type %s is defined as %s instead of %s", ts.Name.Name, r, t.Name))
		}
	case *ast.StructType:
		m.structType(ts.Name.Name, t)
	case *ast.InterfaceType:
		for _, f := range t.Methods.List {
			if _, ok := f.Type.(*ast.FuncType); !ok || len(f.Names) != 1 {
				continue
			}
			a, b := m.lineSpan(m.off(f.Pos()), m.off(f.End()))
			m.add(CatType, "interface-method", f.Pos(), a, b, "", fmt.Sprintf("method %s.%s is removed from the interface", ts.Name.Name, f.Names[0].Name))
		}
	}
}

func (m *miner) structType(tn string, st *ast.StructType) {
	var prev *ast.Field
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 {
			m.embedded(tn, f)
		}
		if f.Tag != nil {
			m.tag(tn, f)
		}
		if len(f.Names) == 1 {
			fname := tn + "." + f.Names[0].Name
			if f.Tag == nil && f.Names[0].IsExported() {
				m.add(CatType, "struct-tag", f.Type.End(), m.off(f.End()), m.off(f.End()), " `json:\"-\"`", "field "+fname+" gets the tag json:\"-\"")
			}
			if id, ok := f.Type.(*ast.Ident); ok {
				if r, ok := widen[id.Name]; ok {
					m.add(CatType, "field-type", id.Pos(), m.off(id.Pos()), m.off(id.End()), r, fmt.Sprintf("field %s has type %s instead of %s", fname, r, id.Name))
				}
			}
			// two neighbouring one-line fields swap places
			if prev != nil && len(prev.Names) == 1 && f.Doc == nil && prev.Doc == nil && f.Comment == nil && prev.Comment == nil &&
				m.line(prev.End()) == m.line(prev.Pos()) && m.line(f.Pos()) == m.line(prev.End())+1 && m.line(f.End()) == m.line(f.Pos()) {
				a, _ := m.lineSpan(m.off(prev.Pos()), m.off(prev.End()))
				_, b := m.lineSpan(m.off(f.Pos()), m.off(f.End()))
				first := strings.SplitAfterN(string(m.src[a:b]), "\n", 2)
				if len(first) == 2 && first[1] != "" {
					m.add(CatType, "field-order", prev.Pos(), a, b, first[1]+first[0], fmt.Sprintf("fields %s.%s and %s swap places", tn, prev.Names[0].Name, f.Names[0].Name))
				}
			}
		}
		prev = f
	}
}

// embedded drops an embedded field: its promoted fields and methods are gone,
// which still compiles when nothing names them statically (an interface checked
// at run time, a field read through reflection or encoding).
func (m *miner) embedded(tn string, f *ast.Field) {
	a, b := m.lineSpan(m.off(f.Pos()), m.off(f.End()))
	m.add(CatType, "embedded-drop", f.Pos(), a, b, "", fmt.Sprintf("the embedded field %s of %s is removed", oneLine(m.text(f.Type.Pos(), f.Type.End())), tn))
}

// tagKeys are the struct tag keys that name a field in an encoding.
var tagKeys = map[string]bool{"json": true, "yaml": true, "toml": true, "mapstructure": true}

// tagValue is one key:"value" pair of a raw (backquoted) struct tag; Start and
// End delimit the value inside the quotes, in bytes of the raw tag text.
type tagValue struct {
	Key        string
	Value      string
	Start, End int
}

// parseTag reads the pairs of a struct tag the way reflect.StructTag does. A
// value with an escape is left out: its offsets would not match the source.
func parseTag(tag string) []tagValue {
	var out []tagValue
	i := 0
	for i < len(tag) {
		for i < len(tag) && tag[i] == ' ' {
			i++
		}
		j := i
		for j < len(tag) && tag[j] > ' ' && tag[j] != ':' && tag[j] != '"' && tag[j] != 0x7f {
			j++
		}
		if j == i || j+1 >= len(tag) || tag[j] != ':' || tag[j+1] != '"' {
			break
		}
		key := tag[i:j]
		k := j + 2
		for k < len(tag) && tag[k] != '"' {
			if tag[k] == '\\' {
				k++
			}
			k++
		}
		if k >= len(tag) {
			break
		}
		if v := tag[j+2 : k]; !strings.Contains(v, "\\") {
			out = append(out, tagValue{key, v, j + 2, k})
		}
		i = k + 1
	}
	return out
}

// omitemptyAt is the index of ",omitempty" as a whole option of a tag value, or -1.
func omitemptyAt(v string) int {
	for from := 0; ; {
		i := strings.Index(v[from:], ",omitempty")
		if i < 0 {
			return -1
		}
		i += from
		if end := i + len(",omitempty"); end == len(v) || v[end] == ',' {
			return i
		}
		from = i + 1
	}
}

// tag changes the encoding of a field that already has a tag: the key it is
// encoded under is renamed (json, yaml, toml, mapstructure), or its omitempty
// option is dropped.
func (m *miner) tag(tn string, f *ast.Field) {
	raw := f.Tag.Value
	if !strings.HasPrefix(raw, "`") || len(f.Names) != 1 {
		return
	}
	fname := tn + "." + f.Names[0].Name
	base := m.off(f.Tag.Pos()) + 1 // the raw tag text starts after the backquote
	renamed, dropped := false, false
	for _, tv := range parseTag(raw[1 : len(raw)-1]) {
		if !tagKeys[tv.Key] {
			continue
		}
		name, _, _ := strings.Cut(tv.Value, ",")
		if !renamed && name != "" && name != "-" {
			renamed = true
			at := base + tv.Start + len(name)
			m.add(CatType, "tag-rename", f.Tag.Pos(), at, at, "_x", fmt.Sprintf("the %s key of %s is renamed from %q to %q", tv.Key, fname, name, name+"_x"))
		}
		if i := omitemptyAt(tv.Value); !dropped && i >= 0 {
			dropped = true
			at := base + tv.Start + i
			m.add(CatType, "tag-omitempty", f.Tag.Pos(), at, at+len(",omitempty"), "", fmt.Sprintf("the omitempty option of the %s tag of %s is removed", tv.Key, fname))
		}
	}
}

// --- sampling --------------------------------------------------------------

// Shares splits n over the categories: equal, the remainder going to the first ones.
func Shares(n int) map[string]int {
	s := map[string]int{}
	for i, c := range Categories {
		s[c] = n / len(Categories)
		if i < n%len(Categories) {
			s[c]++
		}
	}
	return s
}

// CategoryStats records what sampling did in one category.
type CategoryStats struct {
	Category   string         `json:"category"`
	Share      int            `json:"share"`
	Accepted   int            `json:"accepted"`
	Attempts   int            `json:"attempts"`
	Rejected   map[string]int `json:"rejected"`   // reason -> count
	Candidates map[string]int `json:"candidates"` // operator -> how many exist
	Accepts    map[string]int `json:"accepted_by_operator"`
	Shortfall  string         `json:"shortfall,omitempty"`
}

// maxAttemptsPerShare bounds the Docker compile checks spent per accepted breakage.
const maxAttemptsPerShare = 12

// Sample picks the breakages: per category, the candidates are shuffled with the
// seed, operators take turns (so no one operator dominates), and a candidate
// counts once accept says it compiles. Two candidates at one line are never both
// taken. accept returns "" to accept, or the reason for the rejection.
// A category that cannot reach its share says why in Shortfall; nothing else
// fills its place.
func Sample(cands []Candidate, n int, seed uint64, accept func(Candidate) string) ([]Candidate, []CategoryStats) {
	rng := rand.New(rand.NewPCG(seed, 0x7265766572626572))
	var chosen []Candidate
	var stats []CategoryStats
	shares := Shares(n)
	for _, cat := range Categories {
		st := CategoryStats{Category: cat, Share: shares[cat], Rejected: map[string]int{}, Candidates: map[string]int{}, Accepts: map[string]int{}}
		byOp := map[string][]Candidate{}
		for _, c := range cands {
			if c.Category == cat {
				byOp[c.Operator] = append(byOp[c.Operator], c)
				st.Candidates[c.Operator]++
			}
		}
		ops := make([]string, 0, len(byOp))
		for op := range byOp {
			ops = append(ops, op)
		}
		sort.Strings(ops)
		for _, op := range ops { // Fisher-Yates by hand: the algorithm is part of the seed's meaning
			q := byOp[op]
			for i := len(q) - 1; i > 0; i-- {
				j := rng.IntN(i + 1)
				q[i], q[j] = q[j], q[i]
			}
		}
		taken := map[string]bool{}
		for _, c := range chosen {
			taken[c.key()] = true
		}
		// The first turn goes to an operator drawn with the seed: with more operators
		// than the share, the ones last in alphabetical order would never be tried.
		first := 0
		if len(ops) > 0 {
			first = rng.IntN(len(ops))
		}
		for turn := first; st.Accepted < st.Share; turn++ {
			// next operator with candidates left
			var op string
			for k := 0; k < len(ops); k++ {
				o := ops[(turn+k)%len(ops)]
				if len(byOp[o]) > 0 {
					op = o
					break
				}
			}
			if op == "" {
				st.Shortfall = fmt.Sprintf("only %d of %d reached: no candidates left (%d attempts)", st.Accepted, st.Share, st.Attempts)
				break
			}
			if st.Attempts >= st.Share*maxAttemptsPerShare {
				st.Shortfall = fmt.Sprintf("only %d of %d reached: stopped after %d attempts", st.Accepted, st.Share, st.Attempts)
				break
			}
			c := byOp[op][0]
			byOp[op] = byOp[op][1:]
			if taken[c.key()] {
				continue
			}
			st.Attempts++
			if reason := accept(c); reason != "" {
				st.Rejected[reason]++
				continue
			}
			taken[c.key()] = true
			st.Accepted++
			st.Accepts[op]++
			chosen = append(chosen, c)
		}
		stats = append(stats, st)
	}
	return chosen, stats
}

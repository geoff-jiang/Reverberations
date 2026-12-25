package analyze

import (
	"go/ast"
	"go/scanner"
	"go/token"
	"slices"
	"strconv"
	"strings"

	"github.com/geoff-jiang/Reverberations/internal/plan"
	"github.com/geoff-jiang/Reverberations/internal/trace"
)

// declItem is one constant, variable, type, struct field or interface method.
// text is its token stream (comments and layout left out, struct tags, values
// and directives kept), so equal text means an unchanged declaration.
type declItem struct {
	kind, name, key, text string
	parent                string // the type that declares a field or method
	line                  int    // where the name is written
	start, end            int    // lines of the whole spec or field
}

// declItems lists the declarations of f. A constant that repeats the previous
// spec (implicit repetition) carries that spec's tokens, plus its index in the
// group when they use iota, so inserting a line changes the constants after it.
// The fields of a struct are compared one by one, so they are not part of the
// type's own text; their order is, through fieldOrder.
func declItems(fset *token.FileSet, src []byte, f *ast.File) (items []declItem, fieldOrder map[string][]string) {
	fieldOrder = map[string][]string{}
	line := func(p token.Pos) int { return fset.PositionFor(p, false).Line }
	toks := func(nodes ...ast.Node) string {
		var sb strings.Builder
		for _, n := range nodes {
			a, b := fset.PositionFor(n.Pos(), false).Offset, fset.PositionFor(n.End(), false).Offset
			var s scanner.Scanner
			fs := token.NewFileSet()
			s.Init(fs.AddFile("", fs.Base(), b-a), src[a:b], nil, 0)
			for {
				_, t, lit := s.Scan()
				if t == token.EOF {
					break
				}
				sb.WriteString(t.String() + lit + " ")
			}
			sb.WriteString("| ")
		}
		return sb.String()
	}
	dirs := func(groups ...*ast.CommentGroup) string {
		var sb strings.Builder
		for _, g := range groups {
			if g != nil {
				for _, c := range g.List {
					if directive(c.Text) {
						sb.WriteString(c.Text + "\n")
					}
				}
			}
		}
		return sb.String()
	}
	blanks := 0
	add := func(kind, name, text, parent string, id *ast.Ident, from, to token.Pos) {
		key := kind + " " + name
		if name == "_" {
			blanks++
			key += strconv.Itoa(blanks)
		}
		items = append(items, declItem{kind: kind, name: name, key: key, text: text, parent: parent, line: line(id.Pos()), start: line(from), end: line(to)})
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok == token.IMPORT {
			continue
		}
		var prev *ast.ValueSpec
		for i, sp := range g.Specs {
			switch sp := sp.(type) {
			case *ast.ValueSpec:
				eff, kind := sp, "var"
				if g.Tok == token.CONST {
					kind = "const"
					if len(sp.Values) == 0 && prev != nil {
						eff = prev
					} else {
						prev = sp
					}
				}
				var parts []ast.Node
				if eff.Type != nil {
					parts = append(parts, eff.Type)
				}
				doc := dirs(sp.Doc)
				if !g.Lparen.IsValid() {
					doc += dirs(g.Doc)
				}
				iota := false
				for _, v := range eff.Values {
					ast.Inspect(v, func(n ast.Node) bool {
						if id, ok := n.(*ast.Ident); ok && id.Name == "iota" {
							iota = true
						}
						return true
					})
				}
				for k, n := range sp.Names {
					values := eff.Values
					if len(values) == len(sp.Names) {
						values = values[k : k+1]
					}
					nodes := parts
					for _, v := range values {
						nodes = append(nodes, v)
					}
					text := doc + toks(nodes...)
					if iota {
						text += "#" + strconv.Itoa(i)
					}
					// A blank constant takes up an iota but declares nothing; a blank
					// variable with a type is a compile-time check such as var _ I = T{}.
					if n.Name == "_" && (kind == "const" || sp.Type != nil) {
						continue
					}
					add(kind, n.Name, text, "", n, sp.Pos(), sp.End())
				}
			case *ast.TypeSpec:
				if sp.Name.Name == "_" {
					continue
				}
				text := dirs(sp.Doc)
				if !g.Lparen.IsValid() {
					text += dirs(g.Doc)
				}
				if sp.Assign.IsValid() {
					text += "= "
				}
				if sp.TypeParams != nil {
					text += toks(sp.TypeParams)
				}
				name := sp.Name.Name
				switch t := sp.Type.(type) {
				case *ast.StructType:
					text += "struct"
					for _, fl := range t.Fields.List {
						ftext := toks(fl.Type)
						if fl.Tag != nil {
							ftext += toks(fl.Tag)
						}
						names := fl.Names
						if len(names) == 0 {
							if e := trace.EmbeddedIdent(fl.Type); e != nil {
								names = []*ast.Ident{e}
							}
						}
						for _, id := range names {
							add("field", name+"."+id.Name, ftext, name, id, fl.Pos(), fl.End())
							fieldOrder[name] = append(fieldOrder[name], id.Name)
						}
					}
				case *ast.InterfaceType:
					text += "interface"
					var embedded []string
					for _, fl := range t.Methods.List {
						if len(fl.Names) == 0 {
							embedded = append(embedded, toks(fl.Type))
							continue
						}
						for _, id := range fl.Names {
							add("method", name+"."+id.Name, toks(fl.Type), name, id, fl.Pos(), fl.End())
						}
					}
					slices.Sort(embedded)
					text += strings.Join(embedded, "")
				default:
					text += toks(sp.Type)
				}
				add("type", name, text, "", sp.Name, sp.Pos(), sp.End())
			}
		}
	}
	return items, fieldOrder
}

// declarations names the declarations of head that differ from base (all that
// overlap a hunk when there is no base version) and lists the ones base had and
// head lacks as removal candidates.
func (m *mapper) declarations(f changedFile, rel string, base, head *parsed, hunks []hunk) {
	pkg := m.pkgPath(rel, head.pkgName)
	old := map[string]declItem{}
	if base != nil {
		for _, it := range base.decls {
			old[it.key] = it
		}
	}
	now := map[string]bool{}
	changed := func(it declItem) bool {
		if base == nil {
			for _, h := range hunks {
				if h.newCount > 0 && it.start <= h.newStart+h.newCount-1 && h.newStart <= it.end {
					return true
				}
			}
			return false
		}
		o, ok := old[it.key]
		return !ok || o.text != it.text
	}
	for _, it := range head.decls {
		now[it.key] = true
		if changed(it) {
			m.plan.ChangedDeclarations = append(m.plan.ChangedDeclarations, plan.Declaration{Kind: it.kind, Package: pkg, Name: it.name, File: f.path, Line: it.line})
		}
	}
	if base == nil {
		return
	}
	for _, it := range base.decls {
		if now[it.key] || it.parent != "" && !hasType(head.decls, it.parent) {
			continue // a removed type already says its fields and methods are gone
		}
		m.removedDecls = append(m.removedDecls, removedDecl{pkg, it, f.path, strings.HasSuffix(rel, "_test.go")})
	}
	// Reordering fields changes the layout without changing any one field.
	for typ, order := range head.fieldOrder {
		var common, before []string
		for _, n := range base.fieldOrder[typ] {
			if slices.Contains(order, n) {
				before = append(before, n)
			}
		}
		for _, n := range order {
			if slices.Contains(base.fieldOrder[typ], n) {
				common = append(common, n)
			}
		}
		if !slices.Equal(common, before) {
			for _, it := range head.decls {
				if it.kind == "type" && it.name == typ {
					m.plan.ChangedDeclarations = append(m.plan.ChangedDeclarations, plan.Declaration{Kind: "type", Package: pkg, Name: typ, File: f.path, Line: it.line})
				}
			}
		}
	}
}

func hasType(items []declItem, name string) bool {
	for _, it := range items {
		if it.kind == "type" && it.name == name {
			return true
		}
	}
	return false
}

package analyze

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/geoff-jiang/Reverberations/internal/plan"
)

type funcKey struct{ pkg, recv, name string }

// span is the line range of a top-level declaration (doc comment included).
// fn is nil for anything that is not a function or method.
type span struct {
	start, end, declLine int
	fn                   *funcKey
	benign               bool // package clause or plain import: cannot change behaviour alone
}

type parsed struct {
	lines []string
	spans []span
}

func (m *mapper) parse(src []byte, rel string) (*parsed, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	pkg := m.pkgPath(rel, f.Name.Name)
	line := func(p token.Pos) int { return fset.Position(p).Line }
	ps := &parsed{lines: strings.Split(string(src), "\n")}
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
			ps.spans = append(ps.spans, span{start: line(start), end: line(d.End()), benign: plainImport(d)})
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
		if n < 1 || strings.TrimSpace(ps.lines[n-1]) == "" {
			continue
		}
		inFunc, inOther, benign := false, false, false
		for _, s := range ps.spans {
			if s.start <= n && n <= s.end {
				if s.benign {
					benign = true
				} else if s.fn == nil {
					inOther = true
				} else {
					inFunc = true
					fns = append(fns, s)
				}
			}
		}
		if benign && !inFunc && !inOther {
			continue
		}
		if (!inFunc || inOther) && outside == 0 {
			outside = n
		}
	}
	return fns, outside
}

func (m *mapper) goFile(f changedFile, rel string) {
	src, err := os.ReadFile(filepath.Join(m.root, filepath.FromSlash(f.path)))
	if err != nil {
		m.gap(f.path, 0, "cannot read file: "+err.Error())
		return
	}
	head, err := m.parse(src, rel)
	if err != nil {
		m.gap(f.path, 0, "cannot parse the working-tree version: "+err.Error())
		return
	}
	var hunks []hunk
	if f.untracked || f.status == 'A' {
		hunks = []hunk{{newStart: 1, newCount: len(head.lines)}}
	} else if hunks, err = m.g.hunks(f.path); err != nil {
		m.gap(f.path, 0, "cannot diff: "+err.Error())
		return
	}
	var base *parsed
	for _, h := range hunks {
		touched := map[funcKey]bool{}
		headOutside := 0
		if h.newCount > 0 {
			fns, outside := head.scan(h.newStart, h.newStart+h.newCount-1)
			for _, s := range fns {
				touched[*s.fn] = true
				if s.fn.name == "init" && s.fn.recv == "" {
					m.gap(f.path, s.declLine, "init function changed; it cannot be mapped to a single function")
					continue
				}
				m.plan.ChangedFunctions = append(m.plan.ChangedFunctions, plan.Function{
					Package: s.fn.pkg, Receiver: s.fn.recv, Name: s.fn.name, File: f.path, Line: s.declLine})
			}
			if headOutside = outside; outside > 0 {
				m.gap(f.path, outside, "change outside any function (constant, variable, type, import, comment or package clause)")
			}
		}
		if h.oldCount == 0 || f.untracked || f.status == 'A' {
			continue
		}
		if base == nil {
			blob, err := m.g.headBlob(f.path)
			if err == nil {
				base, err = m.parse(blob, rel)
			}
			if err != nil {
				m.gap(f.path, 0, "cannot parse the HEAD version: "+err.Error())
				base = &parsed{}
				continue
			}
		}
		fns, outside := base.scan(h.oldStart, h.oldStart+h.oldCount-1)
		where := "HEAD version lines " + itoa(h.oldStart) + "-" + itoa(h.oldStart+h.oldCount-1)
		if h.newCount == 0 {
			if len(fns) > 0 || outside > 0 {
				m.gap(f.path, 0, "lines removed ("+where+")")
			}
			continue
		}
		for _, s := range fns {
			if !touched[*s.fn] {
				m.gap(f.path, 0, "function "+s.fn.name+" removed or renamed ("+where+")")
			}
		}
		if outside > 0 && headOutside == 0 {
			m.gap(f.path, 0, "code outside functions was replaced ("+where+")")
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

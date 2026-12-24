package analyze

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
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
	benign               bool // package clause or plain import: goFile compares these separately
	decl                 bool // constant, variable or type declaration: declItems compares these
}

type parsed struct {
	lines   []string
	spans   []span
	pkgName string
	imports map[string]string // local name -> import path, blank and dot imports excluded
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
	ps := &parsed{lines: strings.Split(string(src), "\n"), pkgName: f.Name.Name, imports: map[string]string{}}
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		name := importName(p)
		if im.Name != nil {
			name = im.Name.Name
		}
		if name == "_" || name == "." {
			continue // these lines are never benign, so scan reports them
		}
		ps.imports[name] = p
	}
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

func (m *mapper) goFile(f changedFile, rel string) {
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
			m.header(f.path, base, head)
		}
	}
	for _, h := range hunks {
		touched := map[funcKey]bool{}
		headOutside := 0
		if h.newCount > 0 {
			fns, outside := head.scan(h.newStart, h.newStart+h.newCount-1)
			for _, s := range fns {
				touched[*s.fn] = true
				if s.fn.name == "init" && s.fn.recv == "" {
					m.mark(path.Dir(rel), "has a changed init function", strings.HasSuffix(rel, "_test.go"))
					continue
				}
				if s.fn.name == "TestMain" && s.fn.recv == "" && strings.HasSuffix(rel, "_test.go") {
					m.mark(path.Dir(rel), "has a changed TestMain", true)
				}
				m.plan.ChangedFunctions = append(m.plan.ChangedFunctions, plan.Function{
					Package: s.fn.pkg, Receiver: s.fn.recv, Name: s.fn.name, File: f.path, Line: s.declLine})
			}
			if headOutside = outside; outside > 0 {
				m.gap(f.path, outside, "change outside any function (import, directive, comment or package clause)")
			}
		}
		if h.oldCount == 0 || base == nil {
			continue
		}
		fns, outside := base.scan(h.oldStart, h.oldStart+h.oldCount-1)
		where := "base version lines " + itoa(h.oldStart) + "-" + itoa(h.oldStart+h.oldCount-1)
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
	m.declarations(f, rel, base, head, hunks)
}

// header reports package clause and import changes that alter the meaning of
// code whose own lines did not change.
func (m *mapper) header(file string, base, head *parsed) {
	if base.pkgName != head.pkgName {
		m.gap(file, 0, "package renamed from "+base.pkgName+" to "+head.pkgName)
	}
	for name, p := range head.imports {
		if old, ok := base.imports[name]; ok && old != p {
			m.gap(file, 0, "import "+name+" now refers to "+p+" instead of "+old)
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

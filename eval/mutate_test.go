package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const sample = `package p

import "errors"

const Rate = 3

var ErrBad = errors.New("bad")

type Level int

type Item struct {
	Name  string ` + "`json:\"name\"`" + `
	Count int
	Price int
}

type Store interface {
	Get(string) (int, error)
	Put(string, int) error
}

var table = []string{
	"a",
	"b",
}

// Total adds up.
func Total(xs []int) (int, error) {
	n := 0
	for _, x := range xs {
		if x > Rate {
			n += x
		}
	}
	if n == 0 {
		return 0, ErrBad
	}
	return n, nil
}

func kind(v any) string {
	switch v.(type) {
	case int:
		return "int"
	case string:
		return "string"
	}
	return ""
}

func helper() {
	println("x")
}
`

func TestEnumerateEverythingParses(t *testing.T) {
	cands, err := EnumerateSource("p.go", []byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	ops := map[string]int{}
	for _, c := range cands {
		ops[c.Category+"/"+c.Operator]++
		out := c.Apply([]byte(sample))
		if _, err := parser.ParseFile(token.NewFileSet(), "p.go", out, 0); err != nil {
			t.Errorf("%s %s line %d does not parse: %v\n%s", c.Category, c.Operator, c.Line, err, out)
		}
		if string(out) == sample {
			t.Errorf("%s %s line %d changes nothing", c.Category, c.Operator, c.Line)
		}
	}
	for _, op := range []string{
		"function/panic-body", "function/negate-condition", "function/change-operator", "function/change-literal",
		"function/zero-return", "function/drop-assignment",
		"constant/const-literal", "constant/var-literal",
		"type/type-definition", "type/struct-tag", "type/field-type", "type/field-order", "type/interface-method",
		"deletion/delete-statement", "deletion/delete-case", "deletion/delete-element", "deletion/delete-function",
	} {
		if ops[op] == 0 {
			t.Errorf("no %s candidate; have %v", op, ops)
		}
	}
}

func TestEditsHaveTheExpectedText(t *testing.T) {
	cands, _ := EnumerateSource("p.go", []byte(sample))
	find := func(op, desc string) Candidate {
		for _, c := range cands {
			if c.Operator == op && strings.Contains(c.Desc, desc) {
				return c
			}
		}
		t.Fatalf("no %s candidate containing %q", op, desc)
		return Candidate{}
	}
	diff := func(c Candidate) (removed, added []string) {
		a, b := strings.Split(sample, "\n"), strings.Split(string(c.Apply([]byte(sample))), "\n")
		seen := map[string]int{}
		for _, l := range a {
			seen[l]++
		}
		for _, l := range b {
			if seen[l] > 0 {
				seen[l]--
			} else {
				added = append(added, l)
			}
		}
		for l, n := range seen {
			if n > 0 {
				removed = append(removed, l)
			}
		}
		return
	}
	for _, tc := range []struct {
		op, desc     string
		removed, add []string
	}{
		{"change-operator", "> becomes >=", []string{"\t\tif x > Rate {"}, []string{"\t\tif x >= Rate {"}},
		{"negate-condition", "if condition", nil, nil}, // checked below
		{"zero-return", "return n, nil", []string{"\treturn n, nil"}, []string{"\treturn 0, nil"}},
		{"const-literal", "const Rate", []string{"const Rate = 3"}, []string{"const Rate = 4"}},
		{"var-literal", "var ErrBad", []string{`var ErrBad = errors.New("bad")`}, []string{`var ErrBad = errors.New("badx")`}},
		{"type-definition", "type Level", []string{"type Level int"}, []string{"type Level int64"}},
		{"field-type", "Item.Count", []string{"\tCount int"}, []string{"\tCount int64"}},
		{"struct-tag", "Item.Name", []string{"\tName  string `json:\"name\"`"}, []string{"\tName  string `json:\"name_x\"`"}},
		{"interface-method", "Store.Put", []string{"\tPut(string, int) error"}, nil},
		{"delete-statement", "call statement", []string{"\tprintln(\"x\")"}, nil},
		{"delete-case", "case string", []string{"\tcase string:", "\t\treturn \"string\""}, nil},
		{"delete-element", `\"b\"`, []string{"\t\"b\","}, nil},
		{"delete-function", "helper is deleted", []string{"func helper() {", "\tprintln(\"x\")", "}"}, nil},
	} {
		c := find(tc.op, tc.desc)
		if tc.op == "negate-condition" {
			if !strings.Contains(string(c.Apply([]byte(sample))), "!(") {
				t.Errorf("negate-condition did not negate")
			}
			continue
		}
		rem, add := diff(c)
		if !sameSet(rem, tc.removed) || !sameSet(add, tc.add) {
			t.Errorf("%s %q: removed %q added %q, want removed %q added %q", tc.op, tc.desc, rem, add, tc.removed, tc.add)
		}
	}
	// the swapped fields: Count and Price change places
	c := find("field-order", "Item.Count and Price")
	if out := string(c.Apply([]byte(sample))); !strings.Contains(out, "\tPrice int\n\tCount int\n") {
		t.Errorf("field-order:\n%s", out)
	}
	// the doc comment of a deleted function goes with it
	c = find("delete-function", "Total is deleted")
	if out := string(c.Apply([]byte(sample))); strings.Contains(out, "// Total adds up.") || strings.Contains(out, "func Total") {
		t.Errorf("delete-function left the doc comment or the function:\n%s", out)
	}
}

func sameSet(a, b []string) bool {
	m := map[string]int{}
	for _, s := range a {
		m[s]++
	}
	for _, s := range b {
		m[s]--
	}
	for _, n := range m {
		if n != 0 {
			return false
		}
	}
	return true
}

func TestSharesAddUp(t *testing.T) {
	if got := Shares(30); !reflect.DeepEqual(got, map[string]int{CatFunction: 8, CatConst: 8, CatType: 7, CatDeletion: 7}) {
		t.Errorf("Shares(30) = %v", got)
	}
	if got := Shares(3); got[CatFunction] != 1 || got[CatConst] != 1 || got[CatType] != 1 || got[CatDeletion] != 0 {
		t.Errorf("Shares(3) = %v", got)
	}
}

// fake candidates: 10 functions, 2 constants, 3 types (one rejected), 0 deletions
func fakeCands() []Candidate {
	var cs []Candidate
	add := func(cat, op string, n int) {
		for i := 0; i < n; i++ {
			cs = append(cs, Candidate{Category: cat, Operator: op, Line: len(cs) + 1, Edit: Edit{File: "f.go", Start: i}})
		}
	}
	add(CatFunction, "a", 5)
	add(CatFunction, "b", 5)
	add(CatConst, "c", 2)
	add(CatType, "t", 3)
	return cs
}

func TestSampleIsDeterministicStratifiedAndHonest(t *testing.T) {
	rejectOne := func(c Candidate) string {
		if c.Line == 13 { // the first type
			return "does not compile"
		}
		return ""
	}
	a, sa := Sample(fakeCands(), 8, 7, rejectOne)
	b, sb := Sample(fakeCands(), 8, 7, rejectOne)
	if !reflect.DeepEqual(a, b) || !reflect.DeepEqual(sa, sb) {
		t.Fatal("the same seed gave different samples")
	}
	if c, _ := Sample(fakeCands(), 8, 8, rejectOne); reflect.DeepEqual(a, c) {
		t.Error("another seed gave the same sample")
	}
	byCat := map[string]CategoryStats{}
	for _, s := range sa {
		byCat[s.Category] = s
	}
	// 8 breakages: 2 per category. Functions and constants reach their share; the
	// deletion category has no candidate and says so instead of borrowing others.
	if byCat[CatFunction].Accepted != 2 || byCat[CatConst].Accepted != 2 || byCat[CatType].Accepted != 2 {
		t.Errorf("accepted = %+v", sa)
	}
	if byCat[CatDeletion].Accepted != 0 || byCat[CatDeletion].Shortfall == "" {
		t.Errorf("deletion = %+v, want a shortfall", byCat[CatDeletion])
	}
	if len(a) != 6 {
		t.Errorf("sampled %d breakages, want 6 (no substitution)", len(a))
	}
	// operators take turns: the two function breakages use both operators
	if byCat[CatFunction].Accepts["a"] != 1 || byCat[CatFunction].Accepts["b"] != 1 {
		t.Errorf("operators did not alternate: %v", byCat[CatFunction].Accepts)
	}
	// attempts and rejections add up
	for _, s := range sa {
		rej := 0
		for _, n := range s.Rejected {
			rej += n
		}
		if s.Attempts != s.Accepted+rej {
			t.Errorf("%s: attempts %d != accepted %d + rejected %d", s.Category, s.Attempts, s.Accepted, rej)
		}
	}
	// two breakages never share a line
	seen := map[string]bool{}
	for _, c := range a {
		if seen[c.key()] {
			t.Errorf("two breakages at %s", c.key())
		}
		seen[c.key()] = true
	}
	_ = fmt.Sprint
}

func TestSourceFilesSkipsTestsConstraintsAndOtherModules(t *testing.T) {
	dir := t.TempDir()
	write := func(p, s string) {
		t.Helper()
		if err := writeFile(dir, p, s); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module m\n")
	write("a.go", "package m\n")
	write("a_test.go", "package m\n")
	write("b_linux.go", "package m\n")
	write("c.go", "//go:build ignore\n\npackage m\n")
	write("sub/d.go", "package sub\n")
	write("_examples/e.go", "package e\n")
	write("testdata/f.go", "package f\n")
	write("other/go.mod", "module o\n")
	write("other/g.go", "package o\n")
	got, err := SourceFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.go", "sub/d.go"}; !reflect.DeepEqual(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
}

func writeFile(dir, p, s string) error {
	full := filepath.Join(dir, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, []byte(s), 0o644)
}

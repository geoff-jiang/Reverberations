package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

type impPlan struct {
	Functions []struct{ Name string } `json:"changed_functions"`
	Decls     []struct{ Kind, Name string }
	Gaps      []struct{ Reason string }
	Targeted  struct{ Tests []struct{ Name string } }
}

func (p impPlan) String() string {
	var s []string
	for _, f := range p.Functions {
		s = append(s, "func "+f.Name)
	}
	for _, d := range p.Decls {
		s = append(s, d.Kind+" "+d.Name)
	}
	for _, t := range p.Targeted.Tests {
		s = append(s, "test "+t.Name)
	}
	for _, g := range p.Gaps {
		s = append(s, "gap: "+g.Reason)
	}
	return strings.Join(s, "; ")
}

func impRun(t *testing.T, r *testrepo.Repo) (impPlan, testrepo.Result) {
	t.Helper()
	res := r.Run("plan", "--json")
	var raw struct {
		Decls []struct{ Kind, Name string } `json:"changed_declarations"`
	}
	var p impPlan
	if err := json.Unmarshal([]byte(res.Stdout), &p); err != nil || json.Unmarshal([]byte(res.Stdout), &raw) != nil {
		t.Fatalf("bad JSON: %v\n%s\n%s", err, res.Stdout, res.Stderr)
	}
	p.Decls = raw.Decls
	return p, res
}

// Two packages in different directories that both declare package rate. A.go
// swaps the import; its lines that use rate.Rate() do not change.
func swapRepo(t *testing.T, oldDir, newDir, oldImport, newImport, body string) *testrepo.Repo {
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write(oldDir+"/rate.go", "package rate\n\nfunc Rate() int { return 1 }\n\ntype Config struct{}\n")
	r.Write(newDir+"/rate.go", "package rate\n\nfunc Rate() int { return 2 }\n\ntype Config struct{ X int }\n")
	src := func(imp string) string { return "package a\n\nimport " + imp + "\n\n" + body }
	r.Write("a/a.go", src(oldImport))
	r.Write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F() != 1 {\n\t\tt.Fatal()\n\t}\n}\n")
	r.Commit("init")
	r.Write("a/a.go", src(newImport))
	return r
}

const impFunc = "func F() int { return rate.Rate() }\n\nfunc G() int { return 7 }\n"

func TestImportSwapWhereDirectoryAndPackageNameDiffer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ oldDir, newDir, oldImp, newImp string }{
		"directory differs from package name": {"old", "new", `"example.com/shop/old"`, `"example.com/shop/new"`},
		"version-like directory":              {"rate.v1", "other/rate", `"example.com/shop/rate.v1"`, `"example.com/shop/other/rate"`},
		"same name, other path":               {"x/rate", "y/rate", `"example.com/shop/x/rate"`, `"example.com/shop/y/rate"`},
		"explicit name kept":                  {"old", "new", `rate "example.com/shop/old"`, `rate "example.com/shop/new"`},
		"name added to the new import":        {"old", "new", `"example.com/shop/old"`, `rate "example.com/shop/new"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, res := impRun(t, swapRepo(t, c.oldDir, c.newDir, c.oldImp, c.newImp, impFunc))
			if p.String() != "func F; test TestF" || res.Code != 0 {
				t.Fatalf("exit %d: %s", res.Code, p)
			}
		})
	}
}

func TestImportSwapReachesUnchangedDeclarations(t *testing.T) {
	t.Parallel()
	body := "var V = rate.Rate()\n\ntype T struct {\n\tC rate.Config\n\tN int\n}\n\nconst K = 3\n\nfunc F() int { return V }\n"
	p, res := impRun(t, swapRepo(t, "old", "new", `"example.com/shop/old"`, `"example.com/shop/new"`, body))
	if p.String() != "field T.C; var V; test TestF" || res.Code != 0 {
		t.Fatalf("exit %d: %s", res.Code, p) // F refers to V, so TestF is traced from the declaration
	}
}

func TestImportSwapIsKeyedByThePackageNotItsPathSuffix(t *testing.T) {
	t.Parallel()
	// gopkg.in/yaml.v3 style: the last path element is not the package name.
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("yaml.v3/y.go", "package yaml\n\nfunc Rate() int { return 1 }\n")
	r.Write("other/yaml/y.go", "package yaml\n\nfunc Rate() int { return 2 }\n")
	r.Write("a/a.go", "package a\n\nimport \"example.com/shop/yaml.v3\"\n\nfunc F() int { return yaml.Rate() }\n")
	r.Write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { F() }\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nimport \"example.com/shop/other/yaml\"\n\nfunc F() int { return yaml.Rate() }\n")
	p, res := impRun(t, r)
	if p.String() != "func F; test TestF" || res.Code != 0 {
		t.Fatalf("exit %d: %s", res.Code, p)
	}
}

func TestDotAndBlankImportSwapsAreNeverSilent(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ imp, body string }{
		"dot":   {`. "example.com/shop/%s"`, "func F() int { return Rate() }\n"},
		"blank": {`_ "example.com/shop/%s"`, "func F() int { return 1 }\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			imp := func(dir string) string { return strings.Replace(c.imp, "%s", dir, 1) }
			p, res := impRun(t, swapRepo(t, "old", "new", imp("old"), imp("new"), c.body))
			if res.Code != 3 || len(p.Gaps) == 0 {
				t.Fatalf("exit %d: %s", res.Code, p)
			}
		})
	}
}

// An import that is added or removed together with the code that uses it is
// an ordinary edit: no gap, and nothing but that code is changed.
func TestOrdinaryImportEditsStayPrecise(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n)\n\nfunc F() string { return strings.ToUpper(\"x\") }\n\nfunc G() string { return fmt.Sprint(1) }\n\nvar V = fmt.Sprint(2)\n")
	r.Write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { F(); G() }\n")
	r.Commit("init")
	// F stops using strings and starts using sort; both imports change with it.
	r.Write("a/a.go", "package a\n\nimport (\n\t\"fmt\"\n\t\"sort\"\n)\n\nfunc F() string { s := []string{\"b\"}; sort.Strings(s); return s[0] }\n\nfunc G() string { return fmt.Sprint(1) }\n\nvar V = fmt.Sprint(2)\n")
	p, res := impRun(t, r)
	if p.String() != "func F; test TestF" || res.Code != 0 {
		t.Fatalf("exit %d: %s", res.Code, p)
	}
}

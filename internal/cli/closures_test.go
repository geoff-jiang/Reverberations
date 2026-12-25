package cli_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

// closureRepo: package a has F (changed), package b stores a literal that calls
// it in a package-level declaration, and b's test calls the stored function.
func closureRepo(t *testing.T, bSrc, testBody string) *testrepo.Repo {
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nfunc F() int { return 1 }\n")
	r.Write("b/b.go", bSrc)
	r.Write("b/b_test.go", "package b\n\nimport \"testing\"\n\nfunc TestHook(t *testing.T) {\n\t"+testBody+"\n}\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nfunc F() int { return 2 }\n")
	return r
}

func pathOf(frames []delFrame) string {
	var s []string
	for _, f := range frames {
		s = append(s, f.Name)
	}
	return strings.Join(s, ">")
}

// checkFrames: every frame is understandable: a name from the source, a file and a line.
func checkFrames(t *testing.T, frames []delFrame) {
	t.Helper()
	for _, f := range frames {
		if strings.ContainsAny(f.Name, "$#") || f.File == "" || f.Line == 0 {
			t.Errorf("frame %+v is not understandable", f)
		}
	}
}

func TestFunctionLiteralInPackageLevelDeclarationIsFollowed(t *testing.T) {
	t.Parallel()
	const imp = "package b\n\nimport \"example.com/shop/a\"\n\n"
	for name, c := range map[string]struct {
		src, call, frame string
		line             int // the line of the literal that reaches F
	}{
		"variable":     {imp + "var Hook = func() int { return a.F() }\n", "Hook()", "Hook", 5},
		"map of funcs": {imp + "var Commands = map[string]func() int{\n\t\"other\": func() int { return 7 },\n\t\"run\":   func() int { return a.F() },\n}\n", `Commands["run"]()`, "Commands", 7},
		"slice":        {imp + "var Steps = []func() int{\n\tfunc() int { return a.F() },\n}\n", "Steps[0]()", "Steps", 6},
		"struct field": {imp + "var Cmd = struct{ Run func() int }{\n\tRun: func() int { return a.F() },\n}\n", "Cmd.Run()", "Cmd", 6},
		"nested":       {imp + "var Hook = func() int {\n\tf := func() int { return a.F() }\n\treturn f()\n}\n", "Hook()", "Hook", 5},
		"generic":      {imp + "func Apply[T any](f func() T) T { return f() }\n\nvar Hook = func() int { return Apply(func() int { return a.F() }) }\n", "Hook()", "Hook", 7},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, res := delOf(t, closureRepo(t, c.src, c.call))
			if len(p.Targeted.Tests) != 1 || p.Targeted.Tests[0].Name != "TestHook" {
				t.Fatalf("TestHook not targeted (exit %d): %+v\n%s", res.Code, p.Targeted, res.Stdout)
			}
			path := p.Targeted.Tests[0].Path
			checkFrames(t, path)
			if path[0].Name != "TestHook" || path[len(path)-1].Name != "F" {
				t.Fatalf("path %s", pathOf(path))
			}
			found := false
			for _, f := range path[1 : len(path)-1] {
				found = found || f.Name == c.frame && f.File == "b/b.go" && f.Line == c.line
			}
			if !found {
				t.Fatalf("no frame %s at b/b.go:%d in %+v", c.frame, c.line, path)
			}
		})
	}
}

// A literal reached only from a package-level declaration also shows in the
// text plan with its file and line.
func TestFunctionLiteralFrameIsReadableInText(t *testing.T) {
	t.Parallel()
	r := closureRepo(t, "package b\n\nimport \"example.com/shop/a\"\n\nvar Hook = func() int { return a.F() }\n", "Hook()")
	out := r.Run("plan").Stdout
	for _, want := range []string{"example.com/shop/b.TestHook  b/b_test.go:5", "-> example.com/shop/b.Hook  b/b.go:5", "-> example.com/shop/a.F  a/a.go:3"} {
		if !strings.Contains(out, want) {
			t.Fatalf("text lacks %q:\n%s", want, out)
		}
	}
	if regexp.MustCompile(`\w\$\d`).MatchString(out) { // init$1; the anchored -run pattern ends in $)
		t.Fatalf("compiler-made name in:\n%s", out)
	}
}

// The base version is traced the same way. The removed function was called
// from a literal that b keeps (so b no longer compiles at head): only the base
// version knows the path from the test to it.
func TestFunctionLiteralInPackageLevelDeclarationIsFollowedInTheBaseVersion(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("a/a.go", "package a\n\nfunc F() int { return 1 }\n\nfunc G() int { return 2 }\n")
	r.Write("b/b.go", "package b\n\nimport \"example.com/shop/a\"\n\nvar Hook = func() int { return a.F() }\n")
	r.Write("b/b_test.go", "package b\n\nimport \"testing\"\n\nfunc TestHook(t *testing.T) { Hook() }\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nfunc G() int { return 2 }\n")
	p, res := delOf(t, r)
	if len(p.Targeted.Tests) != 1 || p.Targeted.Tests[0].Name != "TestHook" {
		t.Fatalf("TestHook not targeted (exit %d): %+v\n%+v", res.Code, p.Targeted, p.Gaps)
	}
	path := p.Targeted.Tests[0].Path
	checkFrames(t, path)
	if pathOf(path) != "TestHook>Hook>F" || path[1].File != "b/b.go" || path[1].Line != 5 {
		t.Fatalf("path %s: %+v", pathOf(path), path)
	}
	for _, f := range path {
		if !f.Base {
			t.Errorf("frame %+v is not marked as base version", f)
		}
	}
}

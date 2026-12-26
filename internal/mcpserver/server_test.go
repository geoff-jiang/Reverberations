package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/geoff-jiang/Reverberations/internal/analyze"
	"github.com/geoff-jiang/Reverberations/internal/plan"
	"github.com/geoff-jiang/Reverberations/internal/sandbox"
	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

func TestMain(m *testing.M) {
	os.Setenv("REVERBERATIONS_CACHE", "off") // not the plans of whoever runs the tests
	os.Exit(m.Run())
}

// connect starts a server for dir in this process and returns a client of it.
func connect(t *testing.T, dir string) *mcp.ClientSession {
	t.Helper()
	ctx := t.Context()
	here, there := mcp.NewInMemoryTransports()
	if _, err := newServer(dir, sandbox.Choice{}).Connect(ctx, there, nil); err != nil {
		t.Fatal(err)
	}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, here, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// call calls a tool, decodes its result into out, and returns the error text
// when the tool failed.
func call(t *testing.T, c *mcp.ClientSession, tool string, args map[string]any, out any) string {
	t.Helper()
	res, err := c.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Errorf("%s: %v", tool, err)
		return err.Error()
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if res.IsError {
		return text
	}
	if err := json.Unmarshal([]byte(text), out); err != nil {
		t.Errorf("%s: %v\n%s", tool, err, text)
	}
	return ""
}

// module is a small module at one Go version whose change reaches one test.
func module(t *testing.T, name, goVersion string) *testrepo.Repo {
	t.Helper()
	r := testrepo.New(t)
	r.Write("go.mod", "module example.com/"+name+"\n\ngo "+goVersion+"\n")
	r.Write("a/a.go", "package a\n\nfunc A() int { return 1 }\n")
	r.Write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc Test"+name+"(t *testing.T) { A() }\n")
	r.Commit("init")
	r.Write("a/a.go", "package a\n\nfunc A() int { return 2 }\n")
	return r
}

// Loading a module changes this process's environment for a while; requests
// that arrive together must not see each other's.
func TestRequestsSentTogether(t *testing.T) {
	c := connect(t, t.TempDir())
	before := os.Environ()
	names := []string{"One", "Two", "Three", "Four"}
	repos := make([]*testrepo.Repo, len(names))
	for i, n := range names {
		repos[i] = module(t, n, []string{"1.21", "1.25"}[i%2])
	}
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() {
			var s plan.Summary
			if msg := call(t, c, "plan_tests", map[string]any{"dir": repos[i].Dir}, &s); msg != "" {
				t.Errorf("%s: %s", n, msg)
				return
			}
			if s.Result != plan.Complete || s.Module != "example.com/"+n || len(s.Targeted.Commands) != 1 || s.Targeted.Commands[0].Command != "go test ./a -run '^(Test"+n+")$'" {
				t.Errorf("%s: %+v", n, s)
			}
		})
	}
	wg.Wait()
	after := os.Environ()
	for _, sides := range [][2][]string{{before, after}, {after, before}} {
		for _, e := range sides[0] {
			if !slices.Contains(sides[1], e) { // values may be secret
				name, _, _ := strings.Cut(e, "=")
				t.Errorf("the environment variable %s was changed", name)
			}
		}
	}
}

func TestExplain(t *testing.T) {
	fn := func(pkg, name, file string) plan.Function {
		return plan.Function{Package: pkg, Name: name, File: file, Line: 3}
	}
	path := []plan.Function{fn("m/a", "TestX", "a/a_test.go"), fn("m/a", "A", "a/a.go")}
	p := &plan.Plan{Module: "m", Compared: plan.Compared{Base: "HEAD"}, Gaps: []plan.Gap{{File: "x.csv"}}}
	for _, f := range []plan.Function{fn("m/a", "TestX", "a/a_test.go"), fn("m/b_test", "TestX", "b/b_test.go"), fn("m", "TestRoot", "m_test.go")} {
		p.Targeted.Tests = append(p.Targeted.Tests, plan.Test{Function: f, Path: path, Run: plan.Run{Command: "go test"}})
		p.Affected = append(p.Affected, plan.Affected{Function: f, IsTest: true, Path: path})
	}
	p.Affected = append(p.Affected, plan.Affected{Function: fn("m/c", "TestFar", "c/c_test.go"), IsTest: true, Path: path},
		plan.Affected{Function: fn("m/c", "Helper", "c/c.go"), Path: path})
	p.Targeted.Gone = []plan.Function{fn("m/a", "TestOld", "a/old_test.go")}
	p.Broader.Packages = []plan.BroaderPackage{{Package: "m/d", Reason: "imports it", Run: plan.Run{Command: "go test ./d"}}}

	for _, c := range []struct{ test, pkg, want string }{ // want: "package tier" of each answer, or part of the error
		{"TestX", "", "m/a targeted, m/b_test targeted"},
		{"TestX/sub/case", "m/a", "m/a targeted"},
		{"TestX", "./b", "m/b_test targeted"},
		{"TestX", "m/b_test", "m/b_test targeted"},
		{"TestRoot", ".", "m targeted"},
		{"TestRoot", "./", "m targeted"},
		{"TestOld", "", "m/a gone"},
		{"TestFar", "", "m/c not_targeted"},
		{"TestY", "./d", "m/d broader"},
		{"TestY", "", "Give the package to see whether it is one of the 1 connected by imports. The plan has 1 gap(s)"},
		{"Helper", "", "no call path from Helper"},
		{"TestX", "./nope", "no call path from TestX in ./nope"},
		{"", "", "must be the name"},
	} {
		e, err := explain(p, explainInput{Test: c.test, Package: c.pkg})
		if err != nil {
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s in %q: error %q, want %q", c.test, c.pkg, err, c.want)
			}
			continue
		}
		var got []string
		for _, x := range e.Tests {
			got = append(got, x.Package+" "+x.Tier)
			if (len(x.Path) > 0) != (x.Tier == targeted || x.Tier == notTargeted) || x.Reason == "" {
				t.Errorf("%s in %q: %+v", c.test, c.pkg, x)
			}
		}
		if strings.Join(got, ", ") != c.want {
			t.Errorf("%s in %q: %q, want %q", c.test, c.pkg, strings.Join(got, ", "), c.want)
		}
	}
}

func TestACrashedAnalysisIsAnError(t *testing.T) {
	s := &server{slot: make(chan struct{}, 1)}
	defer func(f func(string, string) (*plan.Plan, *analyze.State, bool, error)) { makePlan = f }(makePlan)
	makePlan = func(string, string) (*plan.Plan, *analyze.State, bool, error) { panic("boom") }
	r := module(t, "Crash", "1.25")
	for range 2 { // the second one shows that the slot was given back
		if _, _, err := s.planTests(t.Context(), nil, planInput{Dir: r.Dir}); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Errorf("error %v", err)
		}
	}
}

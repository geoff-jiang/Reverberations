package cli_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/geoff-jiang/Reverberations/internal/gotest"
	"github.com/geoff-jiang/Reverberations/internal/mcpserver"
	"github.com/geoff-jiang/Reverberations/internal/testrepo"
)

// readme is the example of the README: raising the discount keeps the pricing
// test green and breaks TestTotal.
func readme(t *testing.T) *testrepo.Repo {
	t.Helper()
	const price = "package pricing\n\n// Discount is the price for members.\nfunc Discount(cents int) int { return cents * 90 / 100 }\n"
	r := testrepo.New(t)
	r.Write("go.mod", goMod)
	r.Write("pricing/pricing.go", price)
	r.Write("pricing/pricing_test.go", "package pricing\n\nimport \"testing\"\n\nfunc TestDiscountIsLower(t *testing.T) {\n\tif Discount(1000) >= 1000 {\n\t\tt.Fatal(\"no discount\")\n\t}\n}\n")
	r.Write("checkout/checkout.go", "package checkout\n\nimport \"example.com/shop/pricing\"\n\nfunc Total(cents int) int { return pricing.Discount(cents) }\n")
	r.Write("checkout/checkout_test.go", "package checkout\n\nimport \"testing\"\n\nfunc TestTotal(t *testing.T) {\n\tif got := Total(1000); got != 900 {\n\t\tt.Fatalf(\"Total(1000) = %d, want 900\", got)\n\t}\n}\n")
	r.Commit("init")
	r.Write("pricing/pricing.go", strings.Replace(price, "90", "80", 1))
	return r
}

// client starts `reverberations mcp` in the repository and connects to it.
func client(t *testing.T, r *testrepo.Repo, args ...string) *mcp.ClientSession {
	t.Helper()
	return clientOf(t, r.Command(nil, append([]string{"mcp"}, args...)...))
}

func clientOf(t *testing.T, server *exec.Cmd) *mcp.ClientSession {
	t.Helper()
	c, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: server}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// ask calls a tool and returns its answer: JSON, or the message of an error.
func ask(t *testing.T, c *mcp.ClientSession, tool string, args map[string]any) (text string, failed bool) {
	t.Helper()
	res, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: the server did not answer: %v", tool, err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func TestMCPPlansAndExplains(t *testing.T) {
	t.Parallel()
	r := readme(t)
	before := r.Snapshot()
	c := client(t, r)
	tools, err := c.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	readOnly := map[string]bool{}
	for _, tool := range tools.Tools {
		readOnly[tool.Name] = tool.Annotations.ReadOnlyHint
	}
	if want := map[string]bool{"plan_tests": true, "explain_test": true, "run_tests": false}; !reflect.DeepEqual(readOnly, want) {
		t.Errorf("tools and whether they are read-only: %v, want %v", readOnly, want)
	}

	if text, failed := ask(t, c, "explain_test", map[string]any{"test": "TestTotal"}); !failed || !strings.Contains(text, "call plan_tests first") {
		t.Errorf("before a plan: %v %s", failed, text)
	}
	text, failed := ask(t, c, "plan_tests", nil)
	if want := strings.TrimSpace(r.Run("plan", "--summary", "--json").Stdout); failed || text != want {
		t.Errorf("plan_tests: %s\nplan --summary --json: %s", text, want)
	}

	explain := func() (mcpserver.Explanation, string) {
		text, failed := ask(t, c, "explain_test", map[string]any{"test": "TestTotal"})
		var e mcpserver.Explanation
		if failed {
			return e, text
		}
		if err := json.Unmarshal([]byte(text), &e); err != nil {
			t.Fatalf("%v\n%s", err, text)
		}
		return e, ""
	}
	e, msg := explain()
	if msg != "" || len(e.Tests) != 1 || strings.Join(e.Tests[0].Path, " > ") !=
		"example.com/shop/checkout.TestTotal checkout/checkout_test.go:5 > example.com/shop/checkout.Total checkout/checkout.go:5 > example.com/shop/pricing.Discount pricing/pricing.go:4" {
		t.Errorf("%+v %s", e, msg)
	}
	if r.Snapshot() != before {
		t.Error("the checkout changed")
	}

	// Each of these makes the plan stale: another edit of the same size, a new
	// file, and a commit, which leaves nothing to plan.
	for _, change := range []func(){
		func() {
			r.Write("pricing/pricing.go", strings.Replace(readFile(t, r, "pricing/pricing.go"), "80", "70", 1))
		},
		func() { r.Write("notes.txt", "x") },
		func() { r.Commit("done") },
	} {
		change()
		if _, msg := explain(); !strings.Contains(msg, "changed since the last plan") {
			t.Errorf("explained with a stale plan: %q", msg)
		}
		if text, failed := ask(t, c, "plan_tests", nil); failed {
			t.Error(text)
		}
	}
	if _, msg := explain(); !strings.Contains(msg, "no call path") {
		t.Errorf("after the commit: %q", msg)
	}
	if text, failed := ask(t, c, "plan_tests", map[string]any{"dir": "checkout", "base": "HEAD~1"}); failed || !strings.Contains(text, "TestTotal") {
		t.Errorf("%v %s", failed, text)
	}
}

func TestMCPAnswersBadInputAndKeepsRunning(t *testing.T) {
	t.Parallel()
	r := readme(t)
	c := client(t, r)
	for _, bad := range []struct {
		tool string
		args map[string]any
		says string
	}{
		{"plan_tests", map[string]any{"dir": t.TempDir()}, "not inside a Git repository"},
		{"plan_tests", map[string]any{"dir": "no/such/dir"}, "no/such/dir"},
		{"plan_tests", map[string]any{"base": "nope"}, `invalid revision "nope"`},
		{"plan_tests", map[string]any{"base": "--output=x"}, "invalid revision"},
		{"plan_tests", map[string]any{"base": 7}, "base"},
		{"plan_tests", map[string]any{"directory": "."}, "directory"},
		{"run_tests", map[string]any{"base": "nope"}, `invalid revision "nope"`},
		{"run_tests", map[string]any{"timeout_seconds": -1}, "between 1 and 86400"},
		{"run_tests", map[string]any{"command": "touch x"}, "command"},
		{"explain_test", nil, "test"},
		{"explain_test", map[string]any{"test": ""}, "plan_tests first"},
	} {
		if text, failed := ask(t, c, bad.tool, bad.args); !failed || !strings.Contains(text, bad.says) {
			t.Errorf("%s %v: failed %v, %q", bad.tool, bad.args, failed, text)
		}
	}
	if text, failed := ask(t, c, "plan_tests", nil); failed || !strings.Contains(text, "TestTotal") {
		t.Errorf("the next request: %v %s", failed, text)
	}
	if res := r.Run("mcp", "extra"); res.Code != 2 || res.Stdout != "" {
		t.Errorf("exit %d, stdout %q", res.Code, res.Stdout)
	}
}

func TestMCPRunsThePlannedTests(t *testing.T) {
	t.Parallel()
	r := readme(t)
	r.Write("prices.csv", "a,b\n") // a gap
	before := r.Snapshot()
	progress := make(chan string, 10)
	c, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, n *mcp.ProgressNotificationClientRequest) {
			progress <- n.Params.Message
		},
	}).Connect(t.Context(), &mcp.CommandTransport{Command: r.Command(nil, "mcp")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	params := &mcp.CallToolParams{Name: "run_tests"}
	params.SetProgressToken("p")
	res, err := c.CallTool(t.Context(), params)
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	var rep gotest.Report
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Result != gotest.Failed || rep.Passed != 1 || rep.Failed != 1 || len(rep.Failures) != 1 || rep.Gaps.Total != 1 || rep.Gaps.Items[0].File != "prices.csv" {
		t.Fatalf("%+v", rep)
	}
	if f := rep.Failures[0]; f.Test != "TestTotal" || !strings.Contains(f.Output, "Total(1000) = 800, want 900") || len(f.Path) != 3 || !strings.Contains(f.Path[2], "pricing.Discount") {
		t.Errorf("%+v", f)
	}
	// The run made a plan, so its tests can be explained.
	if text, failed := ask(t, c, "explain_test", map[string]any{"test": "TestTotal"}); failed || !strings.Contains(text, "pricing.Discount") {
		t.Errorf("%v %s", failed, text)
	}
	if r.Snapshot() != before {
		t.Error("the checkout changed")
	}
	var said []string
	for range 3 {
		select {
		case got := <-progress:
			said = append(said, got)
		case <-time.After(10 * time.Second):
			t.Fatalf("no more progress after %q", said)
		}
	}
	slices.Sort(said[1:]) // the packages run at the same time
	if want := []string{"running the tests", "./checkout", "./pricing"}; !slices.Equal(said, want) {
		t.Errorf("progress %q, want %q", said, want)
	}
}

func TestMCPAnEditDuringTheRunIsNoPass(t *testing.T) {
	t.Parallel()
	c := client(t, selfEditing(t))
	if text, failed := ask(t, c, "run_tests", nil); failed || !strings.Contains(text, `"result": "incomplete"`) || !strings.Contains(text, "c/c.go") {
		t.Errorf("%v %s", failed, text)
	}
	if text, failed := ask(t, c, "explain_test", map[string]any{"test": "TestA"}); !failed || !strings.Contains(text, "c/c.go") {
		t.Errorf("%v %s", failed, text)
	}
}

func TestMCPCancellingStopsTheTests(t *testing.T) {
	t.Parallel()
	r, alive := endless(t)
	c := client(t, r)
	ctx, cancel := context.WithCancel(t.Context())
	answered := make(chan error, 1)
	go func() {
		_, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "run_tests"})
		answered <- err
	}()
	started(t, alive)
	cancel()
	if err := <-answered; err == nil {
		t.Error("a cancelled run had a result")
	}
	ended(t, alive)
	if text, failed := ask(t, c, "plan_tests", nil); failed || !strings.Contains(text, "TestA") {
		t.Errorf("the next request: %v %s", failed, text)
	}
}

// A client that goes away in the middle of a request leaves nothing behind,
// and everything the server printed is protocol.
func TestMCPDisconnect(t *testing.T) {
	t.Parallel()
	t.Run("while planning", func(t *testing.T) {
		t.Parallel()
		disconnect(t, readme(t), nil, "plan_tests", func(tmp string, _ int) {
			for deadline := time.Now().Add(time.Minute); len(files(tmp)) == 0; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the analysis never started")
				}
			}
		})
	})
	t.Run("while copying a commit", func(t *testing.T) {
		t.Parallel()
		r := readme(t)
		for i := range 2000 {
			r.Write(fmt.Sprintf("data/%d.txt", i), "x")
		}
		r.Commit("many files")
		r.Write("pricing/pricing.go", "package pricing\n") // a removal is traced in a copy of the base commit
		disconnect(t, r, nil, "plan_tests", func(tmp string, _ int) {
			for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
				if l, _ := filepath.Glob(filepath.Join(tmp, "reverberations-snapshot-*", "data", "*")); len(l) > 0 {
					return
				}
				if time.Now().After(deadline) {
					t.Fatal("the copy never started")
				}
			}
		})
	})
	t.Run("while testing", func(t *testing.T) {
		t.Parallel()
		r, alive := endless(t)
		disconnect(t, r, nil, "run_tests", func(string, int) { started(t, alive) })
		ended(t, alive)
	})
}

func files(dir string) []string {
	l, _ := filepath.Glob(filepath.Join(dir, "*"))
	return l
}

// disconnect calls a tool and closes the server's standard input when busy
// returns, as an agent does that exits. (The library's own client would wait
// for the answer first.)
func disconnect(t *testing.T, r *testrepo.Repo, args []string, tool string, busy func(tmp string, pid int)) {
	t.Helper()
	tmp := t.TempDir()
	cmd := r.Command([]string{"TMPDIR=" + tmp}, append([]string{"mcp"}, args...)...)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	fmt.Fprintf(in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q,"arguments":{}}}
`, tool)
	busy(tmp, cmd.Process.Pid)
	in.Close()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("%v\n%s", err, errs.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the server is still running")
	}
	if left := files(tmp); len(left) > 0 {
		t.Errorf("temporary files left: %v", left)
	}
	lines := 0
	for sc := bufio.NewScanner(&out); sc.Scan(); lines++ {
		var m struct{ JSONRPC string }
		if json.Unmarshal(sc.Bytes(), &m) != nil || m.JSONRPC != "2.0" {
			t.Errorf("not a protocol message: %q", sc.Text())
		}
	}
	if lines == 0 {
		t.Error("the server never answered")
	}
}

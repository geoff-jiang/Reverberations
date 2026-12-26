package cli_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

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
	c, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).
		Connect(t.Context(), &mcp.CommandTransport{Command: r.Command(nil, append([]string{"mcp"}, args...)...)}, nil)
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
	if want := map[string]bool{"plan_tests": true, "explain_test": true}; !reflect.DeepEqual(readOnly, want) {
		t.Errorf("tools and whether they are read-only: %v, want %v", readOnly, want)
	}

	if text, failed := ask(t, c, "explain_test", map[string]any{"test": "TestTotal"}); !failed || !strings.Contains(text, "call plan_tests first") {
		t.Errorf("before a plan: %v %s", failed, text)
	}
	text, failed := ask(t, c, "plan_tests", nil)
	var got, want any
	if err := json.Unmarshal([]byte(text), &got); err != nil || failed {
		t.Fatalf("%v\n%s", err, text)
	}
	if err := json.Unmarshal([]byte(r.Run("plan", "--summary", "--json").Stdout), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plan_tests: %v\nplan --summary --json: %v", got, want)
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

// A client that goes away in the middle of an analysis leaves nothing behind,
// and everything the server printed is protocol.
func TestMCPDisconnect(t *testing.T) {
	t.Parallel()
	r := readme(t)
	tmp := t.TempDir()
	cmd := r.Command([]string{"TMPDIR=" + tmp}, "mcp")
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
	in.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"plan_tests","arguments":{}}}
`))
	ours := func() []string { l, _ := filepath.Glob(filepath.Join(tmp, "reverberations-*")); return l }
	for deadline := time.Now().Add(time.Minute); len(ours()) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the analysis never started")
		}
	}
	in.Close()
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("%v\n%s", err, errs.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the server is still running")
	}
	if left := ours(); len(left) > 0 {
		t.Errorf("temporary directories left: %v", left)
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

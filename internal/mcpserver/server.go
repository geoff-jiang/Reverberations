// Package mcpserver offers the plan to coding agents over the Model Context
// Protocol: JSON messages on standard input and output.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime/debug"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/geoff-jiang/Reverberations/internal/analyze"
	"github.com/geoff-jiang/Reverberations/internal/brief"
	"github.com/geoff-jiang/Reverberations/internal/plan"
	"github.com/geoff-jiang/Reverberations/internal/sandbox"
)

const instructions = `Reverberations finds the Go tests that a change can break. After editing Go code, call plan_tests to see which tests to run; it compares the working tree with a Git revision. Call explain_test to see how one of those tests reaches the change. Call run_tests to run the planned tests; it executes the module's code. A plan with gaps is incomplete: say so, or run the full test suite.`

// server is one process that answers one client. It stays alive between
// requests, so it has to care about two things the command line does not:
// analyses that overlap, and plans that are out of date.
type server struct {
	dir string         // for requests that name no directory
	box sandbox.Choice // where tests run; the user decides, not the agent

	// slot holds one token while an analysis or a test run is going on. Loading
	// a module changes GOROOT, PATH and GOTOOLCHAIN of this whole process for a
	// while (see internal/trace), so two at a time could use each other's Go
	// version, and so could tests that are started meanwhile.
	slot chan struct{}

	mu   sync.Mutex
	last *made // the newest plan, for explain_test
}

// made is a plan with what is needed to tell whether it is still current.
type made struct {
	dir, base string
	plan      *plan.Plan
	changed   func() ([]string, error) // names what is not as it was before the plan was made
}

// Serve answers requests from in on out until in ends or ctx is done. Requests
// that name no directory are about dir. Tests run where box says.
func Serve(ctx context.Context, dir string, box sandbox.Choice, in io.ReadCloser, out io.WriteCloser) error {
	return newServer(dir, box).Run(ctx, &mcp.IOTransport{Reader: in, Writer: out})
}

func newServer(dir string, box sandbox.Choice) *mcp.Server {
	s := &server{dir: dir, box: box, slot: make(chan struct{}, 1)}
	version := "unknown"
	if b, ok := debug.ReadBuildInfo(); ok {
		version = b.Main.Version
	}
	m := mcp.NewServer(&mcp.Implementation{Name: "reverberations", Version: version}, &mcp.ServerOptions{Instructions: instructions})
	local := false
	mcp.AddTool(m, &mcp.Tool{
		Name: "plan_tests",
		Description: "List the Go tests to run after a change, with the exact commands. Compares the working tree (uncommitted and untracked files included) with a Git revision. " +
			"Runs no test and changes no file. Takes seconds on a small module and minutes on a large one.",
		Annotations: &mcp.ToolAnnotations{Title: "Plan tests", ReadOnlyHint: true, OpenWorldHint: &local},
	}, s.planTests)
	mcp.AddTool(m, &mcp.Tool{
		Name:        "explain_test",
		Description: "Show the full call path from one test to the changed code, taken from the last plan. Fails when the code has changed since that plan. Runs nothing.",
		Annotations: &mcp.ToolAnnotations{Title: "Explain a test", ReadOnlyHint: true, OpenWorldHint: &local},
	}, s.explainTest)
	where := "on this machine with `go test`, which executes the module's code with the user's permissions. "
	if box.Docker {
		where = "with `go test` in a Docker container that has no network and cannot change the checkout; a test that needs either fails there. "
	}
	mcp.AddTool(m, &mcp.Tool{
		Name: "run_tests",
		Description: "Make a new plan and run its tests " + where +
			"Reports what passed and, for each failure, its output and the call path from the test to the change. Runs only tests the plan names, never another command. " +
			"Can take minutes; other requests for a plan or a run wait until it is done. Cancelling the request stops the tests.",
		Annotations: &mcp.ToolAnnotations{Title: "Run the planned tests"}, // the defaults: not read-only, may be destructive
	}, s.runTests)
	return m
}

type planInput struct {
	Dir  string `json:"dir,omitempty" jsonschema:"a directory inside the Go module; default: the directory the server was started in"`
	Base string `json:"base,omitempty" jsonschema:"the Git revision to compare the working tree with; default: HEAD, which means uncommitted work"`
}

func (s *server) planTests(ctx context.Context, _ *mcp.CallToolRequest, in planInput) (*mcp.CallToolResult, *plan.Summary, error) {
	m, err := turn(ctx, s, func() (*made, error) { return s.analyze(ctx, in) })
	if err != nil {
		return nil, nil, err
	}
	return answer(m.plan.Summary())
}

// answer writes the text of the result itself, the way the command line does.
// The library would sort the fields and write every < and > as six bytes,
// which makes a result longer than its limit.
func answer[T any](v T) (*mcp.CallToolResult, T, error) {
	b, err := brief.Marshal(v, "")
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, v, err
}

// turn waits until no other work is running, then does work. It returns as soon
// as ctx is done, but the next turn starts only when work has really ended.
//
// shortcut: an analysis cannot be stopped, so one whose request is cancelled
// finishes in the background and the next one waits for it. Pass ctx down to
// go/packages when that wait is felt.
func turn[T any](ctx context.Context, s *server, work func() (T, error)) (T, error) {
	var none T
	select {
	case s.slot <- struct{}{}:
	case <-ctx.Done():
		return none, ctx.Err()
	}
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		var r result
		defer func() {
			if p := recover(); p != nil { // a crash must cost one answer, not the server
				r = result{err: fmt.Errorf("reverberations crashed, which is a bug in it: %v", p)}
			}
			<-s.slot
			done <- r
		}()
		r.v, r.err = work()
	}()
	select {
	case r := <-done:
		return r.v, r.err
	case <-ctx.Done():
		return none, ctx.Err()
	}
}

var makePlan = analyze.Plan // replaced in a test

// analyze makes a plan and remembers it. Only one may run at a time, see turn.
func (s *server) analyze(ctx context.Context, in planInput) (*made, error) {
	m := &made{dir: s.resolve(in.Dir), base: in.Base}
	if m.base == "" {
		m.base = "HEAD"
	}
	// Before the plan, so that an edit made meanwhile shows as a difference.
	before, err := analyze.Look(m.dir, m.base)
	if err != nil {
		return nil, err
	}
	m.changed = before.Since(m.dir, m.base)
	if m.plan, err = makePlan(m.dir, m.base, nil); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil { // nobody saw this plan
		return nil, err
	}
	s.mu.Lock()
	s.last = m
	s.mu.Unlock()
	return m, nil
}

func (s *server) resolve(dir string) string {
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(s.dir, dir)
}

var errNoPlan = errors.New("there is no plan yet: call plan_tests first")

// current returns the last plan if the code is still what it was made from.
func (s *server) current() (*plan.Plan, error) {
	s.mu.Lock()
	m := s.last
	s.mu.Unlock()
	if m == nil {
		return nil, errNoPlan
	}
	changed, err := m.changed()
	if err != nil {
		return nil, fmt.Errorf("cannot tell whether the last plan is still current: %w", err)
	}
	if n := len(changed); n > 0 {
		return nil, fmt.Errorf("the code has changed since the last plan (%s, %d in all), so its call paths may be wrong: call plan_tests again", brief.Cut(changed[0], 300), n)
	}
	return m.plan, nil
}

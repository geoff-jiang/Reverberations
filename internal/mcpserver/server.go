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
)

const instructions = `Reverberations finds the Go tests that a change can break. After editing Go code, call plan_tests to see which tests to run; it compares the working tree with a Git revision. Call explain_test to see how one of those tests reaches the change. A plan with gaps is incomplete: say so, or run the full test suite.`

// server is one process that answers one client. It stays alive between
// requests, so it has to care about two things the command line does not:
// analyses that overlap, and plans that are out of date.
type server struct {
	dir string // for requests that name no directory

	// slot holds one token while an analysis is running. Loading a module
	// changes GOROOT, PATH and GOTOOLCHAIN of this whole process for a while
	// (see internal/trace), so two at a time could use each other's Go version.
	slot chan struct{}

	mu   sync.Mutex
	last *made // the newest plan, for explain_test
}

// made is a plan with what is needed to tell whether it is still current.
type made struct {
	dir, base string
	state     string // analyze.Fingerprint from before the plan was made
	plan      *plan.Plan
}

// Serve answers requests from in on out until in ends or ctx is done. Requests
// that name no directory are about dir.
func Serve(ctx context.Context, dir string, in io.ReadCloser, out io.WriteCloser) error {
	return newServer(dir).Run(ctx, &mcp.IOTransport{Reader: in, Writer: out})
}

func newServer(dir string) *mcp.Server {
	s := &server{dir: dir, slot: make(chan struct{}, 1)}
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
	return m
}

type planInput struct {
	Dir  string `json:"dir,omitempty" jsonschema:"a directory inside the Go module; default: the directory the server was started in"`
	Base string `json:"base,omitempty" jsonschema:"the Git revision to compare the working tree with; default: HEAD, which means uncommitted work"`
}

func (s *server) planTests(ctx context.Context, _ *mcp.CallToolRequest, in planInput) (*mcp.CallToolResult, *plan.Summary, error) {
	m, err := s.analysis(ctx, in)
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

var makePlan = analyze.Plan // replaced in a test

// analysis makes a plan and remembers it. It waits for its turn first.
//
// shortcut: an analysis cannot be stopped, so one whose request is cancelled
// finishes in the background and the next one waits for it. Pass ctx down to
// go/packages when that wait is felt.
func (s *server) analysis(ctx context.Context, in planInput) (*made, error) {
	select {
	case s.slot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	type result struct {
		m   *made
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-s.slot }()
		m, err := s.analyze(in)
		done <- result{m, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, r.err
		}
		s.mu.Lock()
		s.last = r.m
		s.mu.Unlock()
		return r.m, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *server) analyze(in planInput) (m *made, err error) {
	defer func() { // a crash must cost one answer, not the server
		if r := recover(); r != nil {
			m, err = nil, fmt.Errorf("the analysis crashed, which is a bug in reverberations: %v", r)
		}
	}()
	m = &made{dir: s.resolve(in.Dir), base: in.Base}
	if m.base == "" {
		m.base = "HEAD"
	}
	// Before the plan, so that an edit made meanwhile shows as a difference.
	if m.state, err = analyze.Fingerprint(m.dir, m.base); err != nil {
		return nil, err
	}
	m.plan, err = makePlan(m.dir, m.base, nil)
	return m, err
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
	state, err := analyze.Fingerprint(m.dir, m.base)
	if err != nil {
		return nil, fmt.Errorf("cannot tell whether the last plan is still current: %w", err)
	}
	if state != m.state {
		return nil, errors.New("the code has changed since the last plan, so its call paths may be wrong: call plan_tests again")
	}
	return m.plan, nil
}

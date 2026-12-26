package mcpserver

import (
	"context"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/geoff-jiang/Reverberations/internal/analyze"
	"github.com/geoff-jiang/Reverberations/internal/gotest"
)

type runInput struct {
	Dir     string `json:"dir,omitempty" jsonschema:"a directory inside the Go module; default: the directory the server was started in"`
	Base    string `json:"base,omitempty" jsonschema:"the Git revision to compare the working tree with; default: HEAD, which means uncommitted work"`
	Broader bool   `json:"broader,omitempty" jsonschema:"also run every test of the packages that are connected to the change by imports only"`
	Timeout int    `json:"timeout_seconds,omitempty" jsonschema:"time limit for running the tests, planning not included; default: 600"`
}

// runTests is `reverberations run`. It takes no command and no test name: what
// runs is what the plan says.
func (s *server) runTests(ctx context.Context, req *mcp.CallToolRequest, in runInput) (*mcp.CallToolResult, *gotest.Report, error) {
	if in.Timeout < 0 || in.Timeout > 24*60*60 {
		return nil, nil, errors.New("timeout_seconds must be between 1 and 86400 (a day)")
	}
	opts := gotest.Options{Broader: in.Broader, Timeout: time.Duration(in.Timeout) * time.Second, Progress: progress(ctx, req)}
	rep, err := turn(ctx, s, func() (*gotest.Report, error) {
		var err error
		if opts.Docker, err = s.box.Find(ctx, s.resolve(in.Dir)); err != nil {
			return nil, err
		}
		m, err := s.analyze(ctx, planInput{Dir: in.Dir, Base: in.Base})
		if err != nil {
			return nil, err
		}
		root, err := analyze.Root(m.dir)
		if err != nil {
			return nil, err
		}
		opts.Changed = m.changed
		return gotest.Run(ctx, root, m.plan, opts)
	})
	if err != nil {
		return nil, nil, err
	}
	return answer(rep)
}

// progress tells the client which command is running, if it asked to know. A
// client may give up on a tool that says nothing for a long time.
func progress(ctx context.Context, req *mcp.CallToolRequest) func(done, total int, what string) {
	token := req.Params.GetProgressToken()
	if token == nil {
		return nil
	}
	return func(done, total int, what string) {
		// It is only a courtesy: a client that is gone also cancels ctx.
		_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Progress: float64(done), Total: float64(total), Message: what})
	}
}

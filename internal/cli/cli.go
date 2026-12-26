// Package cli implements the reverberations command line.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/geoff-jiang/Reverberations/internal/analyze"
	"github.com/geoff-jiang/Reverberations/internal/gotest"
	"github.com/geoff-jiang/Reverberations/internal/mcpserver"
	"github.com/geoff-jiang/Reverberations/internal/plan"
	"github.com/geoff-jiang/Reverberations/internal/sandbox"
	"github.com/geoff-jiang/Reverberations/internal/tmpdir"
)

// Exit codes. For plan: 0 complete plan (including an empty diff), 3 plan with
// gaps, 1 no plan could be produced, 2 bad usage. run adds two: 4 a test or a
// package failed, 5 no verdict (nothing ran, or a planned test has no result);
// its 0 and 3 mean that every planned test has a result, none failed and at
// least one passed.
const (
	ExitOK        = 0
	ExitFailure   = 1
	ExitUsage     = 2
	ExitGaps      = 3
	ExitTestsFail = 4
	ExitNoVerdict = 5
)

const usage = `usage: reverberations plan [--base REV [--head REV]] [--summary] [--json]
       reverberations run  [--base REV] [--broader] [--timeout 10m] [--json] [--sandbox docker [--image IMAGE]]
       reverberations mcp  [--sandbox docker [--image IMAGE]]

plan names the tests to run after a change; it runs no test and changes none of your files.
run makes the same plan for the working tree and runs its tests on this machine.
mcp is a server for coding agents, which start it themselves: it reads requests
from standard input and answers on standard output (Model Context Protocol).
--sandbox docker runs the tests in a container without network instead.`

// rendered is what a command prints.
type rendered interface {
	JSON() ([]byte, error)
	Text() []byte
}

// Run executes the command in dir. Only its result goes to stdout.
func Run(args []string, stdout, stderr io.Writer, dir string) int {
	if len(args) > 0 {
		switch args[0] {
		case "plan":
			return runPlan(args[1:], stdout, stderr, dir)
		case "run":
			return runTests(args[1:], stdout, stderr, dir)
		case "mcp":
			return serve(args[1:], stdout, stderr, dir)
		}
	}
	fmt.Fprintln(stderr, usage)
	return ExitUsage
}

// parse reads the flags; ok is false when the command must end with code.
func parse(fs *flag.FlagSet, args []string, stderr io.Writer) (code int, ok bool) {
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK, false
		}
		return ExitUsage, false
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "reverberations: unexpected argument %q\n", fs.Arg(0))
		return ExitUsage, false
	}
	return 0, true
}

// show prints the result and returns code, or ExitFailure when it cannot.
func show(r rendered, asJSON bool, stdout, stderr io.Writer, what string, code int) int {
	out := []byte(nil)
	if asJSON {
		var err error
		if out, err = r.JSON(); err != nil {
			fmt.Fprintf(stderr, "reverberations: %v\n", err)
			return ExitFailure
		}
	} else {
		out = r.Text()
	}
	if _, err := stdout.Write(out); err != nil {
		fmt.Fprintf(stderr, "reverberations: writing the %s to standard output: %v\n", what, err)
		return ExitFailure
	}
	return code
}

func runPlan(args []string, stdout, stderr io.Writer, dir string) int {
	fs := flag.NewFlagSet("reverberations plan", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "render the plan as JSON")
	summary := fs.Bool("summary", false, "render a short plan: commands and gaps, without call paths")
	base := fs.String("base", "HEAD", "revision to compare from")
	headFlag := fs.String("head", "", "revision to compare to (default: the working tree); requires --base")
	if code, ok := parse(fs, args, stderr); !ok {
		return code
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	var head *string
	if set["head"] {
		if !set["base"] {
			fmt.Fprintln(stderr, "reverberations: --head requires --base")
			return ExitUsage
		}
		head = headFlag
	}
	var p *plan.Plan
	var err error
	if head != nil {
		p, err = analyze.Plan(dir, *base, head)
	} else {
		p, _, err = current(dir, *base, stderr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "reverberations: %v\n", err)
		return ExitFailure
	}
	var view rendered = p
	if *summary {
		view = p.Summary()
	}
	code := ExitOK
	if len(p.Gaps) > 0 {
		code = ExitGaps
	}
	return show(view, *asJSON, stdout, stderr, "plan", code)
}

// current makes the plan for the working tree, or says that the last one still holds.
func current(dir, base string, stderr io.Writer) (*plan.Plan, *analyze.State, error) {
	p, before, reused, err := analyze.Current(dir, base)
	if reused {
		fmt.Fprintln(stderr, "reverberations: nothing has changed since the last plan, so this is that one")
	}
	return p, before, err
}

// sandboxFlags adds the flags that choose where tests run. After parsing, the
// returned function gives the choice; ok is false for bad usage. An empty or
// unknown --sandbox is an error: it must never mean "without one".
func sandboxFlags(fs *flag.FlagSet, stderr io.Writer) func() (_ sandbox.Choice, ok bool) {
	var c sandbox.Choice
	fs.Func("sandbox", "run the tests in a throwaway container: docker (default: directly on this machine)", func(v string) error {
		if v != "docker" {
			return errors.New("the only sandbox is docker")
		}
		c.Docker = true
		return nil
	})
	fs.StringVar(&c.Image, "image", "", "with --sandbox: the Docker image, which must be on this machine (default: golang with the module's Go version)")
	return func() (sandbox.Choice, bool) {
		if c.Image != "" && !c.Docker {
			fmt.Fprintln(stderr, "reverberations: --image requires --sandbox docker")
			return c, false
		}
		return c, true
	}
}

func runTests(args []string, stdout, stderr io.Writer, dir string) int {
	fs := flag.NewFlagSet("reverberations run", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "render the report as JSON")
	base := fs.String("base", "HEAD", "revision to compare the working tree with")
	broader := fs.Bool("broader", false, "also run every package of the broader tier")
	timeout := fs.Duration("timeout", gotest.DefaultTimeout, "time limit for running the tests; planning does not count")
	box := sandboxFlags(fs, stderr)
	if code, ok := parse(fs, args, stderr); !ok {
		return code
	}
	if *timeout <= 0 {
		fmt.Fprintln(stderr, "reverberations: --timeout must be more than 0")
		return ExitUsage
	}
	choice, ok := box()
	if !ok {
		return ExitUsage
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "reverberations: %v\n", err)
		return ExitFailure
	}
	root, err := analyze.Root(dir)
	if err != nil {
		return fail(err)
	}
	docker, err := choice.Find(context.Background(), dir) // before the plan, which can take minutes
	if err != nil {
		return fail(err)
	}
	fmt.Fprintln(stderr, "reverberations: planning")
	p, before, err := current(dir, *base, stderr)
	if err != nil {
		return fail(err)
	}
	rep, err := gotest.Run(context.Background(), root, p, gotest.Options{Broader: *broader, Timeout: *timeout, Docker: docker, Changed: before.Since(dir, *base), Progress: func(done, total int, what string) {
		fmt.Fprintf(stderr, "reverberations: [%d/%d] %s\n", done, total, what)
	}})
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stderr, "reverberations: tests took %s\n", (time.Duration(rep.DurationMS) * time.Millisecond).Round(100*time.Millisecond))
	return show(rep, *asJSON, stdout, stderr, "report", exitCode(rep))
}

// serve answers an MCP client on standard input and stdout until it disconnects.
func serve(args []string, stdout, stderr io.Writer, dir string) int {
	fs := flag.NewFlagSet("reverberations mcp", flag.ContinueOnError)
	box := sandboxFlags(fs, stderr)
	if code, ok := parse(fs, args, stderr); !ok {
		return code
	}
	choice, ok := box()
	if !ok {
		return ExitUsage
	}
	err := mcpserver.Serve(context.Background(), dir, choice, os.Stdin, writeCloser{stdout})
	// The client may leave in the middle of a request.
	gotest.Stop()
	tmpdir.Cleanup()
	if err != nil {
		fmt.Fprintf(stderr, "reverberations: %v\n", err)
		return ExitFailure
	}
	return ExitOK
}

type writeCloser struct{ io.Writer }

func (writeCloser) Close() error { return nil }

func exitCode(r *gotest.Report) int {
	switch {
	case r.Result == gotest.Failed:
		return ExitTestsFail
	case r.Result == gotest.Incomplete || r.Result == gotest.NothingRun:
		return ExitNoVerdict
	case r.Result == plan.NoChanges || r.Gaps.Total == 0:
		return ExitOK
	}
	return ExitGaps
}

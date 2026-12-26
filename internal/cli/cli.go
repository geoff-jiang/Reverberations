// Package cli implements the reverberations command line.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/geoff-jiang/Reverberations/internal/analyze"
)

// Exit codes: 0 complete plan (including an empty diff), 3 plan with gaps,
// 1 no plan could be produced, 2 bad usage.
const (
	ExitOK      = 0
	ExitFailure = 1
	ExitUsage   = 2
	ExitGaps    = 3
)

// Run executes the command in dir. Only the plan goes to stdout.
func Run(args []string, stdout, stderr io.Writer, dir string) int {
	if len(args) == 0 || args[0] != "plan" {
		fmt.Fprintln(stderr, "usage: reverberations plan [--base REV [--head REV]] [--summary] [--json]")
		return ExitUsage
	}
	fs := flag.NewFlagSet("reverberations plan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "render the plan as JSON")
	summary := fs.Bool("summary", false, "render a short plan: commands and gaps, without call paths")
	base := fs.String("base", "HEAD", "revision to compare from")
	headFlag := fs.String("head", "", "revision to compare to (default: the working tree); requires --base")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "reverberations: unexpected argument %q\n", fs.Arg(0))
		return ExitUsage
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
	p, err := analyze.Plan(dir, *base, head)
	if err != nil {
		fmt.Fprintf(stderr, "reverberations: %v\n", err)
		return ExitFailure
	}
	var view interface {
		JSON() ([]byte, error)
		Text() []byte
	} = p
	if *summary {
		view = p.Summary()
	}
	var out []byte
	if *asJSON {
		if out, err = view.JSON(); err != nil {
			fmt.Fprintf(stderr, "reverberations: %v\n", err)
			return ExitFailure
		}
	} else {
		out = view.Text()
	}
	if _, err := stdout.Write(out); err != nil {
		fmt.Fprintf(stderr, "reverberations: writing the plan to standard output: %v\n", err)
		return ExitFailure
	}
	if len(p.Gaps) > 0 {
		return ExitGaps
	}
	return ExitOK
}

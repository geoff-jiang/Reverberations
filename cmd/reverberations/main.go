package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/geoff-jiang/Reverberations/internal/cli"
	"github.com/geoff-jiang/Reverberations/internal/gotest"
	"github.com/geoff-jiang/Reverberations/internal/tmpdir"
)

func main() {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "reverberations:", err)
		os.Exit(cli.ExitFailure)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT)
	if !signal.Ignored(syscall.SIGHUP) { // nohup asks to go on when the terminal closes
		signal.Notify(sig, syscall.SIGHUP)
	}
	go func() { stop((<-sig).(syscall.Signal)) }()
	// Without this Go ends the program at once when its output is closed, as by
	// `| head`. The signal itself is not used: a pipe to a child process sends it too.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	os.Exit(cli.Run(os.Args[1:], output{os.Stdout}, output{os.Stderr}, dir))
}

var stopping sync.Once

// stop ends the program. Deferred cleanups do not run then, so it stops the
// tests and removes the temporary files itself.
func stop(why syscall.Signal) {
	stopping.Do(func() {
		gotest.Stop()
		tmpdir.Cleanup()
		os.Exit(128 + int(why))
	})
}

// output stops the program when nobody reads it any more.
type output struct{ *os.File }

func (o output) Write(b []byte) (int, error) {
	n, err := o.File.Write(b)
	if errors.Is(err, syscall.EPIPE) {
		stop(syscall.SIGPIPE)
	}
	return n, err
}

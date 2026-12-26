package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/geoff-jiang/Reverberations/internal/analyze"
	"github.com/geoff-jiang/Reverberations/internal/cli"
	"github.com/geoff-jiang/Reverberations/internal/gotest"
)

func main() {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "reverberations:", err)
		os.Exit(cli.ExitFailure)
	}
	// Deferred cleanups do not run on a signal; stop the tests and remove the temporary copies here.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		s := <-sig
		gotest.Stop()
		analyze.CleanupTemp()
		code := 128 + 2 // SIGINT
		if s == syscall.SIGTERM {
			code = 128 + 15
		}
		os.Exit(code)
	}()
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr, dir))
}

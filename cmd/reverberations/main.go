package main

import (
	"fmt"
	"os"

	"github.com/geoff-jiang/Reverberations/internal/cli"
)

func main() {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "reverberations:", err)
		os.Exit(cli.ExitFailure)
	}
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr, dir))
}

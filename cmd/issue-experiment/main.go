package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/owenHochwald/orein/internal/issueexperiment"
)

func main() {
	args := os.Args[1:]
	ctx := context.Background()
	stop := func() {}
	if len(args) > 0 && args[0] == "compare" {
		// Cancel and reap the child adapters when the comparison is interrupted.
		// The stdio wrapper itself keeps normal signal handling while idle.
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	}
	code := run(ctx, args, os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: issue-experiment compare [--seed N] [--fixture NAME] | cli get ID | mcp")
		return 2
	}
	switch args[0] {
	case "cli":
		return issueexperiment.LookupCLI(ctx, args[1:], stdout, stderr)
	case "mcp":
		if len(args) != 1 {
			return 2
		}
		if err := issueexperiment.ServeMCP(ctx, stdin, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	case "compare":
		return compare(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintln(stderr, "unknown experiment command")
		return 2
	}
}

func compare(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("compare", flag.ContinueOnError)
	flags.SetOutput(stderr)
	seed := flags.Uint64("seed", 10, "trial shuffle seed")
	fixture := flags.String("fixture", "", "one built-in scenario")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil || flags.NArg() != 0 {
		return 2
	}
	report, err := issueexperiment.Compare(ctx, *seed, *fixture)
	if report.Trials != nil {
		if writeErr := json.NewEncoder(stdout).Encode(report); writeErr != nil {
			fmt.Fprintln(stderr, writeErr)
			return 1
		}
	}
	switch {
	case errors.Is(err, issueexperiment.ErrFixture):
		fmt.Fprintln(stderr, err)
		return 2
	case errors.Is(err, context.Canceled):
		return 130
	case err != nil:
		fmt.Fprintln(stderr, err)
		return 1
	case report.Errors != 0:
		return 1
	case report.Failed != 0:
		return 3
	default:
		return 0
	}
}

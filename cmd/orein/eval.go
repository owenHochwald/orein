package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/owenHochwald/orein/internal/harness"
)

func runEval(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("eval", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var options harness.EvalOptions
	flags.StringVar(&options.Fixture, "fixture", "", "run one built-in fixture")
	flags.StringVar(&options.Variant, "variant", "reference", "reference, control, paired, or a shuffled tools comparison")
	flags.Uint64Var(&options.Seed, "seed", 6, "shuffle seed")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "eval accepts built-in fixture options only")
		return 2
	}
	report, err := harness.Eval(ctx, options)
	if report.Trials != nil {
		if encodeErr := json.NewEncoder(stdout).Encode(report); encodeErr != nil {
			fmt.Fprintln(stderr, encodeErr)
			return 1
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		if errors.Is(err, harness.ErrEvalOptions) {
			return 2
		}
		return runExitCode(err)
	}
	if report.Errors != 0 {
		return 1
	}
	if report.Failed != 0 {
		return 3
	}
	return 0
}

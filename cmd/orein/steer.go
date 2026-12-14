package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/owenHochwald/orein/internal/harness"
)

func steer(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("steer", flag.ContinueOnError)
	flags.SetOutput(stderr)
	followUp := flags.Bool("follow-up", false, "queue a follow-up")
	if err := flags.Parse(args); err != nil || flags.NArg() != 2 {
		fmt.Fprintln(stderr, "Usage: orein steer [--follow-up] MAILBOX TEXT")
		return 2
	}
	kind := harness.Steer
	if *followUp {
		kind = harness.FollowUp
	}
	message, err := harness.SubmitSteering(flags.Arg(0), kind, flags.Arg(1))
	if err == nil {
		err = json.NewEncoder(stdout).Encode(message)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

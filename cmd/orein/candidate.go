package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/owenHochwald/orein/internal/harness"
)

func inspect(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("inspect", flag.ContinueOnError)
	flags.SetOutput(stderr)
	patch := flags.Bool("patch", false, "emit the exact candidate diff")
	if err := flags.Parse(args); err != nil || flags.NArg() != 1 {
		fmt.Fprintln(stderr, "Usage: orein inspect [--patch] JOURNAL")
		return 2
	}
	view, data, err := harness.InspectJournal(flags.Arg(0))
	if err == nil {
		if *patch {
			if len(data) == 0 {
				fmt.Fprintln(stderr, "journal has no candidate patch")
				return 1
			}
			_, err = stdout.Write(data)
		} else {
			err = json.NewEncoder(stdout).Encode(view)
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func apply(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("apply", flag.ContinueOnError)
	flags.SetOutput(stderr)
	repo := flags.String("repo", "", "approve this destination checkout")
	digest := flags.String("digest", "", "approve the exact candidate digest from inspect")
	if err := flags.Parse(args); err != nil || flags.NArg() != 1 || *repo == "" || *digest == "" {
		fmt.Fprintln(stderr, "Usage: orein apply --repo REPO --digest DIGEST JOURNAL")
		return 2
	}
	if err := harness.ApplyCandidate(ctx, flags.Arg(0), *repo, *digest); err != nil {
		fmt.Fprintln(stderr, err)
		return runExitCode(err)
	}
	fmt.Fprintln(stdout, "Applied candidate", *digest)
	return 0
}

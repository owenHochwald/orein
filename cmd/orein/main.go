package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

const version = "0.0.0-dev"
const usage = "Usage: orein [help|version|run --script FILE [--trusted-fixture REPO [--check COMMAND]]]\nThe run command uses a scripted model and defaults to fake checks.\n"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h")) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) == 1 && (args[0] == "version" || args[0] == "--version") {
		fmt.Fprintln(stdout, version)
		return 0
	}
	if len(args) > 1 && args[0] == "run" {
		flags := flag.NewFlagSet("run", flag.ContinueOnError)
		flags.SetOutput(stderr)
		var options runOptions
		flags.StringVar(&options.script, "script", "", "scripted model input")
		flags.StringVar(&options.repository, "trusted-fixture", "", "local synthetic Git checkout")
		flags.StringVar(&options.verification, "check", "", "host-authorized verification command")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if options.script != "" && flags.NArg() == 0 && (options.verification == "" || options.repository != "") {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			// Let writes to a closed trace pipe fail so the run can clean up.
			pipeSignals := make(chan os.Signal, 1)
			signal.Notify(pipeSignals, syscall.SIGPIPE)
			defer signal.Stop(pipeSignals)
			return runScript(ctx, options, stdout, stderr)
		}
	}
	fmt.Fprintf(stderr, "unsupported arguments: %q\n%s", args, usage)
	return 2
}

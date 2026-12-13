package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
)

const version = "0.0.0-dev"
const usage = "Usage: orein [help|version|run --script FILE]\nThe run command uses a scripted model and fake checks.\n"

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
	if len(args) == 3 && args[0] == "run" && args[1] == "--script" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return runScript(ctx, args[2], stdout, stderr)
	}
	fmt.Fprintf(stderr, "unsupported arguments: %q\n%s", args, usage)
	return 2
}

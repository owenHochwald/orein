package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

const version = "0.0.0-dev"
const usage = "Usage: orein [help|version]\n       orein run --script FILE [--trusted-fixture REPO [--check COMMAND] [--candidate [--file-tools]]] [--journal FILE] [--context-bytes N [--compact]]\n       orein run --script FILE --trusted-fixture REPO --parent-journal PARENT --checkpoint SHA --journal CHILD\n       orein run --script FILE --journal JOURNAL --steering MAILBOX\n       orein steer [--follow-up] MAILBOX TEXT\n       orein run --openai --task TASK --trusted-fixture REPO [--check COMMAND] [--candidate] [--journal FILE]\n       orein resume JOURNAL\n       orein inspect [--patch] JOURNAL\n       orein apply --repo REPO --digest DIGEST JOURNAL\n       orein eval [--fixture NAME] [--variant reference|control|paired|tools|context] [--seed N]\nThe scripted run defaults to fake checks.\n"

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
	if len(args) == 2 && args[0] == "resume" {
		return resume(args[1], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "steer" {
		return steer(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "inspect" {
		return inspect(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "eval" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runEval(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "apply" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return apply(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 1 && args[0] == "run" {
		flags := flag.NewFlagSet("run", flag.ContinueOnError)
		flags.SetOutput(stderr)
		var options runOptions
		flags.StringVar(&options.script, "script", "", "scripted model input")
		flags.BoolVar(&options.openAI, "openai", false, "opt in to the OpenAI Responses API")
		flags.StringVar(&options.task, "task", "", "task for the OpenAI model")
		flags.StringVar(&options.repository, "trusted-fixture", "", "local synthetic Git checkout")
		flags.StringVar(&options.verification, "check", "", "host-authorized verification command")
		flags.StringVar(&options.journal, "journal", "", "path to a new durable journal")
		flags.BoolVar(&options.candidate, "candidate", false, "export the finished fixture changes and verify them in a fresh worktree")
		flags.BoolVar(&options.fileTools, "file-tools", false, "allow rooted read and exact edit for a scripted fixture candidate")
		flags.IntVar(&options.context.MaxBytes, "context-bytes", 0, "cap the serialized scripted model request")
		flags.BoolVar(&options.context.Compact, "compact", false, "fold older complete exchanges to fit the context cap")
		flags.StringVar(&options.parent, "parent-journal", "", "link a finished scripted fixture journal")
		flags.StringVar(&options.checkpoint, "checkpoint", "", "require this full commit ID at the clean fixture HEAD")
		flags.StringVar(&options.steering, "steering", "", "create a new private operator mailbox")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		scripted := options.script != "" && !options.openAI && options.task == "" &&
			(options.verification == "" || options.repository != "")
		provider := options.openAI && options.script == "" && strings.TrimSpace(options.task) != "" && options.repository != ""
		if (options.parent != "" || options.checkpoint != "") &&
			(!scripted || options.parent == "" || options.checkpoint == "" || options.repository == "" || options.journal == "") {
			fmt.Fprintln(stderr, "parent-linked runs need a scripted fixture, a parent journal, an explicit checkpoint and a new journal")
			return 2
		}
		if options.steering != "" && (!scripted || options.journal == "") {
			fmt.Fprintln(stderr, "steering needs a scripted run and a new journal")
			return 2
		}
		contextAllowed := options.context.MaxBytes >= 0 && (!options.context.Compact || options.context.MaxBytes > 0) &&
			(options.context.MaxBytes == 0 || scripted)
		if flags.NArg() == 0 && (scripted || provider) && (!options.candidate || options.repository != "") &&
			(!options.fileTools || (scripted && options.candidate)) && contextAllowed {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			// Let writes to a closed trace pipe fail so the run can clean up.
			pipeSignals := make(chan os.Signal, 1)
			signal.Notify(pipeSignals, syscall.SIGPIPE)
			defer signal.Stop(pipeSignals)
			return runTask(ctx, options, stdout, stderr)
		}
	}
	fmt.Fprintf(stderr, "unsupported arguments: %q\n%s", args, usage)
	return 2
}

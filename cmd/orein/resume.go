package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/owenHochwald/orein/internal/harness"
)

func resume(path string, stdout, stderr io.Writer) int {
	view, err := harness.RecoverJournal(path)
	if err == nil {
		err = json.NewEncoder(stdout).Encode(view)
	}
	if err != nil {
		fmt.Fprintln(stderr, "resume:", err)
		return 1
	}
	if view.ExitCode == nil {
		return 2
	}
	return 0
}

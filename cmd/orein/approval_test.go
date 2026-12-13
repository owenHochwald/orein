package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/owenHochwald/orein/internal/harness"
)

func TestPromptRequiresTheCurrentApprovalCode(t *testing.T) {
	const code = "4PRV2ERT"
	action := harness.Action{Command: "printf hi\n# literal \x1b", Directory: "/private/fixture"}
	for _, tc := range []struct {
		input string
		allow bool
	}{
		{"", false},
		{"yes\n", false},
		{"OLD-CODE\n" + code + "\n", false},
		{code, false},
		{code + "\n", true},
	} {
		var output bytes.Buffer
		terminal := struct {
			io.Reader
			io.Writer
		}{strings.NewReader(tc.input), &output}
		if err := promptApproval(terminal, action, code); (err == nil) != tc.allow {
			t.Errorf("approval for input %q: %v", tc.input, err)
		}
		prompt := output.String()
		if !strings.Contains(prompt, `"printf hi\n# literal \x1b"`) ||
			!strings.Contains(prompt, `"/private/fixture"`) || !strings.Contains(prompt, code) {
			t.Errorf("prompt did not display exact escaped action and code: %q", prompt)
		}
	}
}

func TestApprovalReadWaitsForInputOrCancellation(t *testing.T) {
	for _, cancelRead := range []bool{false, true} {
		t.Run(map[bool]string{false: "input", true: "cancel"}[cancelRead], func(t *testing.T) {
			var pipe [2]int
			if err := syscall.Pipe(pipe[:]); err != nil {
				t.Fatal(err)
			}
			defer syscall.Close(pipe[0])
			defer syscall.Close(pipe[1])
			if err := syscall.SetNonblock(pipe[0], true); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			type response struct {
				value byte
				err   error
			}
			done := make(chan response, 1)
			go func() {
				var buf [1]byte
				_, err := (approvalTerminal{ctx: ctx, fd: pipe[0]}).Read(buf[:])
				done <- response{buf[0], err}
			}()
			select {
			case got := <-done:
				t.Fatalf("read returned while the input was empty: %+v", got)
			case <-time.After(50 * time.Millisecond):
			}
			want := response{value: 'X'}
			if cancelRead {
				cancel()
				want = response{err: context.Canceled}
			} else if _, err := syscall.Write(pipe[1], []byte{'X'}); err != nil {
				t.Fatal(err)
			}
			got := <-done
			if got.value != want.value || !errors.Is(got.err, want.err) {
				t.Fatalf("read returned %+v, want %+v", got, want)
			}
		})
	}
}

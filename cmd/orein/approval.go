package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/owenHochwald/orein/internal/harness"
)

func foregroundTerminal(file *os.File) bool {
	var group int32
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), syscall.TIOCGPGRP, uintptr(unsafe.Pointer(&group)))
	return errno == 0 && int(group) == syscall.Getpgrp()
}

func approveOnTerminal(ctx context.Context, action harness.Action) error {
	if !foregroundTerminal(os.Stdin) {
		return errors.New("Bash requires a foreground terminal for approval")
	}
	fd, err := syscall.Open("/dev/tty", syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)

	// A different code for each request prevents queued input from approving
	// a command the operator has not yet seen.
	return promptApproval(approvalTerminal{ctx: ctx, fd: fd}, action, rand.Text()[:8])
}

// The terminal is nonblocking so cancellation also works on systems where a
// terminal read cannot use Go's file deadlines.
type approvalTerminal struct {
	ctx context.Context
	fd  int
}

func (t approvalTerminal) Read(p []byte) (int, error) {
	for {
		if cause := context.Cause(t.ctx); cause != nil {
			return 0, cause
		}
		n, err := syscall.Read(t.fd, p)
		switch {
		case err == nil && n == 0:
			return 0, io.EOF
		case !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR):
			return max(n, 0), err
		}
		select {
		case <-t.ctx.Done():
			return 0, context.Cause(t.ctx)
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (t approvalTerminal) Write(p []byte) (int, error) {
	if cause := context.Cause(t.ctx); cause != nil {
		return 0, cause
	}
	n, err := syscall.Write(t.fd, p)
	if err == nil && n != len(p) {
		return n, io.ErrShortWrite
	}
	return max(n, 0), err
}

func promptApproval(terminal io.ReadWriter, action harness.Action, code string) error {
	if _, err := fmt.Fprintf(terminal, "Approve this Bash command?\n  Command  %+q\n  Directory  %+q\nType %s to approve: ", action.Command, action.Directory, code); err != nil {
		return err
	}
	line, err := bufio.NewReader(terminal).ReadSlice('\n')
	if err != nil || strings.TrimRight(string(line), "\r\n") != code {
		return errors.New("Bash approval was not granted")
	}
	return nil
}

package harness

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProcessBoundsBothStreams(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Each stream exceeds pipe capacity as well as the capture limit.
	const command = `(head -c 262144 /dev/zero | tr '\000' 'o') &
(head -c 262144 /dev/zero | tr '\000' 'e') >&2 &
wait
printf drained > completed
exit 7`
	result, err := runProcess(ctx, dir, localEnv(dir), "/bin/bash", "-c", command)
	if err != nil || result.ExitCode != 7 {
		t.Fatalf("want ordinary nonzero exit after draining both streams: %+v, %v", result.ExitCode, err)
	}
	if !result.OutputTruncated || !result.StderrTruncated ||
		result.Output != strings.Repeat("o", outputLimit) || result.Stderr != strings.Repeat("e", outputLimit) {
		t.Fatalf("capture lengths %d and %d, truncation %t and %t", len(result.Output), len(result.Stderr), result.OutputTruncated, result.StderrTruncated)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "completed")); err != nil || string(data) != "drained" {
		t.Fatalf("command did not advance past both writers: %q, %v", data, err)
	}
}

func TestProcessCancellationStopsDescendants(t *testing.T) {
	dir := t.TempDir()
	timeout, expire := context.WithTimeout(context.Background(), 10*time.Second)
	defer expire()
	ctx, cancel := context.WithCancel(timeout)
	defer cancel()

	child := openLivenessPipe(t, dir, "child")
	grandchild := openLivenessPipe(t, dir, "grandchild")
	done := make(chan error, 1)
	go func() {
		const command = `(
  exec 3>child
  printf R >&3
  (
    exec 3>&-
    exec 4>grandchild
    printf R >&4
    : > ready
    exec sleep 20
  ) &
  wait
) &
wait`
		_, err := runProcess(ctx, dir, localEnv(dir), "/bin/bash", "-c", command)
		done <- err
	}()
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		select {
		case <-timeout.Done():
			t.Fatal("the descendant did not finish opening its pipe")
		case <-time.After(10 * time.Millisecond):
		}
	}
	for _, pipe := range []int{child, grandchild} {
		if ready, err := readLivenessPipe(timeout, pipe); err != nil || ready != 'R' {
			t.Fatalf("descendant did not signal readiness: %q, %v", ready, err)
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want cancellation, got %v", err)
		}
	case <-timeout.Done():
		t.Fatal("command did not return after cancellation")
	}
	for _, pipe := range []int{child, grandchild} {
		if _, err := readLivenessPipe(timeout, pipe); !errors.Is(err, io.EOF) {
			t.Fatalf("a descendant still held its pipe after cancellation: %v", err)
		}
	}
}

func openLivenessPipe(t *testing.T, dir, name string) int {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	return fd
}

func readLivenessPipe(ctx context.Context, fd int) (byte, error) {
	var data [1]byte
	for {
		n, err := syscall.Read(fd, data[:])
		switch {
		case err == nil && n == 0:
			return 0, io.EOF
		case !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR):
			return data[0], err
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

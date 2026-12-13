package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	outputLimit = 64 << 10 // bytes per stream
	pipeGrace   = 250 * time.Millisecond
)

func localEnv(home string) []string {
	return []string{
		"HOME=" + home, "PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1",
		"GIT_NO_REPLACE_OBJECTS=1",
	}
}

type outputCapture struct {
	data      []byte
	truncated bool
}

func (c *outputCapture) Write(p []byte) (int, error) {
	n := min(len(p), outputLimit-len(c.data))
	c.data = append(c.data, p[:n]...)
	c.truncated = c.truncated || n < len(p)
	return len(p), nil // Keep draining even after the capture limit.
}

// runProcess owns a fresh process group. A passive group leader keeps its ID
// reserved until cleanup, even if the command exits before its descendants.
func runProcess(ctx context.Context, dir string, env []string, name string, args ...string) (CommandResult, error) {
	if cause := context.Cause(ctx); cause != nil {
		return CommandResult{}, cause
	}
	read, hold, err := os.Pipe()
	if err != nil {
		return CommandResult{}, err
	}
	defer read.Close()
	defer hold.Close()

	leader := exec.Command("/bin/cat")
	leader.Dir, leader.Env, leader.Stdin = dir, env, read
	leader.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := leader.Start(); err != nil {
		return CommandResult{}, fmt.Errorf("start process group: %w", err)
	}
	group := leader.Process.Pid
	defer func() {
		_ = syscall.Kill(-group, syscall.SIGKILL)
		_ = hold.Close()
		_ = leader.Wait()
	}()

	if cause := context.Cause(ctx); cause != nil {
		return CommandResult{}, cause
	}
	var stdout, stderr outputCapture
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: group}
	cmd.WaitDelay = pipeGrace
	if err := cmd.Start(); err != nil {
		return CommandResult{}, fmt.Errorf("launch %s: %w", name, err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		if killErr := syscall.Kill(-group, syscall.SIGKILL); killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
			// Still reap the owned command if signaling the group fails.
			_ = cmd.Process.Kill()
			err = errors.Join(context.Cause(ctx), killErr)
			<-done
			return CommandResult{}, err
		}
		<-done
	}
	if cause := context.Cause(ctx); cause != nil {
		return CommandResult{}, cause
	}

	result := CommandResult{
		ExitCode: cmd.ProcessState.ExitCode(),
		Output:   string(stdout.data), Stderr: string(stderr.data),
		OutputTruncated: stdout.truncated, StderrTruncated: stderr.truncated,
	}
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || result.ExitCode < 0) {
		return result, err
	}
	return result, nil
}

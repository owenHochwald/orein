package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/owenHochwald/orein/internal/harness"
)

const traceFlushGrace = 250 * time.Millisecond

type fixtureTrace struct {
	ctx         context.Context
	encoder     *json.Encoder
	interrupted error
}

// An append still waits for its write before Run can dispatch. On cancellation
// give the sink a final chance to record the result. If it stays blocked, Run
// stops appending and the CLI can clean up before exiting.
func (t *fixtureTrace) append(event harness.Event) error {
	done := make(chan error, 1)
	go func() { done <- t.encoder.Encode(event) }()
	select {
	case err := <-done:
		return err
	case <-t.ctx.Done():
	}

	timer := time.NewTimer(traceFlushGrace)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		t.interrupted = context.Cause(t.ctx)
		return t.interrupted
	}
}

// Diagnostics run after cleanup. A blocked stderr cannot keep the CLI alive.
func writeFixtureDiagnostic(stderr io.Writer, err error) {
	done := make(chan struct{})
	go func() {
		_, _ = fmt.Fprintln(stderr, err)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(traceFlushGrace):
	}
}

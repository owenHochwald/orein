package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"syscall"
	"time"
)

const (
	openAIMaxAttempts = 3
	openAIResponseCap = 4 << 20
	openAIBackoff     = 250 * time.Millisecond
	openAIMaxBackoff  = 5 * time.Second
)

type openAIFailure struct {
	err       error
	transient bool
	retryAt   time.Duration
}

// exchange retries only the same provider request. It cannot dispatch tools or
// publish a partial turn.
func (m *openAIModel) exchange(ctx context.Context, payload []byte) ([]byte, error) {
	for attempt := 1; ; attempt++ {
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		body, failure := m.post(ctx, payload)
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		if !failure.transient || attempt >= openAIMaxAttempts {
			return body, failure.err
		}
		wait := max(openAIBackoff<<(attempt-1), failure.retryAt)
		if wait > openAIMaxBackoff {
			return nil, failure.err
		}
		if err := m.wait(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func (m *openAIModel) post(ctx context.Context, payload []byte) ([]byte, openAIFailure) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, openAIEndpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, openAIFailure{err: errors.New("could not construct the OpenAI request")}
	}
	// Rebuild the body only in our explicit retry loop.
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	if m.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.apiKey)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		// Transport errors can contain credentials or request text.
		return nil, openAIFailure{err: errors.New("OpenAI transport failed"), transient: transientOpenAIIo(err)}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, openAIStatusFailure(resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, openAIResponseCap+1))
	if err != nil {
		return nil, openAIFailure{err: errors.New("could not read the OpenAI response"), transient: transientOpenAIIo(err)}
	}
	if len(body) > openAIResponseCap {
		return nil, openAIFailure{err: errors.New("OpenAI response exceeds byte limit")}
	}
	return body, openAIFailure{}
}

func transientOpenAIIo(err error) bool {
	var netErr net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EPIPE) ||
		(errors.As(err, &netErr) && netErr.Timeout())
}

func openAIStatusFailure(resp *http.Response) openAIFailure {
	failure := openAIFailure{err: fmt.Errorf("OpenAI request failed (HTTP %d)", resp.StatusCode)}
	switch resp.StatusCode {
	case http.StatusRequestTimeout, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		failure.transient = true
	case http.StatusTooManyRequests:
		var envelope struct {
			Error struct {
				Code string `json:"code"`
				Type string `json:"type"`
			} `json:"error"`
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = json.Unmarshal(data, &envelope)
		// Quota exhaustion and rate limiting share an HTTP status.
		failure.transient = envelope.Error.Code != "insufficient_quota" && envelope.Error.Type != "insufficient_quota"
	}
	failure.retryAt = openAIRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	return failure
}

func openAIRetryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		if seconds > uint64(openAIMaxBackoff/time.Second) {
			return openAIMaxBackoff + time.Second
		}
		return time.Duration(seconds) * time.Second
	} else if errors.Is(err, strconv.ErrRange) {
		return openAIMaxBackoff + time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return date.Sub(now)
	}
	return 0
}

func waitForOpenAIRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-timer.C:
		return nil
	}
}

package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// ContextOptions limits the serialized model request independently of the
// run's turn, call, and token budgets. Zero preserves the full-history default.
type ContextOptions struct {
	MaxBytes int
	Compact  bool
}

var ErrContextWindow = fmt.Errorf("%w: context window exhausted", ErrLimit)

// ContextPins come from the host on every request. Compaction never derives
// them from model text or tool output.
type ContextPins struct {
	Limits                 Limits        `json:"limits"`
	TurnsRemaining         uint          `json:"turns_remaining"`
	CallsRemaining         uint          `json:"calls_remaining"`
	TokensRemaining        uint          `json:"tokens_remaining"`
	FixtureVerification    string        `json:"fixture_verification,omitempty"`
	BashRequiresApproval   bool          `json:"bash_requires_approval"`
	BashApprovalConfigured bool          `json:"bash_approval_configured"`
	LastCheck              *ContextCheck `json:"last_check,omitempty"`
}

type ContextCheck struct {
	CallID   string `json:"call_id"`
	ExitCode int    `json:"exit_code"`
}

// ContextSummary accounts for completed exchanges removed from the request.
// The digest chains their canonical JSON together in the original order.
type ContextSummary struct {
	Exchanges    int    `json:"exchanges"`
	Calls        int    `json:"calls"`
	Unsuccessful int    `json:"unsuccessful_results"`
	Digest       string `json:"sha256"`
}

type ContextStats struct {
	WindowBytes         int `json:"window_bytes"`
	PeakRequestBytes    int `json:"peak_request_bytes"`
	BlockedRequestBytes int `json:"blocked_request_bytes,omitempty"`
	Compactions         int `json:"compactions"`
	FoldedExchanges     int `json:"folded_exchanges"`
}

type requestHistory struct {
	options   ContextOptions
	exchanges []Exchange
	summary   ContextSummary
}

func (h *requestHistory) project(request Request, stats *ContextStats) (Request, error) {
	if stats == nil {
		request.History = cloneHistory(h.exchanges)
		return request, nil
	}
	for _, exchange := range h.exchanges {
		if !completeContextExchange(exchange) {
			return Request{}, errors.New("model context contains an incomplete exchange")
		}
	}

	summary := h.summary
	dropped := 0
	for {
		request.History = h.exchanges[dropped:]
		if summary.Exchanges > 0 {
			request.Compacted = &summary
		}
		raw, err := json.Marshal(request)
		if err != nil {
			return Request{}, fmt.Errorf("encode model context: %w", err)
		}
		if len(raw) <= h.options.MaxBytes {
			stats.PeakRequestBytes = max(stats.PeakRequestBytes, len(raw))
			if dropped > 0 {
				h.exchanges = slices.Delete(h.exchanges, 0, dropped)
				h.summary = summary
				stats.Compactions++
				stats.FoldedExchanges = summary.Exchanges
			}
			// Deletion shifts the underlying slice. Read from the current
			// projection and clone before handing control to the model.
			request.History = cloneHistory(h.exchanges)
			return request, nil
		}
		if !h.options.Compact || len(request.History) <= 1 {
			stats.BlockedRequestBytes = len(raw)
			return Request{}, fmt.Errorf("%w: %d bytes exceed %d", ErrContextWindow, len(raw), h.options.MaxBytes)
		}
		if err := summary.fold(request.History[0]); err != nil {
			return Request{}, err
		}
		dropped++
	}
}

func completeContextExchange(exchange Exchange) bool {
	if len(exchange.Turn.Calls) == 0 || len(exchange.Turn.Calls) != len(exchange.Results) {
		return false
	}
	for i, call := range exchange.Turn.Calls {
		result := exchange.Results[i]
		if result.CallID != call.ID || !matchesResult(call.Name, &result) {
			return false
		}
	}
	return true
}

func (s *ContextSummary) fold(exchange Exchange) error {
	raw, err := json.Marshal(exchange)
	if err != nil {
		return fmt.Errorf("encode completed exchange: %w", err)
	}
	s.Digest = journalDigest(append([]byte(s.Digest), raw...))
	s.Exchanges++
	s.Calls += len(exchange.Results)
	for _, result := range exchange.Results {
		if result.Error != "" || (result.Check != nil && result.Check.ExitCode != 0) ||
			(result.Bash != nil && result.Bash.ExitCode != 0) || (result.File != nil && result.File.Refusal != "") {
			s.Unsuccessful++
		}
	}
	return nil
}

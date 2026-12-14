package harness

import (
	"cmp"
	"reflect"
	"slices"
)

type EvalScore struct {
	Passed int `json:"passed"`
	Failed int `json:"failed"`
	Errors int `json:"errors"`
}

type EvalPair struct {
	Fixture    string          `json:"fixture"`
	Repeat     int             `json:"repeat"`
	Reference  int             `json:"reference_trial,omitempty"`
	Control    int             `json:"control_trial,omitempty"`
	Bash       int             `json:"bash_trial,omitempty"`
	Precise    int             `json:"precise_trial,omitempty"`
	Full       int             `json:"full_trial,omitempty"`
	Compacted  int             `json:"compacted_trial,omitempty"`
	Divergence *EvalDivergence `json:"first_trace_divergence"`
}

type EvalDivergence struct {
	Seq       int             `json:"seq"`
	Reference *evalTraceEvent `json:"reference,omitempty"`
	Control   *evalTraceEvent `json:"control,omitempty"`
	Bash      *evalTraceEvent `json:"bash,omitempty"`
	Precise   *evalTraceEvent `json:"precise,omitempty"`
	Full      *evalTraceEvent `json:"full,omitempty"`
	Compacted *evalTraceEvent `json:"compacted,omitempty"`
}

func pairEvalTrials(trials []EvalTrial) []EvalPair {
	type key struct {
		fixture string
		repeat  int
	}
	index := make(map[key]EvalPair)
	for i, trial := range trials {
		k := key{fixture: trial.Fixture, repeat: trial.Repeat}
		pair := index[k]
		pair.Fixture, pair.Repeat = k.fixture, k.repeat
		switch trial.Variant {
		case "reference":
			pair.Reference = i + 1
		case "control":
			pair.Control = i + 1
		case evalBashOnly:
			pair.Bash = i + 1
		case evalPreciseTools:
			pair.Precise = i + 1
		case evalFullContext:
			pair.Full = i + 1
		case evalCompactContext:
			pair.Compacted = i + 1
		}
		index[k] = pair
	}
	var pairs []EvalPair
	for _, pair := range index {
		if pair.Reference != 0 && pair.Control != 0 {
			pair.Divergence = firstEvalDivergence(trials[pair.Reference-1].Trace, trials[pair.Control-1].Trace)
			pairs = append(pairs, pair)
		}
		if pair.Bash != 0 && pair.Precise != 0 {
			pair.Divergence = firstEvalDivergence(trials[pair.Bash-1].Trace, trials[pair.Precise-1].Trace)
			if diff := pair.Divergence; diff != nil {
				diff.Bash, diff.Precise = diff.Reference, diff.Control
				diff.Reference, diff.Control = nil, nil
			}
			pairs = append(pairs, pair)
		}
		if pair.Full != 0 && pair.Compacted != 0 {
			pair.Divergence = firstEvalDivergence(trials[pair.Full-1].Trace, trials[pair.Compacted-1].Trace)
			if diff := pair.Divergence; diff != nil {
				diff.Full, diff.Compacted = diff.Reference, diff.Control
				diff.Reference, diff.Control = nil, nil
			}
			pairs = append(pairs, pair)
		}
	}
	slices.SortFunc(pairs, func(a, b EvalPair) int {
		if byFixture := cmp.Compare(a.Fixture, b.Fixture); byFixture != 0 {
			return byFixture
		}
		return cmp.Compare(a.Repeat, b.Repeat)
	})
	return pairs
}

func firstEvalDivergence(reference, control []evalTraceEvent) *EvalDivergence {
	for i := range max(len(reference), len(control)) {
		diff := EvalDivergence{Seq: i + 1}
		if i < len(reference) {
			diff.Reference = &reference[i]
		}
		if i < len(control) {
			diff.Control = &control[i]
		}
		if !reflect.DeepEqual(diff.Reference, diff.Control) {
			return &diff
		}
	}
	return nil
}

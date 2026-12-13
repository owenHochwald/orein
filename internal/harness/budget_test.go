package harness

import "testing"

func TestBudgetBoundaries(t *testing.T) {
	for _, limit := range []uint{0, 1, 3} {
		b := NewBudget(limit)
		for turn := uint(0); turn < limit; turn++ {
			if !b.Take() {
				t.Fatalf("limit %d refused turn %d", limit, turn+1)
			}
		}
		for i := 0; i < 2; i++ {
			if b.Take() {
				t.Fatalf("limit %d accepted a turn after exhaustion", limit)
			}
		}
	}
}

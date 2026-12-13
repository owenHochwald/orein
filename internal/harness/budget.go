package harness

// Budget bounds accepted model turns. It is owned by the run loop.
type Budget struct {
	remaining uint
}

func NewBudget(maxTurns uint) Budget {
	return Budget{remaining: maxTurns}
}

// Take reserves one turn, or reports exhaustion without changing the budget.
func (b *Budget) Take() bool {
	if b.remaining == 0 {
		return false
	}
	b.remaining--
	return true
}

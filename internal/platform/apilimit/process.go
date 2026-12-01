package apilimit

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// ProcessBudgets is a RequestBudgetStore whose counters live in this
// process's memory. It is the shared store for a metadata backend that only
// one process opens, SQLite and the in-memory stores, where the counters in
// the database were shared with nobody: charging them there took SQLite's
// one writer for every request and starved it under load (issue 2045). A
// backend that replicas share must keep its counters in the database
// instead, or each replica would grant a fresh allowance.
//
// A charge is its own unit of work, as on the PostgreSQL store: it joins no
// transaction the caller's context carries, so the caller's rollback does
// not refund it. A restart forgets the current window's counts.
type ProcessBudgets struct {
	mu   sync.Mutex
	rows map[string]processWindow
}

type processWindow struct {
	used  int64
	reset int64
}

// NewProcessBudgets returns an empty process-local budget store.
func NewProcessBudgets() *ProcessBudgets {
	return &ProcessBudgets{rows: map[string]processWindow{}}
}

// Take tests every budget and increments all or none, as RequestBudgetStore
// describes. It prunes at most 128 expired counters per call, like the SQL
// stores, so one admission's work stays bounded however many keys expire at
// once. It fails only for an invalid request, an ended context or capacity.
func (p *ProcessBudgets) Take(ctx context.Context, r BudgetRequest) (BudgetDecision, error) {
	var out BudgetDecision
	if err := r.Validate(); err != nil {
		return out, fmt.Errorf("request budget: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return out, fmt.Errorf("request budget: %w", err)
	}
	now := r.Now.UnixMicro()
	p.mu.Lock()
	defer p.mu.Unlock()
	pruned := 0
	for key, v := range p.rows {
		if pruned == 128 {
			break
		}
		if v.reset <= now {
			delete(p.rows, key)
			pruned++
		}
	}
	out.Allowed = true
	out.Balances = make([]BudgetBalance, len(r.Budgets))
	windows := make([]processWindow, len(r.Budgets))
	newKeys := 0
	for i, budget := range r.Budgets {
		v, ok := p.rows[budget.Key]
		if !ok {
			newKeys++
		}
		// A window that has not ended is kept even when this request's clock
		// computes an earlier reset, so a late request never shortens it.
		if !ok || v.reset <= now {
			v = processWindow{reset: budget.Reset.UnixMicro()}
		}
		windows[i] = v
		remaining := max(0, budget.Limit-v.used)
		out.Balances[i] = BudgetBalance{Remaining: remaining, Reset: time.UnixMicro(v.reset).UTC()}
		out.Allowed = out.Allowed && remaining > 0
	}
	if !out.Allowed {
		return out, nil
	}
	if len(p.rows)+newKeys > r.MaxKeys {
		out.Allowed = false
		return out, ErrBudgetCapacity
	}
	for i, budget := range r.Budgets {
		windows[i].used++
		p.rows[budget.Key] = windows[i]
		out.Balances[i].Remaining--
	}
	return out, nil
}

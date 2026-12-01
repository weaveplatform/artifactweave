package sql

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/apilimit"
)

// RequestBudgets returns the request budget store (decision 0043): the
// counters in this process's memory on SQLite, the request_budgets table on
// PostgreSQL (New).
func (s *Store) RequestBudgets() apilimit.RequestBudgetStore { return s.budgets }

type requestBudgets struct{ s *Store }

// Take charges r with one call of request_budget_take, the platform stream's
// PostgreSQL function, on the pool itself. The statement is its own implicit
// transaction: it joins nothing the caller's context carries, so it neither
// waits for the project authority guard that root transactions hold nor is
// refunded by a caller's rollback, and the counters it locks are released on
// the server when it ends. A charge that took them over several round trips
// from here held them while this process waited to be scheduled, and on a
// loaded host every other charge queued behind it past the deadline (issue
// 2060).
func (b requestBudgets) Take(
	ctx context.Context,
	r apilimit.BudgetRequest,
) (apilimit.BudgetDecision, error) {
	var out apilimit.BudgetDecision
	if err := r.Validate(); err != nil {
		return out, fmt.Errorf("request budget: %w", err)
	}
	keys := make([]string, len(r.Budgets))
	limits := make([]int64, len(r.Budgets))
	resets := make([]int64, len(r.Budgets))
	for i, budget := range r.Budgets {
		keys[i], limits[i], resets[i] = budget.Key, budget.Limit, budget.Reset.UnixMicro()
	}
	outcome, balances, err := b.take(ctx, keys, limits, resets, r)
	if err != nil {
		return apilimit.BudgetDecision{}, err
	}
	out.Balances = balances
	switch outcome {
	case "allowed":
		out.Allowed = true
		for i := range out.Balances {
			out.Balances[i].Remaining--
		}
	case "full":
		return out, apilimit.ErrBudgetCapacity
	}
	return out, nil
}

func (b requestBudgets) take(
	ctx context.Context, keys []string, limits, resets []int64, r apilimit.BudgetRequest,
) (string, []apilimit.BudgetBalance, error) {
	rows, err := b.s.DB().QueryContext(ctx,
		"SELECT outcome, used_before, window_end FROM request_budget_take($1, $2, $3, $4, $5)",
		keys, limits, resets, r.Now.UnixMicro(), r.MaxKeys)
	if err != nil {
		return "", nil, b.s.Wrap("charge request budget", errors.Join(err, ctx.Err()))
	}
	defer func() { _ = rows.Close() }()
	var outcome string
	balances := make([]apilimit.BudgetBalance, 0, len(keys))
	for rows.Next() {
		var used, reset int64
		if err := rows.Scan(&outcome, &used, &reset); err != nil {
			return "", nil, b.s.Wrap("charge request budget", err)
		}
		balances = append(balances, apilimit.BudgetBalance{
			Remaining: max(0, limits[len(balances)]-used),
			Reset:     time.UnixMicro(reset).UTC(),
		})
	}
	if err := rows.Err(); err != nil {
		return "", nil, b.s.Wrap("charge request budget", errors.Join(err, ctx.Err()))
	}
	return outcome, balances, nil
}

package inmem

import "github.com/weaveplatform/artifactweave/internal/platform/apilimit"

// RequestBudgets returns the request budget store (decision 0043): process
// memory, since nothing outside this process can reach an in-memory store.
// It joins no transaction, as the SQL stores' charges do not.
func (s *Store) RequestBudgets() apilimit.RequestBudgetStore { return s.budgets }

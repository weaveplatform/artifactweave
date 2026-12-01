package tx

import "context"

// ScopedKey marks a context key whose value belongs to one transaction: the
// key a unit of work binds its open transaction to, and the before-commit
// queue. WithoutTx hides every value stored under such a key.
type ScopedKey interface {
	TransactionScoped()
}

// WithoutTx returns ctx without the transaction it carries, keeping its
// other values (request ID, principal, logger attributes) and its
// cancellation. A store call made with it runs on the pool as a statement of
// its own, and a Tx begun with it is a new root transaction.
//
// It is for work that outlives the transaction ctx is inside, such as a
// goroutine that records an outcome after its caller has returned: with ctx
// itself, a SQL store call would join a transaction that has since
// committed and fail with sql.ErrTxDone, and an in-memory one would skip the
// store's gate and race its other callers (issue 2068). context.WithoutCancel
// alone keeps the transaction.
func WithoutTx(ctx context.Context) context.Context { return detached{ctx} }

// detached hides only the values ctx held when it was detached: a value a
// later context.WithValue adds, such as a new transaction begun with it, is
// found before Value is asked.
type detached struct{ context.Context }

func (d detached) Value(key any) any {
	if _, ok := key.(ScopedKey); ok {
		return nil
	}
	return d.Context.Value(key)
}

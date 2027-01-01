package tx

import (
	"context"
	"errors"
)

// ErrReadOnly reports a write, or a transaction that could write, attempted
// with the context ReadTx gave its function.
var ErrReadOnly = errors.New("tx: write refused in a read-only transaction")

// ReadRunner runs a unit of work that only reads. It is apart from Runner
// because few callers need it and most implementations of Runner have no
// cheaper way to read.
type ReadRunner interface {
	// ReadTx runs fn with a context whose store calls all read one state of
	// the store: the state at fn's first read, or a later one that no other
	// transaction can change before fn returns. Called inside a transaction
	// of the same store it joins it, so fn reads that transaction's own
	// writes, and what the transaction holds stays held until it ends.
	//
	// fn must not write. A nested Tx fails with ErrReadOnly, and so does a
	// statement run through the SQL stores' Exec helpers; a nested ReadTx
	// joins. Not every write can be told from a read, so these are not refused
	// with ErrReadOnly:
	//
	//   - In memory a write made through Do returns nil. A root ReadTx undoes it
	//     when fn ends; joined to a transaction it stays, as that transaction's.
	//   - A query that writes and returns rows, such as INSERT ... RETURNING
	//     through Q, fails with the driver's own error in a root ReadTx on
	//     SQLite. On PostgreSQL, or joined to a transaction on SQLite, it runs
	//     and commits with the transaction.
	//
	// An error fn returns is returned as Runner's Tx returns it, and fails the
	// joined transaction under the same rules.
	ReadTx(ctx context.Context, fn func(ctx context.Context) error) error
}

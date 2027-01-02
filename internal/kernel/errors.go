package kernel

import "errors"

// Sentinel errors. Implementations wrap them; callers test with errors.Is.
var (
	// ErrNotFound reports that a keyed record does not exist.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict reports a create that collides with an existing key, or a
	// change that would break a uniqueness rule.
	ErrConflict = errors.New("store: conflict")
	// ErrInvalidCursor reports a malformed pagination cursor.
	ErrInvalidCursor = errors.New("store: invalid cursor")
	// ErrInvalid reports a record the store cannot hold as given, for
	// example an item path that does not split into parent and name.
	ErrInvalid = errors.New("store: invalid record")
	// ErrStore marks a failure of the store itself, a statement the
	// database failed to run, beside the driver's own error, so a caller
	// can tell it from a verdict on the record (ErrNotFound, ErrConflict,
	// ErrInvalid) and from a refusal by its own code. Its text is never
	// shown: an error that carries it reads as the driver's.
	ErrStore = errors.New("store: failure")
	// ErrStoreBusy marks a store that refused because other work held it for
	// as long as the store waits. The same call can succeed a moment later.
	// A failed statement carries ErrStore beside it; a transaction that could
	// not begin or commit does not.
	// Like ErrStore its text is never shown.
	ErrStoreBusy = errors.New("store: busy")
)

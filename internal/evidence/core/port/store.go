package port

import (
	"context"
	"strconv"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// Store is the part of the metadata store the evidence module uses: its
// records, with the shared unit of work (tx.Runner), and the platform's
// module event stream, on which later tickets stage the module's events in
// the transaction of the write they describe.
type Store interface {
	tx.Runner
	EvidenceRecords() EvidenceStore
	Events() outbox.EventStore
}

// EvidenceStore stores evidence records with their verdicts and
// attachments. It checks no permission: core/authority and core/reader do.
type EvidenceStore interface {
	// Create stores e with its verdict and attachments. kernel.ErrConflict
	// for a stored id.
	Create(ctx context.Context, e evidenceapi.Evidence) error
	// ByID returns the record, revoked or not; the caller decides.
	// kernel.ErrNotFound for an unknown id.
	ByID(ctx context.Context, id string) (evidenceapi.Evidence, error)
	// Search returns one page of the records q selects, newest first, then
	// by id, ascending, and the cursor of the next page, "" after the last.
	Search(ctx context.Context, q evidenceapi.Query, p kernel.Page) ([]evidenceapi.Evidence, string, error)
	// Revoke records who revoked the record and when. Revoking a revoked
	// record keeps the first time and name and is no error.
	// kernel.ErrNotFound for an unknown id.
	Revoke(ctx context.Context, id, by string, at time.Time) error
	// Delete removes the record with its verdict and attachments.
	// kernel.ErrNotFound for an unknown id.
	Delete(ctx context.Context, id string) error
}

// Cursor returns the cursor that continues Search after e. It is here, not
// in an adapter, because the reader builds one too: it stops a page at a
// record of its own choosing, after skipping those the caller may not read.
func Cursor(e evidenceapi.Evidence) string {
	return kernel.Cursor(strconv.FormatInt(e.CreatedAt.UnixMicro(), 10), e.ID)
}

// After decodes the position p continues after: the creation time, in Unix
// microseconds, and the id of the last record of the page before. ok is
// false for the first page. A cursor that is not Cursor's answers
// kernel.ErrInvalidCursor.
func After(p kernel.Page) (created int64, id string, ok bool, err error) {
	parts, err := p.Key(2)
	if err != nil || parts == nil {
		return 0, "", false, err //nolint:wrapcheck // already a kernel sentinel
	}
	created, perr := strconv.ParseInt(parts[0], 10, 64)
	if perr != nil {
		return 0, "", false, kernel.ErrInvalidCursor
	}
	return created, parts[1], true, nil
}

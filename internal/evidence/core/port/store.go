package port

import (
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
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
	// Search returns one page of the records q selects, in q.Order, and the
	// cursor of the next page, "" after the last. Cursor gives the cursor
	// of any record of the page. An order that is not Valid is
	// kernel.ErrInvalid; a cursor of another order kernel.ErrInvalidCursor.
	Search(ctx context.Context, q evidenceapi.Query, p kernel.Page) ([]evidenceapi.Evidence, string, error)
	// Revoke records who revoked the record and when. Revoking a revoked
	// record keeps the first time and name and is no error.
	// kernel.ErrNotFound for an unknown id.
	Revoke(ctx context.Context, id, by string, at time.Time) error
	// Reactivate clears the record's revocation and replaces its verdict
	// with v: the one change of a stored verdict, made when the revoked
	// document is uploaded again and judged again (P23 ruling R6).
	// kernel.ErrNotFound for an unknown id; kernel.ErrConflict for a
	// record that is not revoked, whose verdict nothing replaces.
	Reactivate(ctx context.Context, id string, v evidenceapi.Verdict) error
	// Delete removes the record with its verdict and attachments.
	// kernel.ErrNotFound for an unknown id.
	Delete(ctx context.Context, id string) error
}

// Field is o's field, with the zero Order's spelled out.
func Field(o evidenceapi.Order) evidenceapi.OrderField {
	if o.Field == "" {
		return evidenceapi.OrderCreatedAt
	}
	return o.Field
}

// Numeric reports whether o orders by a number, the creation time or
// verified, and not by text.
func Numeric(o evidenceapi.Order) bool {
	f := Field(o)
	return f == evidenceapi.OrderCreatedAt || f == evidenceapi.OrderVerified
}

// Number is the number e is ordered by under a Numeric o: the creation
// time in Unix microseconds, or 1 for verified evidence and 0 for the rest.
func Number(o evidenceapi.Order, e evidenceapi.Evidence) int64 {
	if Field(o) == evidenceapi.OrderVerified {
		if e.Verdict.Verified() {
			return 1
		}
		return 0
	}
	return e.CreatedAt.UnixMicro()
}

// Text is the text e is ordered by under an o that is not Numeric.
func Text(o evidenceapi.Order, e evidenceapi.Evidence) string {
	switch Field(o) {
	case evidenceapi.OrderName:
		return e.Name
	case evidenceapi.OrderPredicateCategory:
		return e.PredicateCategory
	default:
		return e.PredicateType
	}
}

// Compare orders a and b as o does: by its field in its direction, text
// byte by byte, then by id, ascending.
func Compare(o evidenceapi.Order, a, b evidenceapi.Evidence) int {
	var c int
	if Numeric(o) {
		c = cmp.Compare(Number(o, a), Number(o, b))
	} else {
		c = cmp.Compare(Text(o, a), Text(o, b))
	}
	if !o.Ascending {
		c = -c
	}
	return cmp.Or(c, cmp.Compare(a.ID, b.ID))
}

// tag names an order in a cursor, so a cursor continues only the order it
// was made in.
func tag(o evidenceapi.Order) string {
	if o.Ascending {
		return string(Field(o)) + "+"
	}
	return string(Field(o)) + "-"
}

// Cursor returns the cursor that continues Search in o after e. It is
// here, not in an adapter, because the reader builds one too: it stops a
// page at a record of its own choosing, after skipping those the caller
// may not read, and gives every record it returns its own.
//
// Text is carried in base64, since a predicate type is the client's and
// may hold the byte that separates a cursor's parts.
func Cursor(o evidenceapi.Order, e evidenceapi.Evidence) string {
	key := strconv.FormatInt(Number(o, e), 10)
	if !Numeric(o) {
		key = base64.RawURLEncoding.EncodeToString([]byte(Text(o, e)))
	}
	return kernel.Cursor(tag(o), key, e.ID)
}

// Position is where a page continues: after the record with this value of
// the order's field and this id.
type Position struct {
	Number int64  // for a Numeric order
	Text   string // for any other
	ID     string
}

// Beyond reports whether e comes after the position in o.
func (p Position) Beyond(o evidenceapi.Order, e evidenceapi.Evidence) bool {
	var c int
	if Numeric(o) {
		c = cmp.Compare(Number(o, e), p.Number)
	} else {
		c = cmp.Compare(Text(o, e), p.Text)
	}
	if !o.Ascending {
		c = -c
	}
	return c > 0 || c == 0 && e.ID > p.ID
}

// After decodes the position p continues after in o. ok is false for the
// first page. An order that is not Valid answers kernel.ErrInvalid; a
// cursor that is not Cursor's, or was made in another order, answers
// kernel.ErrInvalidCursor.
func After(p kernel.Page, o evidenceapi.Order) (pos Position, ok bool, err error) {
	if !o.Valid() {
		return Position{}, false, fmt.Errorf("%w: evidence cannot be ordered by %q", kernel.ErrInvalid, o.Field)
	}
	parts, err := p.Key(3)
	if err != nil || parts == nil {
		return Position{}, false, err //nolint:wrapcheck // already a kernel sentinel
	}
	if parts[0] != tag(o) {
		return Position{}, false, fmt.Errorf("%w: the cursor is of another order", kernel.ErrInvalidCursor)
	}
	pos.ID = parts[2]
	if Numeric(o) {
		if pos.Number, err = strconv.ParseInt(parts[1], 10, 64); err != nil {
			return Position{}, false, kernel.ErrInvalidCursor
		}
		return pos, true, nil
	}
	text, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Position{}, false, kernel.ErrInvalidCursor
	}
	pos.Text = string(text)
	return pos, true, nil
}

// SubjectFolder and SubjectFile split a subject's path into the folder a
// search's Folder is compared with, "" at the repository's root, and the
// file name its Name is compared with. The adapters store or derive both
// by this rule.
func SubjectFolder(path string) string {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[:i]
	}
	return ""
}

// SubjectFile is the last segment of a subject's path.
func SubjectFile(path string) string {
	return path[strings.LastIndexByte(path, '/')+1:]
}

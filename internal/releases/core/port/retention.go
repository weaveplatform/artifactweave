package port

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// Direction is a sort direction as the retention operations spell it.
type Direction string

// Sort directions.
const (
	Ascending  Direction = "asc"
	Descending Direction = "desc"
)

// AuditOrder is a field the retention audit is ordered by.
type AuditOrder string

// Audit orders, the spec's order_by values. Every order breaks ties by the
// entry's time and then by insertion, in the same direction.
const (
	AuditByBundleName    AuditOrder = "bundle_name"
	AuditByBundleVersion AuditOrder = "bundle_version"
	AuditByOperation     AuditOrder = "operation"
	AuditByCreated       AuditOrder = "created"
	AuditByCreatedBy     AuditOrder = "created_by"
)

// AuditQuery selects one window of the retention audit.
type AuditQuery struct {
	// Offset is how many entries come before the window; negative is
	// kernel.ErrInvalid.
	Offset int
	// Limit bounds the window: kernel.DefaultLimit (the spec's 100) when
	// zero or negative, capped at kernel.MaxLimit.
	Limit int
	// OrderBy defaults to AuditByCreated.
	OrderBy AuditOrder
	// Direction defaults to Descending, newest first.
	Direction Direction
}

// window applies the default and maximum limit and refuses a negative
// offset, as BundlePage.Normalize does.
func window(offset, limit int) (int, error) {
	p, err := BundlePage{Offset: offset, Limit: limit}.Normalize()
	return p.Limit, err
}

// Normalize applies the defaults and refuses an unknown order or direction
// and a negative offset, as every store's AuditPage does.
func (q AuditQuery) Normalize() (AuditQuery, error) {
	var err error
	if q.Limit, err = window(q.Offset, q.Limit); err != nil {
		return q, err
	}
	switch q.OrderBy {
	case "":
		q.OrderBy = AuditByCreated
	case AuditByBundleName, AuditByBundleVersion, AuditByOperation, AuditByCreated, AuditByCreatedBy:
	default:
		return q, fmt.Errorf("audit order %q: %w", q.OrderBy, kernel.ErrInvalid)
	}
	if q.Direction == "" {
		q.Direction = Descending
	}
	return q, validDirection(q.Direction)
}

func validDirection(d Direction) error {
	if d != Ascending && d != Descending {
		return fmt.Errorf("sort direction %q: %w", d, kernel.ErrInvalid)
	}
	return nil
}

// CandidateOrder is a field the retention report is ordered by.
type CandidateOrder string

// Candidate orders, the spec's order_by values. Ties break by the
// version's time, then name, then version, in the same direction.
const (
	CandidatesByBundleName    CandidateOrder = "bundle_name"
	CandidatesByBundleVersion CandidateOrder = "bundle_version"
	CandidatesByTime          CandidateOrder = "distribution_time"
	CandidatesByKeep          CandidateOrder = "keep"
)

// CandidateQuery selects the bundle versions retention would delete, the
// union of its two rules, and one window of them. With both rules off it
// selects nothing.
type CandidateQuery struct {
	// KeepNewest, when positive, selects every version after the newest
	// KeepNewest of its bundle name. Versions rank newest first by Created
	// and then by version, the order Latest reads, and every version,
	// a kept one too, takes its place in the ranking.
	KeepNewest int
	// Before, when set, selects every version created before it.
	Before time.Time
	// IncludeKeep lists kept versions too; otherwise they are left out.
	IncludeKeep bool
	// Pattern matches the bundle name or the version, ignoring ASCII case,
	// with '*' matching any run of characters; empty means "*".
	Pattern string
	// OrderBy defaults to CandidatesByTime.
	OrderBy CandidateOrder
	// Direction defaults to Ascending, oldest first.
	Direction Direction
	// Offset and Limit window the result as AuditQuery's do.
	Offset, Limit int
}

// Normalize applies the defaults and refuses an unknown order or direction
// and a negative offset, as every store's Candidates does.
func (q CandidateQuery) Normalize() (CandidateQuery, error) {
	var err error
	if q.Limit, err = window(q.Offset, q.Limit); err != nil {
		return q, err
	}
	switch q.OrderBy {
	case "":
		q.OrderBy = CandidatesByTime
	case CandidatesByBundleName, CandidatesByBundleVersion, CandidatesByTime, CandidatesByKeep:
	default:
		return q, fmt.Errorf("candidate order %q: %w", q.OrderBy, kernel.ErrInvalid)
	}
	if q.Direction == "" {
		q.Direction = Ascending
	}
	if q.Pattern == "" {
		q.Pattern = "*"
	}
	return q, validDirection(q.Direction)
}

// Off reports whether both rules are off, so that nothing is selected.
func (q CandidateQuery) Off() bool { return q.KeepNewest <= 0 && q.Before.IsZero() }

// Selects reports whether a version is a candidate: rank is its 1-based
// place among its name's versions, newest first, and created its time.
func (q CandidateQuery) Selects(rank int, created time.Time) bool {
	return q.KeepNewest > 0 && rank > q.KeepNewest || !q.Before.IsZero() && created.Before(q.Before)
}

// Lists reports whether a selected version is listed: it matches the
// pattern, and is not kept unless IncludeKeep.
func (q CandidateQuery) Lists(c model.RetentionCandidate) bool {
	return (q.IncludeKeep || !c.Keep) && MatchPattern(q.Pattern, c.BundleName, c.BundleVersion)
}

// FoldASCII lowercases the ASCII letters of s and nothing else, the case
// folding SQLite's and PostgreSQL's LOWER apply to the "C" collation the
// bundle columns use, so that every store matches the same versions.
func FoldASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// MatchPattern reports whether pattern matches the bundle name or the
// version, whole, ignoring ASCII case, with '*' matching any run of
// characters, an empty one included.
func MatchPattern(pattern, name, version string) bool {
	parts := strings.Split(FoldASCII(pattern), "*")
	return glob(parts, FoldASCII(name)) || glob(parts, FoldASCII(version))
}

// glob matches s against the literal parts a pattern's stars separate.
func glob(parts []string, s string) bool {
	if len(parts) == 1 {
		return s == parts[0]
	}
	head, tail := parts[0], parts[len(parts)-1]
	if len(s) < len(head)+len(tail) || !strings.HasPrefix(s, head) || !strings.HasSuffix(s, tail) {
		return false
	}
	s = s[len(head) : len(s)-len(tail)]
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(s, mid)
		if i < 0 {
			return false
		}
		s = s[i+len(mid):]
	}
	return true
}

// newestFirst is the ranking order within a bundle name: Created
// descending, then version ascending, as List and Latest order versions.
func newestFirst(x, y model.RetentionCandidate) int {
	return cmp.Or(y.Created.Compare(x.Created), strings.Compare(x.BundleVersion, y.BundleVersion))
}

// compareCandidates orders candidates ascending by o and its tie-breaks.
func compareCandidates(o CandidateOrder) func(x, y model.RetentionCandidate) int {
	byKeep := func(x, y model.RetentionCandidate) int {
		if x.Keep == y.Keep {
			return 0
		}
		if y.Keep {
			return -1
		}
		return 1
	}
	return func(x, y model.RetentionCandidate) int {
		name := strings.Compare(x.BundleName, y.BundleName)
		version := strings.Compare(x.BundleVersion, y.BundleVersion)
		at := x.Created.Compare(y.Created)
		switch o {
		case CandidatesByBundleName:
			return cmp.Or(name, version)
		case CandidatesByBundleVersion:
			return cmp.Or(version, name)
		case CandidatesByKeep:
			return cmp.Or(byKeep(x, y), at, name, version)
		default:
			return cmp.Or(at, name, version)
		}
	}
}

// SelectCandidates is Candidates over history, every stored version with
// its keep mark: the window of the selected versions the query lists, and
// how many it lists in all. It is the contract the SQL store's query
// implements and the in-memory store runs.
func SelectCandidates(
	history []model.RetentionCandidate, q CandidateQuery,
) ([]model.RetentionCandidate, int, error) {
	q, err := q.Normalize()
	if err != nil || q.Off() {
		return nil, 0, err
	}
	byName := map[string][]model.RetentionCandidate{}
	for _, c := range history {
		byName[c.BundleName] = append(byName[c.BundleName], c)
	}
	var listed []model.RetentionCandidate
	for _, versions := range byName {
		slices.SortFunc(versions, newestFirst)
		for i, c := range versions {
			if q.Selects(i+1, c.Created) && q.Lists(c) {
				listed = append(listed, c)
			}
		}
	}
	order := compareCandidates(q.OrderBy)
	slices.SortFunc(listed, func(x, y model.RetentionCandidate) int {
		if q.Direction == Descending {
			return order(y, x)
		}
		return order(x, y)
	})
	total := len(listed)
	listed = listed[min(q.Offset, total):]
	return listed[:min(q.Limit, len(listed))], total, nil
}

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

// MatchTag reports whether tag matches one of patterns: a pattern is a tag,
// matched exactly, or the start of one followed by "*", which matches every
// tag that begins so and never a version without a tag. Both stores filter
// a version list's Tags with it, or with SQL that selects the same rows.
func MatchTag(patterns []string, tag string) bool {
	for _, p := range patterns {
		prefix, wild := strings.CutSuffix(p, "*")
		if wild && tag != "" && strings.HasPrefix(tag, prefix) || !wild && tag == p {
			return true
		}
	}
	return false
}

// semver is a version that follows Semantic Versioning 2.0.0: its three
// numbers as written, and its pre-release identifiers. Build metadata has
// no part in precedence and is not kept.
type semver struct {
	core [3]string
	pre  []string
}

func numeric(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// identifiers reports whether s is a dot-separated list of the identifiers
// of a pre-release (strict, where a number has no leading zero) or of build
// metadata.
func identifiers(s string, strict bool) bool {
	for id := range strings.SplitSeq(s, ".") {
		if id == "" || strings.Trim(id, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz-") != "" {
			return false
		}
		if strict && numeric(id) && len(id) > 1 && id[0] == '0' {
			return false
		}
	}
	return true
}

func parseSemver(s string) (semver, bool) {
	var v semver
	rest, build, hasBuild := strings.Cut(s, "+")
	if hasBuild && !identifiers(build, false) {
		return v, false
	}
	core, pre, hasPre := strings.Cut(rest, "-")
	if hasPre {
		if !identifiers(pre, true) {
			return v, false
		}
		v.pre = strings.Split(pre, ".")
	}
	parts := strings.Split(core, ".")
	if len(parts) != len(v.core) {
		return v, false
	}
	for i, p := range parts {
		if !numeric(p) || len(p) > 1 && p[0] == '0' {
			return v, false
		}
		v.core[i] = p
	}
	return v, true
}

// compareNumbers compares two numbers written without a leading zero. They
// are compared as text so that no length overflows.
func compareNumbers(a, b string) int {
	return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
}

// precedence is the order Semantic Versioning gives two versions.
func (v semver) precedence(o semver) int {
	for i := range v.core {
		if c := compareNumbers(v.core[i], o.core[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(v.pre) == 0 && len(o.pre) == 0:
		return 0
	case len(v.pre) == 0:
		return 1
	case len(o.pre) == 0:
		return -1
	}
	for i := 0; i < len(v.pre) && i < len(o.pre); i++ {
		a, b := v.pre[i], o.pre[i]
		var c int
		switch an, bn := numeric(a), numeric(b); {
		case an && bn:
			c = compareNumbers(a, b)
		case an:
			c = -1
		case bn:
			c = 1
		default:
			c = strings.Compare(a, b)
		}
		if c != 0 {
			return c
		}
	}
	return cmp.Compare(len(v.pre), len(o.pre))
}

// SortSemver orders vs as OrderSemver does: the semantic versions by
// precedence, descending unless asc, and after them, in both directions,
// the versions that are not semantic ones, as text in the same direction.
// Ties fall back on name and then version, ascending.
func SortSemver(vs []model.Version, asc bool) {
	directed := func(c int) int {
		if asc {
			return c
		}
		return -c
	}
	slices.SortStableFunc(vs, func(a, b model.Version) int {
		sa, oka := parseSemver(a.Key.Version)
		sb, okb := parseSemver(b.Key.Version)
		var c int
		switch {
		case oka && okb:
			c = directed(sa.precedence(sb))
		case oka:
			return -1
		case okb:
			return 1
		default:
			c = directed(strings.Compare(a.Key.Version, b.Key.Version))
		}
		return cmp.Or(c, strings.Compare(a.Key.Name, b.Key.Name), strings.Compare(a.Key.Version, b.Key.Version))
	})
}

// The events a group list's time range applies to. Each names the time of
// a version it is read from: EventCreated its creation, EventUpdated and
// EventFinalized its last update, EventPromoted its current promotion.
// EventDistributed selects nothing: no version records a distribution time.
const (
	EventCreated     = "CREATED"
	EventUpdated     = "UPDATED"
	EventFinalized   = "FINALIZED"
	EventPromoted    = "PROMOTED"
	EventDistributed = "DISTRIBUTED"
)

// OrderLatestVersion orders a group list by each name's latest version, as
// text. The list also takes OrderCreated, the creation time of that
// version and the default, and OrderName. Each sorts descending unless the
// query asks for ascending, and ties fall back on the name, ascending.
const OrderLatestVersion = "release_bundle_version_latest"

// GroupQuery selects and orders the bundle names of one storing repository.
type GroupQuery struct {
	Repository string // required
	// Prefix keeps the names that start with it, with regard to case, as
	// captured.
	Prefix string
	// From and To bound, inclusively, the time of Event; a zero time does
	// not bound. With a bound or an Event, a name is kept when one of its
	// versions has that event in the range. Event is EventCreated when it is
	// empty and a bound is set.
	From, To time.Time
	Event    string
	OrderBy  string // OrderCreated when empty
	Asc      bool
	// Allowed keeps the names it accepts; nil keeps all. It is applied
	// before the names are counted and the window is cut, for the reason
	// VersionQuery.Allowed gives.
	Allowed func(name string) bool
	Window
}

// Normalize applies the default order and event, and refuses a query
// without a repository, with an order or an event the list does not have,
// or with a window Check refuses, as every store's Groups does.
func (q GroupQuery) Normalize() (GroupQuery, error) {
	if q.Repository == "" {
		return q, fmt.Errorf("group list without a repository: %w", kernel.ErrInvalid)
	}
	switch q.OrderBy {
	case "":
		q.OrderBy = OrderCreated
	case OrderCreated, OrderName, OrderLatestVersion:
	default:
		return q, fmt.Errorf("group list order %q: %w", q.OrderBy, kernel.ErrInvalid)
	}
	switch q.Event {
	case "":
		if !q.From.IsZero() || !q.To.IsZero() {
			q.Event = EventCreated
		}
	case EventCreated, EventUpdated, EventFinalized, EventPromoted, EventDistributed:
	default:
		return q, fmt.Errorf("group list event %q: %w", q.Event, kernel.ErrInvalid)
	}
	q.From, q.To = model.Millis(q.From), model.Millis(q.To)
	return q, q.Check()
}

// EventTime returns the time of the query's event on v and whether v has
// one. The query has been normalized.
func (q GroupQuery) EventTime(v model.Version) (time.Time, bool) {
	switch q.Event {
	case EventCreated:
		return v.Created, true
	case EventUpdated, EventFinalized:
		return v.Updated, true
	case EventPromoted:
		return v.CurrentPromotion, !v.CurrentPromotion.IsZero()
	default:
		return time.Time{}, false
	}
}

// InRange reports whether at is within the query's bounds.
func (q GroupQuery) InRange(at time.Time) bool {
	return (q.From.IsZero() || !at.Before(q.From)) && (q.To.IsZero() || !at.After(q.To))
}

// Select returns the window of groups that the normalized query selects,
// in its order, and how many it selects in all. groups is every name of
// the repository that passed the query's event range; Select applies
// Prefix and Allowed, which no store can ask of its engine, and so both
// stores cut the same window.
func (q GroupQuery) Select(groups []model.VersionGroup) ([]model.VersionGroup, int) {
	kept := make([]model.VersionGroup, 0, len(groups))
	for _, g := range groups {
		if !strings.HasPrefix(g.Name, q.Prefix) {
			continue
		}
		if q.Allowed != nil && !q.Allowed(g.Name) {
			continue
		}
		kept = append(kept, g)
	}
	slices.SortFunc(kept, func(a, b model.VersionGroup) int {
		var c int
		switch q.OrderBy {
		case OrderName:
			c = strings.Compare(a.Name, b.Name)
		case OrderLatestVersion:
			c = strings.Compare(a.LatestVersion, b.LatestVersion)
		default:
			c = a.Created.Compare(b.Created)
		}
		if !q.Asc {
			c = -c
		}
		return cmp.Or(c, strings.Compare(a.Name, b.Name))
	})
	from := min(q.Offset, len(kept))
	to := min(from+q.Limit, len(kept))
	return slices.Clone(kept[from:to]), len(kept)
}

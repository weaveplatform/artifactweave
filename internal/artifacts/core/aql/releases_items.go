package aql

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// An items query may name the release artifacts at an item's path and
// their version, release_artifact.<field> and release_artifact.release.<field>,
// in its criteria and its include (itemReleaseSteps). The item store's SQL
// cannot join the release rows, which are the releases module's, so the
// caller reads them first (LoadReleases) and BindReleases rewrites the
// criteria into ones on the items alone; Nest takes the same corpus
// (Nesting.Releases) for the include.

// MaxReleaseBindings bounds the release artifact paths BindReleases writes
// into one query. Each path is a bound value of the statement it compiles
// to, and SQLite allows at most 32766 of those.
const MaxReleaseBindings = 10000

// ReachesReleases reports whether q, an items query, names a release
// domain in its criteria or its include.
func (q *Query) ReachesReleases() bool {
	return q.Domain == DomainItems && q.reachesRel(relReleaseArtifact)
}

// ReleasePathError is the refusal of an items query that names a release
// domain where the release rows cannot be read: the error, and the text,
// Parse returned before items queries reached them.
func (q *Query) ReleasePathError() error {
	key := "release_artifact"
	if a := q.releaseAtoms(); len(a) > 0 {
		key = a[0].Path + "." + a[0].Field
	}
	return fmt.Errorf("%w: field %q (a domain items do not relate to)", ErrUnsupported, key)
}

// releaseAtoms are the criteria of q's Joined on a release row, in order.
func (q *Query) releaseAtoms() []*PathCriterion {
	j := q.joined()
	if j == nil {
		return nil
	}
	var out []*PathCriterion
	var walk func(Node)
	walk = func(n Node) {
		switch n := n.(type) {
		case And:
			for _, c := range n {
				walk(c)
			}
		case Or:
			for _, c := range n {
				walk(c)
			}
		case *PathCriterion:
			if n.rel.isRelease() {
				out = append(out, n)
			}
		}
	}
	walk(j.Criteria)
	return out
}

// joined is the Joined of q's root, nil when it has none.
func (q *Query) joined() *Joined {
	root, _ := q.Criteria.(And)
	for _, n := range root {
		if j, ok := n.(*Joined); ok {
			return j
		}
	}
	return nil
}

// BindReleases returns q, an items query, with its criteria on release
// rows replaced by criteria on the items alone, given c, the corpus
// LoadReleases read for q, at the clock now. q itself is unchanged, so its
// include still nests the release rows its criteria select.
//
// A release artifact is linked to the item at its path. As for any
// relation path, an item matches when one of its release artifacts, or the
// null row when it has none, satisfies the criteria. AQL criteria are
// $and and $or of comparisons, and no comparison holds on the null row, so
// an item matches when the criteria hold with every release comparison
// false, or when it is at the path of an artifact on which they hold with
// that artifact's answers. BindReleases groups the artifacts by those
// answers, writes the criteria once per group with the answers in place,
// and requires the item to be at one of the group's paths. The rest of the
// criteria, build paths included, stay as they were in one Joined, so they
// still meet one combination of rows.
func (q *Query) BindReleases(c *Corpus, now time.Time) (*Query, error) {
	atoms := q.releaseAtoms()
	if len(atoms) == 0 {
		return q, nil
	}
	if len(atoms) > 64 {
		return nil, fmt.Errorf("%w: more than 64 criteria on release rows", ErrInvalid)
	}
	j := q.joined()
	groups := map[uint64][]string{}
	seen := map[uint64]map[string]bool{}
	total := 0
	for _, rec := range c.releases {
		version := &row{rel: relRelease, release: rec}
		for _, art := range rec.artifactRows() {
			var answers uint64
			for k, a := range atoms {
				r := art
				if a.rel == relRelease {
					r = version
				}
				if a.match(r, now) {
					answers |= 1 << k
				}
			}
			at := rec.artifacts[art.art].Path
			if seen[answers] == nil {
				seen[answers] = map[string]bool{}
			}
			if seen[answers][at] {
				continue
			}
			seen[answers][at] = true
			groups[answers] = append(groups[answers], at)
			total++
		}
	}
	if total > MaxReleaseBindings {
		return nil, fmt.Errorf("%w: the query reaches %d release artifact paths, more than %d",
			ErrInvalid, total, MaxReleaseBindings)
	}
	answer := func(set uint64) func(*PathCriterion) (bool, bool) {
		return func(p *PathCriterion) (bool, bool) {
			k := slices.Index(atoms, p)
			if k < 0 {
				return false, false
			}
			return set&(1<<k) != 0, true
		}
	}
	// With every release comparison false the criteria are never the
	// constant true: a Joined conjunct names a path, so it keeps a
	// comparison or is false.
	var alts Or
	if none, isConst, _ := substitute(j.Criteria, answer(0)); !isConst {
		alts = append(alts, none)
	}
	for _, set := range slices.Sorted(maps.Keys(groups)) {
		n, isConst, value := substitute(j.Criteria, answer(set))
		if isConst && !value {
			continue
		}
		at := itemsAtPaths(groups[set])
		if at == nil {
			continue
		}
		if isConst {
			alts = append(alts, at)
			continue
		}
		alts = append(alts, And{at, n})
	}
	if len(alts) == 1 {
		return q.withJoined(alts[0]), nil
	}
	return q.withJoined(alts), nil
}

// withJoined is a copy of q whose root's Joined is replaced by crit: in a
// Joined when crit still names a path, and among the root's own criteria
// when it names none.
func (q *Query) withJoined(crit Node) *Query {
	root := q.Criteria.(And) //nolint:forcetypeassert // releaseAtoms found a Joined in it
	out := make(And, 0, len(root))
	for _, n := range root {
		if _, ok := n.(*Joined); !ok {
			out = append(out, n)
		}
	}
	if reaches(crit) {
		out = append(out, &Joined{Criteria: And{crit}})
	} else {
		out = append(out, crit)
	}
	bound := *q
	bound.Criteria = out
	return &bound
}

// substitute writes n with the release comparisons answer knows replaced
// by their answers. isConst is set when the result is the constant value.
func substitute(n Node, answer func(*PathCriterion) (bool, bool)) (out Node, isConst, value bool) {
	switch n := n.(type) {
	case And:
		var kept And
		for _, c := range n {
			o, k, v := substitute(c, answer)
			switch {
			case k && !v:
				return nil, true, false
			case !k:
				kept = append(kept, o)
			}
		}
		if len(kept) == 0 {
			return nil, true, true
		}
		return kept, false, false
	case Or:
		var kept Or
		for _, c := range n {
			o, k, v := substitute(c, answer)
			switch {
			case k && v:
				return nil, true, true
			case !k:
				kept = append(kept, o)
			}
		}
		if len(kept) == 0 {
			return nil, true, false
		}
		return kept, false, false
	case *PathCriterion:
		if v, ok := answer(n); ok {
			return nil, true, v
		}
	}
	return n, false, false
}

// orFanOut is how many alternatives one Or of itemsAtPaths holds. The
// alternatives nest as a tree of this width, because the statement they
// compile to nests one level per Or, and SQLite parses a flat chain of N
// ORs N levels deep, past its limit of 1000.
const orFanOut = 32

// itemsAtPaths are the criteria of an item at one of paths, <repo>/<path>,
// grouped by folder; nil when no path can name an item.
func itemsAtPaths(paths []string) Node {
	type folder struct{ repo, parent string }
	names := map[folder][]Node{}
	for _, at := range paths {
		repoKey, rest, _ := strings.Cut(at, "/")
		parent, name, _, err := kernel.SplitItemPath(rest)
		if err != nil || repoKey == "" {
			continue
		}
		f := folder{repoKey, parent}
		names[f] = append(names[f], &FieldCriterion{Field: FieldName, Op: OpEq, Text: name})
	}
	if len(names) == 0 {
		return nil
	}
	folders := slices.SortedFunc(maps.Keys(names), func(a, b folder) int {
		return strings.Compare(a.repo+"/"+a.parent, b.repo+"/"+b.parent)
	})
	alts := make([]Node, len(folders))
	for i, f := range folders {
		alts[i] = And{
			&FieldCriterion{Field: FieldRepo, Op: OpEq, Text: f.repo},
			&FieldCriterion{Field: FieldPath, Op: OpEq, Text: f.parent},
			orTree(names[f]),
		}
	}
	return orTree(alts)
}

// orTree is the Or of alts as a tree at most orFanOut wide.
func orTree(alts []Node) Node {
	for len(alts) > orFanOut {
		var up []Node
		for chunk := range slices.Chunk(alts, orFanOut) {
			up = append(up, Or(chunk))
		}
		alts = up
	}
	return Or(alts)
}

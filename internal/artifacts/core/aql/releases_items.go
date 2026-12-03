package aql

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// An items, builds or build.promotions query may name the release
// artifacts at the path of an item and their version, in its criteria and
// its include (itemReleaseSteps): release_artifact.<field> and
// release_artifact.release.<field> from an items query's found item, and
// the same steps from an item a build path reaches, such as
// artifact.item.release_artifact.<field> from items or
// module.artifact.item.release_artifact.release.<field> from builds. A
// store's SQL cannot join the release rows, which are the releases
// module's, so the caller reads them first (LoadReleases) and BindReleases
// rewrites the criteria into ones on the items they reach from; Nest and
// NestBuilds take the same corpus (Nesting.Releases) for the include.

// MaxReleaseBindings bounds the release artifact paths BindReleases writes
// into one query. Each path is a bound value of the statement it compiles
// to, and SQLite allows at most 32766 of those.
const MaxReleaseBindings = 10000

// ReachesReleases reports whether q, an items, builds or build.promotions
// query, names a release domain in its criteria or its include.
func (q *Query) ReachesReleases() bool {
	return !q.Domain.Releases() && q.reachesRel(relReleaseArtifact)
}

// ReleasePathError is the refusal of a query that names a release domain
// where the release rows cannot be read: the error, and the text, Parse
// returned before the query's paths reached them. That is the first
// release criterion's, or else the first release include's: from an items
// query's found item, the unsupported field the release domains were
// before #2090; from an item a build path reaches, the unknown field, or
// the include of nothing the path reaches, it was before #2142.
func (q *Query) ReleasePathError() error {
	if a := q.releaseAtoms(); len(a) > 0 {
		key := a[0].Path + "." + a[0].Field
		if releaseAnchor(a[0].Path) != "" || q.Domain != DomainItems {
			return syntaxErrf(a[0].pos, "unknown field %q", key)
		}
		return fmt.Errorf("%w: field %q (a domain items do not relate to)", ErrUnsupported, key)
	}
	if inc := q.releaseInclude; releaseAnchor(inc) != "" || q.Domain != DomainItems {
		return fmt.Errorf(
			"%w: include of %q (no field, property or statistic of the rows its path reaches)",
			ErrUnsupported, inc)
	}
	return fmt.Errorf("%w: field %q (a domain items do not relate to)", ErrUnsupported, "release_artifact")
}

// releaseAnchor is the path of the item a release path steps from: the
// part before its release_artifact step, "" for the found item.
// "module.artifact.item.release_artifact.release" is anchored at
// "module.artifact.item".
func releaseAnchor(path string) string {
	segs := strings.Split(path, ".")
	return strings.Join(segs[:max(slices.Index(segs, "release_artifact"), 0)], ".")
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

// releaseAnchorGroups are the release artifacts one anchor's criteria
// reach, grouped by the answers those criteria give on them: answers, a
// bit per atom of the query, maps to the <repo>/<path>s of the artifacts
// that give them.
type releaseAnchorGroups struct {
	anchor string
	mask   uint64
	sets   []uint64
	paths  map[uint64][]string
}

// BindReleases returns q, an items, builds or build.promotions query, with
// its criteria on release rows replaced by criteria on the items they step
// from, given c, the corpus LoadReleases read for q, at the clock now. q
// itself is unchanged, so its include still nests the release rows its
// criteria select.
//
// A release artifact is linked to the item at its path. As for any
// relation path, a row matches when one combination of the rows its paths
// reach, the null row where one reaches nothing, satisfies the criteria.
// The release rows below one item, its anchor (the found item, or the
// item a build path such as module.artifact.item reaches), are one release
// artifact and its version. AQL criteria are $and and $or of comparisons,
// and no comparison holds on the null row, so the criteria hold for a
// combination when they hold with every release comparison of an anchor
// whose item has no artifact false, and those of an anchor whose item is at
// an artifact's path with that artifact's answers. BindReleases groups
// each anchor's artifacts by those answers and writes the criteria once
// per choice of a group, or none, for each anchor, with the answers in
// place, requiring each chosen anchor's item to be at one of its group's
// paths. The rest of the criteria, build paths included, stay as they were
// in one Joined, so they still meet one combination of rows, the anchors'
// items among them.
func (q *Query) BindReleases(c *Corpus, now time.Time) (*Query, error) {
	atoms := q.releaseAtoms()
	if len(atoms) == 0 {
		return q, nil
	}
	if len(atoms) > 64 {
		return nil, fmt.Errorf("%w: more than 64 criteria on release rows", ErrInvalid)
	}
	anchors := releaseGroups(atoms, c, now)
	// Every choice of groups writes the paths of the groups it chooses, so
	// an anchor's paths are written once per choice of the other anchors'.
	// Each product stops at 1<<32, far past the bound, which many anchors'
	// choices could otherwise multiply past an int: one more factor, at
	// most the artifacts held in memory, and a sum over at most 64 anchors
	// stay in range.
	const most = 1 << 32
	total := 0
	for i, a := range anchors {
		n := 0
		for _, paths := range a.paths {
			n += len(paths)
		}
		for k, b := range anchors {
			if k != i {
				n = min(n*(len(b.sets)+1), most)
			}
		}
		total += n
	}
	if total > MaxReleaseBindings {
		return nil, fmt.Errorf("%w: the query reaches %d release artifact paths, more than %d",
			ErrInvalid, total, MaxReleaseBindings)
	}
	j := q.joined()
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
	chosen := make([]int, len(anchors)) // 0 is no group, k the group sets[k-1]
	for {
		var set uint64
		var at And
		for i, a := range anchors {
			if chosen[i] > 0 {
				s := a.sets[chosen[i]-1]
				set |= s
				at = append(at, itemsAtPaths(a.anchor, a.paths[s]))
			}
		}
		if n, isConst, value := substitute(j.Criteria, answer(set)); !isConst || value {
			if !isConst {
				at = append(at, n)
			}
			if !slices.Contains(at, nil) && len(at) > 0 {
				if len(at) == 1 {
					alts = append(alts, at[0])
				} else {
					alts = append(alts, at)
				}
			}
		}
		if !nextChoice(chosen, anchors) {
			break
		}
	}
	if len(alts) == 1 {
		return q.withJoined(alts[0]), nil
	}
	return q.withJoined(alts), nil
}

// nextChoice steps chosen, a choice of no group or one group per anchor,
// on to the next, reporting false after the last.
func nextChoice(chosen []int, anchors []releaseAnchorGroups) bool {
	for i := range chosen {
		if chosen[i] < len(anchors[i].sets) {
			chosen[i]++
			return true
		}
		chosen[i] = 0
	}
	return false
}

// releaseGroups groups each anchor's release artifacts by the answers the
// anchor's atoms give on them and their version, in the anchors' order of
// first mention. An artifact path is kept once per group.
func releaseGroups(atoms []*PathCriterion, c *Corpus, now time.Time) []releaseAnchorGroups {
	var anchors []releaseAnchorGroups
	for k, a := range atoms {
		at := releaseAnchor(a.Path)
		i := slices.IndexFunc(anchors, func(g releaseAnchorGroups) bool { return g.anchor == at })
		if i < 0 {
			i = len(anchors)
			anchors = append(anchors, releaseAnchorGroups{anchor: at, paths: map[uint64][]string{}})
		}
		anchors[i].mask |= 1 << k
	}
	for i := range anchors {
		g := &anchors[i]
		seen := map[uint64]map[string]bool{}
		for _, rec := range c.releases {
			version := &row{rel: relRelease, release: rec}
			for _, art := range rec.artifactRows() {
				var answers uint64
				for k, a := range atoms {
					if g.mask&(1<<k) == 0 {
						continue
					}
					r := art
					if a.rel == relRelease {
						r = version
					}
					if a.match(r, now) {
						answers |= 1 << k
					}
				}
				path := rec.artifacts[art.art].Path
				if seen[answers] == nil {
					seen[answers] = map[string]bool{}
				}
				if seen[answers][path] {
					continue
				}
				seen[answers][path] = true
				g.paths[answers] = append(g.paths[answers], path)
			}
		}
		g.sets = slices.Sorted(maps.Keys(g.paths))
	}
	return anchors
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
// grouped by folder; nil when no path can name an item. The item is the
// found item when anchor is "", and otherwise the one the relation path
// anchor reaches, whose own criteria then share its row.
func itemsAtPaths(anchor string, paths []string) Node {
	type folder struct{ repo, parent string }
	on := func(f Field, v string) Node {
		if anchor == "" {
			return &FieldCriterion{Field: f, Op: OpEq, Text: v}
		}
		return &PathCriterion{Path: anchor, Field: string(f), Op: OpEq, Text: v, rel: relItem, kind: kindText}
	}
	names := map[folder][]Node{}
	for _, at := range paths {
		repoKey, rest, _ := strings.Cut(at, "/")
		parent, name, _, err := kernel.SplitItemPath(rest)
		if err != nil || repoKey == "" {
			continue
		}
		f := folder{repoKey, parent}
		names[f] = append(names[f], on(FieldName, name))
	}
	if len(names) == 0 {
		return nil
	}
	folders := slices.SortedFunc(maps.Keys(names), func(a, b folder) int {
		return strings.Compare(a.repo+"/"+a.parent, b.repo+"/"+b.parent)
	})
	alts := make([]Node, len(folders))
	for i, f := range folders {
		alts[i] = And{on(FieldRepo, f.repo), on(FieldPath, f.parent), orTree(names[f])}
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

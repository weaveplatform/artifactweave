package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// Factory returns a fresh, empty evidence store and registers the store's
// cleanup with t.
type Factory func(t *testing.T) port.Store

// Run runs the evidence contract on stores from newStore, one subtest per
// concern, each on a store of its own: EvidenceRoundTrip, EvidenceSearch,
// EvidenceSearchFilters, EvidenceSearchOrders, EvidenceSearchVerified,
// EvidenceRevoke, EvidenceDelete and EvidenceUnitOfWork.
func Run(t *testing.T, newStore Factory) {
	t.Helper()
	t.Run("EvidenceRoundTrip", func(t *testing.T) { testRoundTrip(t, newStore(t)) })
	t.Run("EvidenceSearch", func(t *testing.T) { testSearch(t, newStore(t)) })
	t.Run("EvidenceSearchFilters", func(t *testing.T) { testFilters(t, newStore(t)) })
	t.Run("EvidenceSearchOrders", func(t *testing.T) { testOrders(t, newStore(t)) })
	t.Run("EvidenceSearchVerified", func(t *testing.T) { testVerified(t, newStore(t)) })
	t.Run("EvidenceRevoke", func(t *testing.T) { testRevoke(t, newStore(t)) })
	t.Run("EvidenceReactivate", func(t *testing.T) { testReactivate(t, newStore(t)) })
	t.Run("EvidenceDelete", func(t *testing.T) { testDelete(t, newStore(t)) })
	t.Run("EvidenceUnitOfWork", func(t *testing.T) { testUnitOfWork(t, newStore(t)) })
}

// full is a record with every field set, so a column the store drops or
// swaps shows as a difference.
func full(id string) evidenceapi.Evidence {
	return evidenceapi.Evidence{
		ID: id,
		Subject: evidenceapi.Subject{
			Type: evidenceapi.SubjectPackage, Repository: "libs-local", Path: "org/app/1.0/app-1.0.jar",
			SHA256: "aa11", Name: "app", Version: "1.0", EntityType: "etype", EntityID: "eid",
			Project: "proj", Application: "application",
		},
		Name: "sbom-1.json", Path: ".evidence/aa11/sbom-1.json", SHA256: "bb22", Size: 4096,
		PredicateType: "https://cyclonedx.org/bom/v1.4", PredicateSlug: "cyclonedx-vex", PredicateCategory: "Audit",
		ProviderID: "provider", Stage: "DEV",
		CreatedAt: storekit.At(1), CreatedBy: "alice",
		Attachments: []evidenceapi.Attachment{
			{Name: "second.txt", SHA256: "dd44", Type: "text/plain", Path: ".evidence/aa11/second.txt"},
			{Name: "first.md", SHA256: "cc33", Type: "text/markdown", Path: ".evidence/aa11/first.md"},
		},
		Verdict: evidenceapi.Verdict{
			Signature: evidenceapi.SignatureValid, KeyAlias: "release-key", KeyFingerprint: "fp:01",
			SignerRule: "rule-1", CertificateIssuer: "https://issuer.invalid", CertificateSubject: "subject@invalid",
			TrustRootDigest: "ee55", Reason: evidenceapi.ReasonSignerNotTrusted, DecidedAt: storekit.At(2),
		},
		RevokedAt: storekit.At(3), RevokedBy: "bob",
		Generated: true,
	}
}

// testRoundTrip: a record reads back with its verdict and its attachments
// in the order given, every field as stored; a record with none of the
// optional parts reads back without them; and a stored id is a conflict
// that changes nothing.
func testRoundTrip(t *testing.T, s port.Store) {
	ctx := context.Background()
	recs := s.EvidenceRecords()
	whole := full("ev-1")
	bare := evidenceapi.Evidence{
		ID: "ev-2", Subject: evidenceapi.Subject{Type: evidenceapi.SubjectArtifact},
		CreatedAt: storekit.At(1), Attachments: []evidenceapi.Attachment{},
	}
	for _, e := range []evidenceapi.Evidence{whole, bare} {
		storekit.Must(t, recs.Create(ctx, e))
		got, err := recs.ByID(ctx, e.ID)
		storekit.Must(t, err)
		storekit.Same(t, "evidence "+e.ID, e, got)
	}
	if got := storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "ev-1")); got.Verdict.Verified() ||
		got.Attachments[0].Name != "second.txt" {
		t.Fatalf("verdict or attachment order changed: %+v", got)
	}

	other := bare
	other.ID, other.Name = "ev-1", "replacement.json"
	storekit.WantErr(t, recs.Create(ctx, other), kernel.ErrConflict)
	storekit.Same(t, "evidence after a refused create", whole,
		storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "ev-1")))

	_, err := recs.ByID(ctx, "missing")
	storekit.WantErr(t, err, kernel.ErrNotFound)
}

// seed stores one record per id with the given changes applied.
func seed(t *testing.T, s port.Store, id string, change func(*evidenceapi.Evidence)) {
	t.Helper()
	e := evidenceapi.Evidence{
		ID: id, Subject: evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Repository: "libs-local", Path: "a.bin", SHA256: "s1"},
		SHA256: "d-" + id, PredicateCategory: "Custom", CreatedAt: storekit.At(1),
		Verdict: evidenceapi.Verdict{Signature: evidenceapi.SignatureUnchecked, Reason: evidenceapi.ReasonUnknownKey},
	}
	if change != nil {
		change(&e)
	}
	storekit.Must(t, s.EvidenceRecords().Create(context.Background(), e))
}

func ids(list []evidenceapi.Evidence) []string {
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = e.ID
	}
	return out
}

// testSearch: the list is newest first and then by id, each filter
// narrows it, revoked records show only when asked for, pages of every
// size give the same list, and a cursor that is not the list's is refused.
func testSearch(t *testing.T, s port.Store) {
	ctx := context.Background()
	recs := s.EvidenceRecords()
	// b and c share a time, so the id decides between them; a is newest.
	seed(t, s, "c", nil)
	seed(t, s, "b", func(e *evidenceapi.Evidence) { e.PredicateCategory = "Audit" })
	seed(t, s, "a", func(e *evidenceapi.Evidence) { e.CreatedAt = storekit.At(5) })
	seed(t, s, "d", func(e *evidenceapi.Evidence) {
		e.CreatedAt, e.Subject.Repository = storekit.At(0), "other-local"
	})
	seed(t, s, "e", func(e *evidenceapi.Evidence) {
		e.CreatedAt, e.Subject.Path, e.Subject.SHA256 = storekit.At(-1), "z.bin", "s2"
	})
	seed(t, s, "f", func(e *evidenceapi.Evidence) {
		e.CreatedAt, e.RevokedAt, e.RevokedBy = storekit.At(-2), storekit.At(9), "bob"
	})

	search := func(q evidenceapi.Query, size int) []string {
		t.Helper()
		return ids(storekit.Pages(t, size, func(p kernel.Page) ([]evidenceapi.Evidence, string, error) {
			return recs.Search(ctx, q, p)
		}))
	}
	for _, c := range []struct {
		name string
		q    evidenceapi.Query
		want []string
	}{
		{"everything not revoked", evidenceapi.Query{}, []string{"a", "b", "c", "d", "e"}},
		{"with revoked", evidenceapi.Query{IncludeRevoked: true}, []string{"a", "b", "c", "d", "e", "f"}},
		{"repository", evidenceapi.Query{Repository: "other-local"}, []string{"d"}},
		{"path", evidenceapi.Query{Repository: "libs-local", Path: "z.bin"}, []string{"e"}},
		{"subject digest", evidenceapi.Query{SHA256: "s1"}, []string{"a", "b", "c", "d"}},
		{"document digest", evidenceapi.Query{DocumentSHA256: "d-c"}, []string{"c"}},
		{"one category", evidenceapi.Query{PredicateCategories: []string{"Audit"}}, []string{"b"}},
		{
			"two categories",
			evidenceapi.Query{PredicateCategories: []string{"Audit", "Custom"}, IncludeRevoked: true},
			[]string{"a", "b", "c", "d", "e", "f"},
		},
		{"no match", evidenceapi.Query{Repository: "libs-local", SHA256: "s2", Path: "a.bin"}, nil},
	} {
		for _, size := range []int{1, 2, 100} {
			if got := search(c.q, size); !slices.Equal(got, c.want) {
				t.Errorf("%s, pages of %d: %v, want %v", c.name, size, got, c.want)
			}
		}
	}

	page, next, err := recs.Search(ctx, evidenceapi.Query{}, kernel.Page{Limit: 5})
	if err != nil || len(page) != 5 || next != "" {
		t.Fatalf("a page that ends the list = %v, next %q, %v", ids(page), next, err)
	}
	// Not base64, another list's one-part cursor, the two-part cursor this
	// list had before it had orders, and a time that is no number.
	for _, after := range []string{
		"%", kernel.Cursor("a"), kernel.Cursor("1", "a"), kernel.Cursor("created_at-", "soon", "a"),
	} {
		if _, _, err := recs.Search(ctx, evidenceapi.Query{}, kernel.Page{After: after}); !errors.Is(err, kernel.ErrInvalidCursor) {
			t.Errorf("cursor %q = %v, want an invalid cursor", after, err)
		}
	}
}

// testFilters: each filter a search and the GraphQL inputs can ask for
// narrows the list alone, the folder matches whole and one level deep, the
// folder and the file name together name one file, and both time bounds
// include the time they name.
func testFilters(t *testing.T, s port.Store) {
	ctx := context.Background()
	recs := s.EvidenceRecords()
	seed(t, s, "f1", func(e *evidenceapi.Evidence) {
		e.Subject.Path, e.Name, e.PredicateType, e.PredicateSlug = "org/app/1.0/app.jar", "sbom-1.json", "https://t.invalid/sbom", "sbom"
		e.CreatedBy, e.ProviderID, e.Stage = "alice", "ci", "DEV"
	})
	seed(t, s, "f2", func(e *evidenceapi.Evidence) {
		e.CreatedAt, e.Subject.Path, e.Name, e.PredicateSlug = storekit.At(2), "org/app/app.jar", "test-2.json", "test"
		e.CreatedBy, e.Stage = "bob", "PROD"
	})
	seed(t, s, "f3", func(e *evidenceapi.Evidence) { e.CreatedAt, e.Subject.Path = storekit.At(3), "app.jar" })
	seed(t, s, "f4", func(e *evidenceapi.Evidence) {
		e.CreatedAt, e.Subject.Path = storekit.At(4), "org/app.jar"
		e.Subject.EntityType, e.Subject.EntityID, e.Subject.Project = "service", "checkout", "proj"
		e.Subject.Type = evidenceapi.SubjectEntity
	})
	seed(t, s, "f5", func(e *evidenceapi.Evidence) {
		e.CreatedAt, e.Subject.Path, e.Subject.Application = storekit.At(5), "other/readme.md", "shop"
		e.Subject.Type = evidenceapi.SubjectPackage
	})
	folder := func(name string) *string { return &name }
	for _, c := range []struct {
		name string
		q    evidenceapi.Query
		want []string
	}{
		{"any folder", evidenceapi.Query{}, []string{"f5", "f4", "f3", "f2", "f1"}},
		{"the root", evidenceapi.Query{Folder: folder("")}, []string{"f3"}},
		{"a folder, not what is below it", evidenceapi.Query{Folder: folder("org")}, []string{"f4"}},
		{"a deeper folder", evidenceapi.Query{Folder: folder("org/app")}, []string{"f2"}},
		{"the deepest folder", evidenceapi.Query{Folder: folder("org/app/1.0")}, []string{"f1"}},
		{"the start of a folder's name", evidenceapi.Query{Folder: folder("org/ap")}, nil},
		{"a file name in any folder", evidenceapi.Query{Name: "app.jar"}, []string{"f4", "f3", "f2", "f1"}},
		{"the start of a file name", evidenceapi.Query{Name: "app"}, nil},
		{"a folder and a file name", evidenceapi.Query{Folder: folder("org/app"), Name: "app.jar"}, []string{"f2"}},
		{"a folder without that file", evidenceapi.Query{Folder: folder("org/app"), Name: "readme.md"}, nil},
		{"a folder of another repository", evidenceapi.Query{Repository: "other-local", Folder: folder("org")}, nil},
		{"one subject", evidenceapi.Query{Subjects: []evidenceapi.SubjectRef{{Repository: "libs-local", Path: "app.jar", SHA256: "s1"}}}, []string{"f3"}},
		{"two subjects and some that nothing is about", evidenceapi.Query{Subjects: []evidenceapi.SubjectRef{
			{Repository: "libs-local", Path: "org/app.jar", SHA256: "s1"},
			{Repository: "libs-local", Path: "org/app/app.jar", SHA256: "s1"},
			{Repository: "libs-local", Path: "app.jar", SHA256: "s2"},
			{Repository: "other-local", Path: "app.jar", SHA256: "s1"},
			{Repository: "libs-local", Path: "app.jar"},
		}}, []string{"f4", "f2"}},
		{"two subjects and a filter", evidenceapi.Query{Stage: "PROD", Subjects: []evidenceapi.SubjectRef{
			{Repository: "libs-local", Path: "org/app.jar", SHA256: "s1"},
			{Repository: "libs-local", Path: "org/app/app.jar", SHA256: "s1"},
		}}, []string{"f2"}},
		{"entity type", evidenceapi.Query{EntityType: "service"}, []string{"f4"}},
		{"entity id", evidenceapi.Query{EntityID: "checkout"}, []string{"f4"}},
		{"another entity id", evidenceapi.Query{EntityType: "service", EntityID: "billing"}, nil},
		{"project", evidenceapi.Query{Project: "proj"}, []string{"f4"}},
		{"application", evidenceapi.Query{Application: "shop"}, []string{"f5"}},
		{"one subject type", evidenceapi.Query{Types: []evidenceapi.SubjectType{evidenceapi.SubjectEntity}}, []string{"f4"}},
		{"two subject types", evidenceapi.Query{
			Types: []evidenceapi.SubjectType{evidenceapi.SubjectEntity, evidenceapi.SubjectPackage},
		}, []string{"f5", "f4"}},
		{"a subject type and a folder that never meet", evidenceapi.Query{
			Types: []evidenceapi.SubjectType{evidenceapi.SubjectPackage}, Folder: folder("org"),
		}, nil},
		{"a subject type nothing has", evidenceapi.Query{Types: []evidenceapi.SubjectType{evidenceapi.SubjectBuild}}, nil},
		{"document name", evidenceapi.Query{DocumentName: "test-2.json"}, []string{"f2"}},
		{"predicate type", evidenceapi.Query{PredicateType: "https://t.invalid/sbom"}, []string{"f1"}},
		{"predicate slug", evidenceapi.Query{PredicateSlug: "test"}, []string{"f2"}},
		{"created by", evidenceapi.Query{CreatedBy: "alice"}, []string{"f1"}},
		{"provider", evidenceapi.Query{ProviderID: "ci"}, []string{"f1"}},
		{"stage", evidenceapi.Query{Stage: "PROD"}, []string{"f2"}},
		{"stage and creator that never meet", evidenceapi.Query{Stage: "PROD", CreatedBy: "alice"}, nil},
		{"from a time, included", evidenceapi.Query{CreatedAfter: storekit.At(2)}, []string{"f5", "f4", "f3", "f2"}},
		{"just after a time", evidenceapi.Query{CreatedAfter: storekit.At(2).Add(time.Microsecond)}, []string{"f5", "f4", "f3"}},
		{"to a time, included", evidenceapi.Query{CreatedBefore: storekit.At(2)}, []string{"f2", "f1"}},
		{"just before a time", evidenceapi.Query{CreatedBefore: storekit.At(2).Add(-time.Microsecond)}, []string{"f1"}},
		{"one instant", evidenceapi.Query{CreatedAfter: storekit.At(2), CreatedBefore: storekit.At(2)}, []string{"f2"}},
		{"between two", evidenceapi.Query{CreatedAfter: storekit.At(2), CreatedBefore: storekit.At(4)}, []string{"f4", "f3", "f2"}},
		{"bounds that cross", evidenceapi.Query{CreatedAfter: storekit.At(4), CreatedBefore: storekit.At(2)}, nil},
	} {
		for _, size := range []int{1, 100} {
			got := ids(storekit.Pages(t, size, func(p kernel.Page) ([]evidenceapi.Evidence, string, error) {
				return recs.Search(ctx, c.q, p)
			}))
			if !slices.Equal(got, c.want) {
				t.Errorf("%s, pages of %d: %v, want %v", c.name, size, got, c.want)
			}
		}
	}
}

// verified and unverified are a verdict of each kind.
var (
	verified   = evidenceapi.Verdict{Signature: evidenceapi.SignatureValid, KeyAlias: "release", KeyFingerprint: "fp:01"}
	unverified = evidenceapi.Verdict{Signature: evidenceapi.SignatureUnchecked, Reason: evidenceapi.ReasonUnknownKey}
)

// orders are every order a search takes: the zero order, and each field in
// both directions.
func orders() []evidenceapi.Order {
	fields := []evidenceapi.OrderField{
		evidenceapi.OrderCreatedAt, evidenceapi.OrderName, evidenceapi.OrderPredicateCategory,
		evidenceapi.OrderPredicateType, evidenceapi.OrderVerified,
	}
	out := make([]evidenceapi.Order, 1, 1+2*len(fields))
	for _, f := range fields {
		out = append(out, evidenceapi.Order{Field: f}, evidenceapi.Order{Field: f, Ascending: true})
	}
	return out
}

// testOrders: every order is by its field in its direction and then by id,
// text byte by byte whatever the database's locale; pages of every size
// give the same list; continuing from any record's cursor returns each
// later record once; and a cursor made in another order is refused, as is
// an order that names no field.
//
// The names differ in case and in punctuation, which a locale's collation
// orders differently from bytes.
func testOrders(t *testing.T, s port.Store) {
	ctx := context.Background()
	recs := s.EvidenceRecords()
	all := make([]evidenceapi.Evidence, 0, 8)
	for _, r := range []struct {
		id, name, category, kind string
		verdict                  evidenceapi.Verdict
		at                       int
	}{
		{"k1", "b.json", "Custom", "https://x.invalid/b", unverified, 3},
		{"k2", "A.json", "", "https://x.invalid/a", verified, 1},
		{"k3", "a.json", "Audit", "https://X.invalid/a", unverified, 2},
		{"k4", "a_b", "audit", "https://x.invalid/a", verified, 2},
		{"k5", "a-b", "Custom", "", unverified, 5},
		{"k6", "aB", "Workflow", "https://x.invalid/a-b", verified, 4},
		{"k7", "", "Custom", "https://x.invalid/a_b", unverified, 4},
		{"k8", "Z.json", "Workflow", "https://x.invalid/aB", verified, 0},
	} {
		seed(t, s, r.id, func(e *evidenceapi.Evidence) {
			e.Name, e.PredicateCategory, e.PredicateType = r.name, r.category, r.kind
			e.Verdict, e.CreatedAt = r.verdict, storekit.At(r.at)
		})
		all = append(all, storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, r.id)))
	}
	// The rule itself, spelled out for one order of each kind, so that
	// port.Compare is not its own witness below.
	for _, c := range []struct {
		order evidenceapi.Order
		want  []string
	}{
		{evidenceapi.Order{}, []string{"k5", "k6", "k7", "k1", "k3", "k4", "k2", "k8"}},
		{evidenceapi.Order{Field: evidenceapi.OrderCreatedAt, Ascending: true}, []string{"k8", "k2", "k3", "k4", "k1", "k6", "k7", "k5"}},
		{evidenceapi.Order{Field: evidenceapi.OrderName, Ascending: true}, []string{"k7", "k2", "k8", "k5", "k3", "k6", "k4", "k1"}},
		{evidenceapi.Order{Field: evidenceapi.OrderName}, []string{"k1", "k4", "k6", "k3", "k5", "k8", "k2", "k7"}},
		{evidenceapi.Order{Field: evidenceapi.OrderPredicateCategory, Ascending: true}, []string{"k2", "k3", "k1", "k5", "k7", "k6", "k8", "k4"}},
		{evidenceapi.Order{Field: evidenceapi.OrderVerified, Ascending: true}, []string{"k1", "k3", "k5", "k7", "k2", "k4", "k6", "k8"}},
		{evidenceapi.Order{Field: evidenceapi.OrderVerified}, []string{"k2", "k4", "k6", "k8", "k1", "k3", "k5", "k7"}},
	} {
		got, _, err := recs.Search(ctx, evidenceapi.Query{Order: c.order}, kernel.Page{})
		if err != nil || !slices.Equal(ids(got), c.want) {
			t.Errorf("order %+v: %v, %v; want %v", c.order, ids(got), err, c.want)
		}
	}
	for _, o := range orders() {
		want := slices.Clone(all)
		slices.SortFunc(want, func(a, b evidenceapi.Evidence) int { return port.Compare(o, a, b) })
		q := evidenceapi.Query{Order: o}
		for _, size := range []int{1, 3, 100} {
			got := storekit.Pages(t, size, func(p kernel.Page) ([]evidenceapi.Evidence, string, error) {
				return recs.Search(ctx, q, p)
			})
			if !slices.Equal(ids(got), ids(want)) {
				t.Errorf("order %+v, pages of %d: %v, want %v", o, size, ids(got), ids(want))
			}
		}
		for i, e := range want {
			got, next, err := recs.Search(ctx, q, kernel.Page{After: port.Cursor(o, e)})
			if err != nil || next != "" || !slices.Equal(ids(got), ids(want[i+1:])) {
				t.Errorf("order %+v after %s: %v, next %q, %v; want %v", o, e.ID, ids(got), next, err, ids(want[i+1:]))
			}
		}
		// The zero order and created_at descending are one order, so their
		// cursors are one another's.
		for _, other := range orders() {
			same := port.Field(o) == port.Field(other) && o.Ascending == other.Ascending
			_, _, err := recs.Search(ctx, q, kernel.Page{After: port.Cursor(other, want[0])})
			if same != (err == nil) || !same && !errors.Is(err, kernel.ErrInvalidCursor) {
				t.Errorf("order %+v continued by a cursor of %+v: %v", o, other, err)
			}
		}
	}
	// A text order's value that is not base64, and a verified that is no number.
	for o, after := range map[evidenceapi.Order]string{
		{Field: evidenceapi.OrderName, Ascending: true}: kernel.Cursor("name+", "%", "k1"),
		{Field: evidenceapi.OrderVerified}:              kernel.Cursor("verified-", "yes", "k1"),
	} {
		if _, _, err := recs.Search(ctx, evidenceapi.Query{Order: o}, kernel.Page{After: after}); !errors.Is(err, kernel.ErrInvalidCursor) {
			t.Errorf("order %+v with a malformed cursor: %v", o, err)
		}
	}
	for _, f := range []evidenceapi.OrderField{"id", "NAME"} {
		_, _, err := recs.Search(ctx, evidenceapi.Query{Order: evidenceapi.Order{Field: f}}, kernel.Page{})
		storekit.WantErr(t, err, kernel.ErrInvalid)
	}
}

// testVerified: a search's verified filter and order are Verdict.Verified,
// for every combination of the four verdict columns the rule reads. The
// store decides in its own terms, SQL or Go, and must not drift from the
// rule that the API reports.
func testVerified(t *testing.T, s port.Store) {
	ctx := context.Background()
	recs := s.EvidenceRecords()
	var yes, no []string
	n := 0
	for _, signature := range []evidenceapi.SignatureResult{
		evidenceapi.SignatureValid, evidenceapi.SignatureInvalid, evidenceapi.SignatureUnchecked, "",
	} {
		for _, reason := range []evidenceapi.Reason{"", evidenceapi.ReasonSignatureMismatch} {
			for _, fingerprint := range []string{"", "fp:01"} {
				for _, rule := range []string{"", "rule-1"} {
					n++
					id := fmt.Sprintf("v%02d", n)
					v := evidenceapi.Verdict{Signature: signature, Reason: reason, KeyFingerprint: fingerprint, SignerRule: rule}
					seed(t, s, id, func(e *evidenceapi.Evidence) { e.Verdict = v })
					if v.Verified() {
						yes = append(yes, id)
					} else {
						no = append(no, id)
					}
				}
			}
		}
	}
	if len(yes) != 2 || len(no) != 30 {
		t.Fatalf("%d verified and %d unverified verdicts, want 2 and 30", len(yes), len(no))
	}
	list := func(q evidenceapi.Query) []string {
		t.Helper()
		return ids(storekit.Pages(t, 7, func(p kernel.Page) ([]evidenceapi.Evidence, string, error) {
			return recs.Search(ctx, q, p)
		}))
	}
	is, not := true, false
	// One creation time, so the id orders each list.
	if got := list(evidenceapi.Query{Verified: &is}); !slices.Equal(got, yes) {
		t.Errorf("verified: %v, want %v", got, yes)
	}
	if got := list(evidenceapi.Query{Verified: &not}); !slices.Equal(got, no) {
		t.Errorf("unverified: %v, want %v", got, no)
	}
	if got := list(evidenceapi.Query{}); len(got) != 32 {
		t.Errorf("either: %d records, want 32", len(got))
	}
	ascending := evidenceapi.Order{Field: evidenceapi.OrderVerified, Ascending: true}
	if got, want := list(evidenceapi.Query{Order: ascending}), slices.Concat(no, yes); !slices.Equal(got, want) {
		t.Errorf("unverified first: %v, want %v", got, want)
	}
	descending := evidenceapi.Order{Field: evidenceapi.OrderVerified}
	if got, want := list(evidenceapi.Query{Order: descending}), slices.Concat(yes, no); !slices.Equal(got, want) {
		t.Errorf("verified first: %v, want %v", got, want)
	}
	if got := list(evidenceapi.Query{Verified: &is, Order: descending}); !slices.Equal(got, yes) {
		t.Errorf("verified, ordered by verified: %v, want %v", got, yes)
	}
}

// testRevoke: a revocation records who and when and leaves the verdict
// alone, a second one keeps the first, and an unknown id is not found.
func testRevoke(t *testing.T, s port.Store) {
	ctx := context.Background()
	recs := s.EvidenceRecords()
	seed(t, s, "ev", func(e *evidenceapi.Evidence) {
		e.Attachments = []evidenceapi.Attachment{{Name: "note.txt", SHA256: "n1"}}
	})
	before := storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "ev"))

	// The zero time is what a record that was never revoked holds.
	storekit.WantErr(t, recs.Revoke(ctx, "ev", "bob", time.Time{}), kernel.ErrInvalid)
	storekit.Must(t, recs.Revoke(ctx, "ev", "bob", storekit.At(7)))
	storekit.Must(t, recs.Revoke(ctx, "ev", "carol", storekit.At(8)))
	want := before
	want.RevokedAt, want.RevokedBy = storekit.At(7), "bob"
	storekit.Same(t, "revoked evidence", want, storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "ev")))

	storekit.WantErr(t, recs.Revoke(ctx, "missing", "bob", storekit.At(7)), kernel.ErrNotFound)
}

// testReactivate: a reactivation clears who revoked the record and when,
// replaces every member of the verdict and nothing else, and shows the
// record to a search that leaves revoked evidence out. A record that is
// not revoked keeps its verdict, and an unknown id is not found.
func testReactivate(t *testing.T, s port.Store) {
	ctx := context.Background()
	recs := s.EvidenceRecords()
	storekit.Must(t, recs.Create(ctx, full("ev")))
	seed(t, s, "active", nil)
	before := storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "ev"))
	if before.RevokedAt.IsZero() || before.RevokedBy == "" {
		t.Fatalf("the fixture is not revoked: %+v", before)
	}
	again := evidenceapi.Verdict{
		Signature: evidenceapi.SignatureValid, KeyAlias: "new-alias", KeyFingerprint: "new-fingerprint",
		DecidedAt: storekit.At(20),
	}
	storekit.Must(t, recs.Reactivate(ctx, "ev", again))
	want := before
	want.RevokedAt, want.RevokedBy, want.Verdict = time.Time{}, "", again
	got := storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "ev"))
	storekit.Same(t, "reactivated evidence", want, got)
	if !got.Verdict.Verified() {
		t.Errorf("the reactivated verdict = %+v, want the new one, verified", got.Verdict)
	}
	found, _, err := recs.Search(ctx, evidenceapi.Query{DocumentSHA256: before.SHA256}, kernel.Page{})
	if err != nil || len(found) != 1 || found[0].ID != "ev" {
		t.Errorf("a search without revoked evidence after the reactivation = %+v, %v", found, err)
	}

	// A second reactivation, and one of a record never revoked, change
	// nothing: only a revoked document's upload replaces a verdict.
	other := evidenceapi.Verdict{Signature: evidenceapi.SignatureInvalid, Reason: evidenceapi.ReasonSignatureMismatch}
	storekit.WantErr(t, recs.Reactivate(ctx, "ev", other), kernel.ErrConflict)
	storekit.Same(t, "evidence reactivated twice", want, storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "ev")))
	active := storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "active"))
	storekit.WantErr(t, recs.Reactivate(ctx, "active", other), kernel.ErrConflict)
	storekit.Same(t, "active evidence", active, storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "active")))
	storekit.WantErr(t, recs.Reactivate(ctx, "missing", again), kernel.ErrNotFound)

	// It can be revoked and reactivated again, and the revocation is new.
	storekit.Must(t, recs.Revoke(ctx, "ev", "dana", storekit.At(30)))
	revoked := storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "ev"))
	if want := storekit.At(30).Truncate(time.Microsecond); !revoked.RevokedAt.Equal(want) || revoked.RevokedBy != "dana" {
		t.Errorf("revoked again: %v by %q", revoked.RevokedAt, revoked.RevokedBy)
	}
	storekit.Must(t, recs.Reactivate(ctx, "ev", other))
	want.Verdict = other
	storekit.Same(t, "evidence reactivated again", want, storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "ev")))
}

// testDelete: a delete takes the verdict and the attachments with the
// record, which a second record under the same id proves: a verdict or an
// attachment left behind would collide with it or read back as its own.
func testDelete(t *testing.T, s port.Store) {
	ctx := context.Background()
	recs := s.EvidenceRecords()
	storekit.Must(t, recs.Create(ctx, full("ev")))
	seed(t, s, "kept", nil)
	storekit.Must(t, recs.Delete(ctx, "ev"))
	_, err := recs.ByID(ctx, "ev")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, recs.Delete(ctx, "ev"), kernel.ErrNotFound)
	storekit.WantErr(t, recs.Revoke(ctx, "ev", "bob", storekit.At(7)), kernel.ErrNotFound)

	again := evidenceapi.Evidence{
		ID: "ev", Subject: evidenceapi.Subject{Type: evidenceapi.SubjectBuild}, CreatedAt: storekit.At(4),
		Attachments: []evidenceapi.Attachment{{Name: "only.txt"}},
	}
	storekit.Must(t, recs.Create(ctx, again))
	storekit.Same(t, "evidence stored again", again, storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "ev")))
	if _, err := recs.ByID(ctx, "kept"); err != nil {
		t.Fatalf("the other record: %v", err)
	}
}

// errRolledBack is the failure that rolls testUnitOfWork's write back.
var errRolledBack = errors.New("rolled back")

// testUnitOfWork: a record, its verdict and its attachments commit or roll
// back with the caller's transaction, the store offers the module event
// stream that later writes stage their events on, and a cancelled context
// fails every call without a write.
func testUnitOfWork(t *testing.T, s port.Store) {
	ctx := context.Background()
	recs := s.EvidenceRecords()
	err := s.Tx(ctx, func(ctx context.Context) error {
		if err := recs.Create(ctx, full("gone")); err != nil {
			return err //nolint:wrapcheck // the test reports it
		}
		if _, err := recs.ByID(ctx, "gone"); err != nil {
			return err //nolint:wrapcheck // the test reports it
		}
		return errRolledBack
	})
	storekit.WantErr(t, err, errRolledBack)
	_, err = recs.ByID(ctx, "gone")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error {
		return recs.Create(ctx, full("gone")) //nolint:wrapcheck // the test reports it
	}))
	storekit.Same(t, "evidence committed after a rollback", full("gone"),
		storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "gone")))
	if s.Events() == nil {
		t.Fatal("the store offers no module event stream")
	}

	// A caller that has gone away gets an error from every call, not an
	// answer read or a write made on its behalf.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	for name, call := range map[string]func() error{
		"Create": func() error { return recs.Create(gone, full("late")) },
		"ByID": func() error {
			_, err := recs.ByID(gone, "gone")
			return err //nolint:wrapcheck // the test checks the store's own error
		},
		"Search": func() error {
			_, _, err := recs.Search(gone, evidenceapi.Query{}, kernel.Page{})
			return err //nolint:wrapcheck // the test checks the store's own error
		},
		"Revoke": func() error { return recs.Revoke(gone, "gone", "bob", storekit.At(9)) },
		"Delete": func() error { return recs.Delete(gone, "gone") },
	} {
		if err := call(); err == nil {
			t.Errorf("%s with a cancelled context succeeded", name)
		}
	}
	if _, err := recs.ByID(ctx, "late"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the cancelled create: %v", err)
	}
	storekit.Same(t, "evidence after cancelled calls", full("gone"),
		storekit.Get[evidenceapi.Evidence](t)(recs.ByID(ctx, "gone")))
}

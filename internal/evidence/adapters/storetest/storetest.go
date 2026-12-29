package storetest

import (
	"context"
	"errors"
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
// EvidenceRevoke, EvidenceDelete and EvidenceUnitOfWork.
func Run(t *testing.T, newStore Factory) {
	t.Helper()
	t.Run("EvidenceRoundTrip", func(t *testing.T) { testRoundTrip(t, newStore(t)) })
	t.Run("EvidenceSearch", func(t *testing.T) { testSearch(t, newStore(t)) })
	t.Run("EvidenceRevoke", func(t *testing.T) { testRevoke(t, newStore(t)) })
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
	// Not base64, another list's one-part cursor, and a time that is no number.
	for _, after := range []string{"%", kernel.Cursor("a"), kernel.Cursor("soon", "a")} {
		if _, _, err := recs.Search(ctx, evidenceapi.Query{}, kernel.Page{After: after}); !errors.Is(err, kernel.ErrInvalidCursor) {
			t.Errorf("cursor %q = %v, want an invalid cursor", after, err)
		}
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

package sql_test

import (
	"context"
	"slices"
	"testing"
	"time"

	evsql "github.com/weaveplatform/artifactweave/internal/evidence/adapters/sql"
	evstoretest "github.com/weaveplatform/artifactweave/internal/evidence/adapters/storetest"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	platsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

var streams = []dialect.Module{platsql.Module, evsql.Module}

// TestAccContract runs the evidence contract on SQLite in memory and in a
// file and on PostgreSQL. The platform stream is migrated first, as the
// application orders it, for the module event stream the store offers.
func TestAccContract(t *testing.T) {
	sqltest.RunModule(t, streams, evsql.New,
		func(t *testing.T, newStore func(*testing.T) *evsql.Store) {
			evstoretest.Run(t, func(t *testing.T) port.Store { return newStore(t) })
		}, sqltest.WithPostgres())
}

// TestAccStoreFailuresAreStoreErrors: a statement the database refuses is
// the store's own failure (kernel.ErrStore), at each of the three tables a
// record is written to and read from, never a missing record or a
// half-written one. The tables are dropped from the last a write reaches to
// the first, so each run fails at a different statement. A reactivation
// whose verdict cannot be written leaves the record revoked.
func TestAccStoreFailuresAreStoreErrors(t *testing.T) {
	record := func(id string) evidenceapi.Evidence {
		return evidenceapi.Evidence{
			ID: id, Subject: evidenceapi.Subject{Type: evidenceapi.SubjectArtifact}, CreatedAt: time.Unix(1, 0),
			Attachments: []evidenceapi.Attachment{{Name: "note.txt"}},
		}
	}
	tables := []string{"evidence_attachments", "evidence_verdicts", "evidence_records"}
	sqltest.RunModule(t, streams, evsql.New, func(t *testing.T, newStore func(*testing.T) *evsql.Store) {
		for dropped := 1; dropped <= len(tables); dropped++ {
			t.Run(tables[dropped-1], func(t *testing.T) {
				ctx := context.Background()
				s := newStore(t)
				recs := s.EvidenceRecords()
				storekit.Must(t, recs.Create(ctx, record("kept")))
				for _, table := range tables[:dropped] {
					if _, err := s.DB().ExecContext(ctx, "DROP TABLE "+table); err != nil {
						t.Fatal(err)
					}
				}
				storekit.WantErr(t, recs.Create(ctx, record("new")), kernel.ErrStore)
				_, err := recs.ByID(ctx, "kept")
				storekit.WantErr(t, err, kernel.ErrStore)
				_, _, err = recs.Search(ctx, evidenceapi.Query{}, kernel.Page{})
				storekit.WantErr(t, err, kernel.ErrStore)
				if dropped < len(tables) {
					// The record's own table still answers: the failed create
					// left no row behind.
					known, err := s.Exists(ctx, "probe", "SELECT 1 FROM evidence_records WHERE id = ?", "new")
					if err != nil || known {
						t.Fatalf("a create that failed part of the way left its record: %v, %v", known, err)
					}
					if tables[dropped-1] == "evidence_verdicts" {
						// A revocation touches the record's table alone, so it
						// still succeeds; the reactivation fails at the verdict.
						storekit.Must(t, recs.Revoke(ctx, "kept", "bob", time.Unix(2, 0)))
						storekit.WantErr(t, recs.Reactivate(ctx, "kept", evidenceapi.Verdict{}), kernel.ErrStore)
						revoked, err := s.Exists(ctx, "probe",
							"SELECT 1 FROM evidence_records WHERE id = ? AND revoked_at IS NOT NULL AND revoked_by = ?", "kept", "bob")
						if err != nil || !revoked {
							t.Fatalf("a reactivation that failed at the verdict cleared the revocation: %v, %v", revoked, err)
						}
					}
					return
				}
				storekit.WantErr(t, recs.Revoke(ctx, "kept", "bob", time.Unix(2, 0)), kernel.ErrStore)
				storekit.WantErr(t, recs.Reactivate(ctx, "kept", evidenceapi.Verdict{}), kernel.ErrStore)
				storekit.WantErr(t, recs.Delete(ctx, "kept"), kernel.ErrStore)
			})
		}
	}, sqltest.WithPostgres())
}

// TestAccSearchMigrationFillsStoredRecords: the migration that adds a
// subject's folder and file name gives the records stored before it the
// values the store writes with a new record, on both engines, so a search
// by either finds old and new records alike.
func TestAccSearchMigrationFillsStoredRecords(t *testing.T) {
	paths := []string{"org/app/1.0/app.jar", "org/app/app.jar", "app.jar", "org/app.jar", "a b/c-d_e.tar.gz", ""}
	sqltest.RunModule(t, streams, evsql.New, func(t *testing.T, newStore func(*testing.T) *evsql.Store) {
		ctx := context.Background()
		s := newStore(t)
		back, err := dialect.Rollback(ctx, s.DB(), s.Dialect(), streams, evsql.Module.Name, 1)
		if err != nil || len(back) != 1 {
			t.Fatalf("rollback to the baseline = %v, %v", back, err)
		}
		// The baseline's columns alone: what a record stored before the
		// migration holds.
		for i, p := range paths {
			id := "old-" + string(rune('a'+i))
			if _, err := s.Exec(ctx, "old record",
				"INSERT INTO evidence_records (id, subject_type, subject_repo, subject_path, created_at) VALUES (?, 'artifact', 'libs-local', ?, ?)",
				id, p, int64(i)); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Exec(ctx, "old verdict", "INSERT INTO evidence_verdicts (evidence_id) VALUES (?)", id); err != nil {
				t.Fatal(err)
			}
		}
		if up, err := dialect.Migrate(ctx, s.DB(), s.Dialect(), streams, evsql.Module.Name); err != nil || len(up) != 1 {
			t.Fatalf("migrate = %v, %v", up, err)
		}
		recs := s.EvidenceRecords()
		for i, p := range paths {
			storekit.Must(t, recs.Create(ctx, evidenceapi.Evidence{
				ID: "new-" + string(rune('a'+i)), CreatedAt: time.Unix(100, 0),
				Subject: evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Repository: "libs-local", Path: p},
			}))
		}
		found := func(q evidenceapi.Query) []string {
			t.Helper()
			got, _, err := recs.Search(ctx, q, kernel.Page{})
			storekit.Must(t, err)
			out := make([]string, len(got))
			for i, e := range got {
				out[i] = e.ID
			}
			return out
		}
		for i, p := range paths {
			if p == "" {
				// An empty path is no filter; the root's records are below.
				continue
			}
			folder, file := port.SubjectFolder(p), port.SubjectFile(p)
			// The new record is the newer of the two.
			want := []string{"new-" + string(rune('a'+i)), "old-" + string(rune('a'+i))}
			if got := found(evidenceapi.Query{Path: p, Folder: &folder}); !slices.Equal(got, want) {
				t.Errorf("path %q by folder %q: %v, want %v", p, folder, got, want)
			}
			if got := found(evidenceapi.Query{Path: p, Name: file}); !slices.Equal(got, want) {
				t.Errorf("path %q by file %q: %v, want %v", p, file, got, want)
			}
		}
		// The root holds app.jar and the subject without a path, which an
		// entity's evidence has: its folder and file are both empty.
		root := ""
		if got, want := found(evidenceapi.Query{Folder: &root}), []string{"new-c", "new-f", "old-f", "old-c"}; !slices.Equal(got, want) {
			t.Errorf("the root: %v, want %v", got, want)
		}
		if got, want := found(evidenceapi.Query{Name: "app.jar"}), []string{"new-a", "new-b", "new-c", "new-d", "old-d", "old-c", "old-b", "old-a"}; !slices.Equal(got, want) {
			t.Errorf("app.jar in any folder: %v, want %v", got, want)
		}
	}, sqltest.WithPostgres())
}

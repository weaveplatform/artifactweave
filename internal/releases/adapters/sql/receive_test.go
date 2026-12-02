package sql_test

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	relsql "github.com/weaveplatform/artifactweave/internal/releases/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// The receive store's driver-failure paths, as bundles_test.go drives the
// bundle store's: a closed pool, corrupt rows, and statements a trigger
// makes fail inside the store's own transactions.

const recvStream = "distribution:1:edge"

// receiveStore opens a SQLite store holding a staged job of jfrt@src on
// recvStream with one artifact, and its receipt.
func receiveStore(t *testing.T) *relsql.Store {
	t.Helper()
	ctx := context.Background()
	s := relsql.New(sqltest.OpenSQLite(t, relsql.Module))
	rs := s.Received()
	for _, err := range []error{
		rs.PutStaged(ctx, model.StagedBundle{Origin: "jfrt@src", Stream: recvStream, Name: "app"}),
		rs.StageArtifact(ctx, model.StagedArtifact{
			Origin: "jfrt@src", Stream: recvStream, Repository: "libs", Path: "a.bin",
			Props: []model.PropertyValues{{Key: "k", Values: []string{"v"}}},
		}),
		rs.PutReceipt(ctx, model.BundleReceipt{
			Origin: "jfrt@src", Stream: recvStream, Status: model.ImportFailed, FileErrors: []string{"x"},
		}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestAccReceiveClosedDatabase(t *testing.T) {
	s := relsql.New(sqltest.OpenSQLite(t, relsql.Module))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rs := s.Received()
	sqltest.Fails(t, map[string]error{
		"Staged":          sqltest.Err(rs.Staged(ctx, "o", recvStream)),
		"PutStaged":       rs.PutStaged(ctx, model.StagedBundle{Origin: "o", Stream: recvStream}),
		"StageArtifact":   rs.StageArtifact(ctx, model.StagedArtifact{Origin: "o", Stream: recvStream}),
		"StagedArtifacts": sqltest.Err(rs.StagedArtifacts(ctx, "o", recvStream)),
		"WaitingOn":       sqltest.Err(rs.WaitingOn(ctx, recvStream, "s")),
		"ClearStaging":    rs.ClearStaging(ctx, "o", recvStream),
		"Receipt":         sqltest.Err(rs.Receipt(ctx, "o", recvStream)),
		"PutReceipt": rs.PutReceipt(ctx, model.BundleReceipt{
			Origin: "o", Stream: recvStream, Status: model.ImportCompleted,
		}),
		"DeleteReceipt": rs.DeleteReceipt(ctx, "o", recvStream),
	})
}

func TestAccReceiveCorruptRows(t *testing.T) {
	s := receiveStore(t)
	ctx := context.Background()
	rs := s.Received()
	sqltest.Exec(t, s.DB(),
		"UPDATE bundle_staged_manifests SET notes = '{'",
		"UPDATE bundle_staged_artifacts SET props = '{'",
		"UPDATE bundle_receipts SET file_errors = '{'",
	)
	sqltest.Fails(t, map[string]error{
		"Staged":          sqltest.Err(rs.Staged(ctx, "jfrt@src", recvStream)),
		"StagedArtifacts": sqltest.Err(rs.StagedArtifacts(ctx, "jfrt@src", recvStream)),
		"Receipt":         sqltest.Err(rs.Receipt(ctx, "jfrt@src", recvStream)),
	})
	sqltest.Exec(t, s.DB(), "UPDATE bundle_staged_artifacts SET props = NULL, size = 'x'")
	sqltest.Fails(t, map[string]error{
		"WaitingOn": sqltest.Err(rs.WaitingOn(ctx, recvStream, "")),
	})
}

// A failing statement inside StageArtifact or ClearStaging leaves the
// staging as it was: the clear's first delete is rolled back with the
// second.
func TestAccReceiveFailingStatements(t *testing.T) {
	s := receiveStore(t)
	ctx := context.Background()
	rs := s.Received()
	sqltest.Exec(t, s.DB(),
		sqltest.FailTrigger("INSERT", "bundle_staged_artifacts"),
		sqltest.FailTrigger("DELETE", "bundle_staged_manifests"),
	)
	sqltest.Fails(t, map[string]error{
		"StageArtifact": rs.StageArtifact(ctx, model.StagedArtifact{
			Origin: "jfrt@src", Stream: recvStream, Repository: "libs", Path: "b.bin",
		}),
		"ClearStaging": rs.ClearStaging(ctx, "jfrt@src", recvStream),
	})
	got, err := rs.StagedArtifacts(ctx, "jfrt@src", recvStream)
	if err != nil || len(got) != 1 {
		t.Fatalf("StagedArtifacts after a failed clear = %v, %v", got, err)
	}
	if _, err := rs.Staged(ctx, "jfrt@src", recvStream); err != nil {
		t.Fatalf("Staged after a failed clear: %v", err)
	}
	// An artifact of a job not staged is not found, before any write.
	err = rs.StageArtifact(ctx, model.StagedArtifact{Origin: "jfrt@other", Stream: recvStream})
	if !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("StageArtifact of an unstaged job = %v", err)
	}
}

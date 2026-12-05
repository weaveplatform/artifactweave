package retentionhttp

import (
	"context"
	"encoding/csv"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func smartCSVUnit(ordinal int64, name string, state model.ArchiveUnitState, reason string) model.ArchiveRunUnit {
	version := artifactsapi.IndexVersion{
		Package: artifactsapi.IndexPackage{
			Repository: artifactsapi.IndexRepository{Key: "old-npm", PackageType: repo.NPM},
			Name:       name,
		},
		Version: "1.2.3",
	}
	return model.ArchiveRunUnit{
		RunID: 77, Ordinal: ordinal, Candidate: model.ArchiveCandidate{Version: &version}, State: state, Reason: reason,
	}
}

func TestUnitSmartArchiveCSVAbortsBeforeDisclosingWrongRun(t *testing.T) {
	t.Parallel()
	foreign := smartCSVUnit(2, "foreign-package", model.ArchiveUnitMoved, "")
	foreign.RunID++
	r := smartArchiveCSVResponse{
		ctx: t.Context(), runID: 77,
		first: archive.SmartReportPage{
			UnitCount: 2,
			Units:     []model.ArchiveRunUnit{smartCSVUnit(1, "authorized-package", model.ArchiveUnitMoved, "")},
			Next:      "second",
		},
		readPage: func(context.Context, string) (archive.SmartReportPage, error) {
			return archive.SmartReportPage{Units: []model.ArchiveRunUnit{foreign}}, nil
		},
	}
	out := httptest.NewRecorder()
	defer func() {
		if got := recover(); got != http.ErrAbortHandler || strings.Contains(out.Body.String(), "foreign-package") {
			t.Fatalf("unexpected abort or disclosure: %v, %s", got, out.Body)
		}
	}()
	_ = r.VisitDownloadSmartArchivingPolicyRunReportResponse(out)
}

func TestUnitSmartArchiveCSVStopsPagingAfterClientWriteFailure(t *testing.T) {
	t.Parallel()
	for name, packageName := range map[string]string{"flush": "first", "large_write": strings.Repeat("x", 8192)} {
		t.Run(name, func(t *testing.T) {
			r := smartArchiveCSVResponse{
				ctx: t.Context(), runID: 77,
				first: archive.SmartReportPage{
					UnitCount: 2,
					Units:     []model.ArchiveRunUnit{smartCSVUnit(1, packageName, model.ArchiveUnitMoved, "")},
					Next:      "second",
				},
				readPage: func(context.Context, string) (archive.SmartReportPage, error) {
					t.Fatal("read another page after the connection failed")
					return archive.SmartReportPage{}, nil
				},
			}
			out := closedArchiveCSVConnection{httptest.NewRecorder()}
			storekit.Must(t, r.VisitDownloadSmartArchivingPolicyRunReportResponse(out))
		})
	}
}

type closedArchiveCSVConnection struct{ *httptest.ResponseRecorder }

func (closedArchiveCSVConnection) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestUnitSmartArchiveCSVAbortsAnIncompleteTransfer(t *testing.T) {
	t.Parallel()
	bad := smartCSVUnit(1, "malformed", model.ArchiveUnitMoved, "")
	bad.Candidate.Version = nil
	for name, units := range map[string][]model.ArchiveRunUnit{"missing": nil, "unreadable": {bad}} {
		t.Run(name, func(t *testing.T) {
			r := smartArchiveCSVResponse{ctx: t.Context(), runID: 77, first: archive.SmartReportPage{UnitCount: 1, Units: units}}
			defer func() {
				if got := recover(); got != http.ErrAbortHandler {
					t.Fatalf("report abort = %v, want %v", got, http.ErrAbortHandler)
				}
			}()
			_ = r.VisitDownloadSmartArchivingPolicyRunReportResponse(httptest.NewRecorder())
		})
	}
}

func TestUnitSmartArchiveCSVHonorsCancellationBeforeHeaders(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	out := httptest.NewRecorder()
	defer func() {
		if got := recover(); got != http.ErrAbortHandler || out.Header().Get("Content-Type") != "" {
			t.Fatalf("canceled report published or failed to abort: %v, %v", got, out.Header())
		}
	}()
	_ = (smartArchiveCSVResponse{ctx: ctx, runID: 77}).VisitDownloadSmartArchivingPolicyRunReportResponse(out)
}

func TestUnitSmartArchiveCSVStreamsEveryTerminalOutcome(t *testing.T) {
	t.Parallel()
	r := smartArchiveCSVResponse{
		ctx: t.Context(), runID: 77,
		first: archive.SmartReportPage{
			UnitCount: 5, Reason: model.ArchiveStopped,
			Units: []model.ArchiveRunUnit{
				smartCSVUnit(1, "one", model.ArchiveUnitMoved, ""),
				smartCSVUnit(2, "two,component", model.ArchiveUnitFailed, "blob_unavailable"),
			},
			Next: "next-page",
		},
		readPage: func(ctx context.Context, after string) (archive.SmartReportPage, error) {
			storekit.Same(t, "report cursor", "next-page", after)
			storekit.Must(t, ctx.Err())
			return archive.SmartReportPage{Units: []model.ArchiveRunUnit{
				smartCSVUnit(3, "three", model.ArchiveUnitSkipped, "already_archived"),
				smartCSVUnit(4, "four", model.ArchiveUnitDryRun, ""),
				smartCSVUnit(5, "five", model.ArchiveUnitPending, ""),
			}}, nil
		},
	}
	rec := httptest.NewRecorder()
	storekit.Must(t, r.VisitDownloadSmartArchivingPolicyRunReportResponse(rec))
	storekit.Same(t, "status", http.StatusOK, rec.Code)
	storekit.Same(t, "media type", "application/octet-stream", rec.Header().Get("Content-Type"))
	storekit.Same(t, "attachment", `attachment; filename="archive-77.csv"`, rec.Header().Get("Content-Disposition"))
	storekit.Same(t, "CSV rows", [][]string{
		{"repository", "packageType", "packageName", "version", "outcome", "reason"},
		{"old-npm", "npm", "one", "1.2.3", "archived", ""},
		{"old-npm", "npm", "two,component", "1.2.3", "failed", "blob_unavailable"},
		{"old-npm", "npm", "three", "1.2.3", "skipped", "already_archived"},
		{"old-npm", "npm", "four", "1.2.3", "dry_run", ""},
		{"old-npm", "npm", "five", "1.2.3", "unprocessed", "stop_requested"},
	}, storekit.Get[[][]string](t)(csv.NewReader(rec.Body).ReadAll()))
}

func TestUnitSmartArchiveCSVAbortsOnLateAuthorizationFailure(t *testing.T) {
	t.Parallel()
	r := smartArchiveCSVResponse{
		ctx: t.Context(), runID: 77,
		first: archive.SmartReportPage{
			UnitCount: 2,
			Units:     []model.ArchiveRunUnit{smartCSVUnit(1, "first", model.ArchiveUnitMoved, "")},
			Next:      "second-page",
		},
		readPage: func(context.Context, string) (archive.SmartReportPage, error) {
			return archive.SmartReportPage{}, kernel.ErrForbidden
		},
	}
	rec := httptest.NewRecorder()
	defer func() {
		if got := recover(); got != http.ErrAbortHandler {
			t.Fatalf("report abort = %v, want %v", got, http.ErrAbortHandler)
		}
		got := storekit.Get[[][]string](t)(csv.NewReader(rec.Body).ReadAll())
		if len(got) != 2 || got[1][2] != "first" {
			t.Fatalf("unexpected rows before transfer abort: %+v", got)
		}
	}()
	_ = r.VisitDownloadSmartArchivingPolicyRunReportResponse(rec)
}

func TestUnitSmartArchiveCSVRejectsMissingOutcomeData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		unit model.ArchiveRunUnit
	}{
		{"missing_version", model.ArchiveRunUnit{State: model.ArchiveUnitMoved}},
		{"pending_without_terminal_reason", smartCSVUnit(1, "one", model.ArchiveUnitPending, "")},
		{"unknown_state", smartCSVUnit(1, "one", "other", "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := smartArchiveCSVRecord(tc.unit, "")
			storekit.WantErr(t, err, kernel.ErrStore)
		})
	}
}

package retentionhttp

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// smartArchiveCSVResponse writes a terminal report whose first page has
// already been loaded. Each later page comes from the authorized run reader.
type smartArchiveCSVResponse struct {
	ctx      context.Context
	runID    int64
	first    archive.SmartReportPage
	readPage func(context.Context, string) (archive.SmartReportPage, error)
}

func (r smartArchiveCSVResponse) VisitDownloadSmartArchivingPolicyRunReportResponse(w http.ResponseWriter) error {
	if err := r.ctx.Err(); err != nil {
		r.abort(err)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="archive-%d.csv"`, r.runID))
	w.WriteHeader(http.StatusOK)

	out := csv.NewWriter(w)
	if err := out.Write([]string{"repository", "packageType", "packageName", "version", "outcome", "reason"}); err != nil {
		return nil
	}
	page, written := r.first, int64(0)
	for {
		if !r.writePage(out, page, &written) {
			return nil
		}
		if page.Next == "" {
			break
		}
		var err error
		page, err = r.readPage(r.ctx, page.Next)
		if err != nil {
			r.abort(err)
		}
	}
	if written != r.first.UnitCount {
		r.abort(fmt.Errorf("archive report ended before all selected versions: %w", kernel.ErrStore))
	}
	// Once the status is sent a store failure aborts the transfer. A failed
	// client write cannot be answered with a second response.
	return nil
}

func (r smartArchiveCSVResponse) writePage(out *csv.Writer, page archive.SmartReportPage, written *int64) bool {
	for _, unit := range page.Units {
		if err := r.ctx.Err(); err != nil {
			r.abort(err)
		}
		if unit.RunID != r.runID || unit.Ordinal != *written+1 || *written >= r.first.UnitCount {
			r.abort(fmt.Errorf("unexpected archive report unit: %w", kernel.ErrStore))
		}
		record, err := smartArchiveCSVRecord(unit, r.first.Reason)
		if err != nil {
			r.abort(err)
		}
		if err := out.Write(record); err != nil {
			return false
		}
		(*written)++
	}
	out.Flush()
	if out.Error() != nil {
		return false
	}
	if err := r.ctx.Err(); err != nil {
		r.abort(err)
	}
	return true
}

func (r smartArchiveCSVResponse) abort(err error) {
	httpkit.NoteCause(r.ctx, fmt.Errorf("archive CSV download aborted: %w", err))
	panic(http.ErrAbortHandler)
}

func smartArchiveCSVRecord(unit model.ArchiveRunUnit, termination model.ArchiveRunReason) ([]string, error) {
	version := unit.Candidate.Version
	if version == nil {
		return nil, fmt.Errorf("smart archive report unit has no package version: %w", kernel.ErrStore)
	}
	outcome, reason := string(unit.State), unit.Reason
	switch unit.State {
	case model.ArchiveUnitMoved, model.ArchiveUnitDryRun, model.ArchiveUnitSkipped, model.ArchiveUnitFailed:
	case model.ArchiveUnitPending:
		if termination == "" {
			return nil, fmt.Errorf("unprocessed archive report unit has no terminal reason: %w", kernel.ErrStore)
		}
		outcome, reason = "unprocessed", string(termination)
	default:
		return nil, fmt.Errorf("archive report unit has an unknown outcome: %w", kernel.ErrStore)
	}
	pkg := version.Package
	return []string{pkg.Repository.Key, string(pkg.Repository.PackageType), pkg.Name, version.Version, outcome, reason}, nil
}

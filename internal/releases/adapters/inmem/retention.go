package inmem

import (
	"cmp"
	"context"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

func (b bundleStore) retention() *memtx.Table[int, model.BundleRetentionConfig] {
	return memtx.TableOf[int, model.BundleRetentionConfig](b.s.Store, "bundle_retention_config")
}

func (b bundleStore) RetentionConfig(ctx context.Context) (model.BundleRetentionConfig, error) {
	var out model.BundleRetentionConfig
	err := b.s.Do(ctx, func() error {
		out, _ = b.retention().Get(1)
		return nil
	})
	return out, err
}

func (b bundleStore) PutRetentionConfig(ctx context.Context, c model.BundleRetentionConfig) error {
	return b.s.Do(ctx, func() error {
		b.retention().Put(1, c)
		return nil
	})
}

// auditOrder orders audits ascending by o, then by time and insertion, as
// the SQL store's index columns do.
func auditOrder(o port.AuditOrder) func(x, y bundleAudit) int {
	return func(x, y bundleAudit) int {
		var field int
		switch o {
		case port.AuditByBundleName:
			field = strings.Compare(x.Audit.BundleName, y.Audit.BundleName)
		case port.AuditByBundleVersion:
			field = strings.Compare(x.Audit.BundleVersion, y.Audit.BundleVersion)
		case port.AuditByOperation:
			field = strings.Compare(string(x.Audit.Operation), string(y.Audit.Operation))
		case port.AuditByCreatedBy:
			field = strings.Compare(x.Audit.CreatedBy, y.Audit.CreatedBy)
		}
		return cmp.Or(field, x.Audit.Created.Compare(y.Audit.Created), cmp.Compare(x.ID, y.ID))
	}
}

func (b bundleStore) AuditPage(
	ctx context.Context, q port.AuditQuery,
) ([]model.BundleRetentionAudit, int, error) {
	q, err := q.Normalize()
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	var (
		out   []model.BundleRetentionAudit
		total int
	)
	err = b.s.Do(ctx, func() error {
		order := auditOrder(q.OrderBy)
		rows := b.audits().Sorted(nil, func(x, y bundleAudit) int {
			if q.Direction == port.Descending {
				return order(y, x)
			}
			return order(x, y)
		})
		total = len(rows)
		rows = rows[min(q.Offset, total):]
		for _, r := range rows[:min(q.Limit, len(rows))] {
			out = append(out, r.Audit)
		}
		return nil
	})
	return out, total, err
}

func (b bundleStore) Candidates(
	ctx context.Context, q port.CandidateQuery,
) ([]model.RetentionCandidate, int, error) {
	var (
		out   []model.RetentionCandidate
		total int
	)
	err := b.s.Do(ctx, func() error {
		versions := b.bundles().Sorted(nil, nil)
		history := make([]model.RetentionCandidate, 0, len(versions))
		for _, v := range versions {
			history = append(history, model.RetentionCandidate{
				BundleName: v.Name, BundleVersion: v.Version, Created: v.Created,
				Keep: b.keeps().Has(bundleKey{v.Name, v.Version}),
			})
		}
		var err error
		out, total, err = port.SelectCandidates(history, q)
		return err //nolint:wrapcheck // already a store sentinel
	})
	return out, total, err
}

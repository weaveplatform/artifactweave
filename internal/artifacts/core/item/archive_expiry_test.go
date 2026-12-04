package item

import (
	"math"
	"testing"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func TestUnitArchiveCalendarExpiry(t *testing.T) {
	january := func(year int) time.Time {
		return time.Date(year, time.January, 31, 23, 14, 57, 123456000, time.UTC)
	}
	date := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 23, 14, 57, 123456000, time.UTC)
	}
	for _, tc := range []struct {
		name     string
		at, want time.Time
		months   int
	}{
		{"common February", january(2026), date(2026, time.February, 28), 1},
		{"leap February", january(2028), date(2028, time.February, 29), 1},
		{"no cumulative clamp across months", january(2026), date(2026, time.March, 31), 2},
		{"year rollover", date(2026, time.December, 31), date(2027, time.February, 28), 2},
		{"UTC date wins over caller local date", january(2028).In(time.FixedZone("east", 2*60*60)), date(2028, time.February, 29), 1},
		{"zero is indefinite", january(2028), time.Time{}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := storekit.Get[time.Time](t)(archiveExpiry(artapi.ArchiveRequest{ExpirationMonths: tc.months}, tc.at))
			storekit.Same(t, "clamped expiry", tc.want, got)
		})
	}
	_, err := archiveExpiry(artapi.ArchiveRequest{ExpirationMonths: math.MaxInt}, january(2026))
	storekit.WantErr(t, err, kernel.ErrInvalid)
	last := time.UnixMicro(math.MaxInt64).UTC()
	afterRange := last.AddDate(0, -1, 0).Add(time.Second)
	_, err = archiveExpiry(artapi.ArchiveRequest{ExpirationMonths: 1}, afterRange)
	storekit.WantErr(t, err, kernel.ErrInvalid)
}

func TestAccArchiveMoveExpiryStartsAtPublication(t *testing.T) {
	w, dst, req, _, _ := seedArchiveVersion(t)
	ctx := t.Context()
	published := time.Date(2028, time.January, 31, 23, 42, 3, 456000, time.UTC)
	expected := time.Date(2028, time.February, 29, 23, 42, 3, 456000, time.UTC)
	w.svc.Now = func() time.Time { return published }
	move := NewArchiveMover(w.db, w.svc, dst, nil)
	req.ExpirationMonths = 1
	_, err := move.Move(ctx, req, true, archiveChecks(t, w))
	storekit.WantErr(t, err, kernel.ErrInvalid)
	req.ExpiresAt = time.Time{}
	req.ExpirationMonths = -1
	_, err = move.Move(ctx, req, true, archiveChecks(t, w))
	storekit.WantErr(t, err, kernel.ErrInvalid)
	req.ExpirationMonths = 1
	result := storekit.Get[artapi.ArchiveResult](t)(move.Move(ctx, req, true, archiveChecks(t, w)))
	storekit.Same(t, "published files", int64(2), result.Files)
	rows := storekit.Pages(t, 1, func(p kernel.Page) ([]model.ArchivedItem, string, error) {
		return w.db.ArchivedItems().Items(ctx, port.ArchivedFilter{ExecutionID: req.ExecutionID}, p)
	})
	storekit.Same(t, "both records archived", 2, len(rows))
	for _, record := range rows {
		storekit.Same(t, "archive time from actual publication", published, record.ArchivedAt)
		storekit.Same(t, "same policy deadline across version", expected, record.ExpiresAt)
	}
}

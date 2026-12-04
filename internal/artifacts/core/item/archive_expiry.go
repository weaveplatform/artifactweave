package item

import (
	"fmt"
	"math"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func archiveExpiry(req artapi.ArchiveRequest, archivedAt time.Time) (time.Time, error) {
	if req.ExpirationMonths == 0 {
		return req.ExpiresAt, nil
	}
	at := archivedAt.UTC()
	// The store persists signed Unix microseconds. Bound the month addition
	// before doing time arithmetic so extreme policy values cannot wrap.
	last := time.UnixMicro(math.MaxInt64).UTC()
	available := (last.Year()-at.Year())*12 + int(last.Month()) - int(at.Month())
	if req.ExpirationMonths > available {
		return time.Time{}, fmt.Errorf("archive expiry exceeds the timestamp range: %w", kernel.ErrInvalid)
	}
	hour, minute, second := at.Clock()
	month := time.Date(at.Year(), at.Month(), 1, hour, minute, second, at.Nanosecond(), time.UTC).
		AddDate(0, req.ExpirationMonths, 0)
	day := min(at.Day(), month.AddDate(0, 1, -1).Day())
	expires := month.AddDate(0, 0, day-1)
	if expires.After(last) {
		return time.Time{}, fmt.Errorf("archive expiry exceeds the timestamp range: %w", kernel.ErrInvalid)
	}
	return expires, nil
}

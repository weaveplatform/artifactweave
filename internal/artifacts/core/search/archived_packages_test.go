package search

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func archivedPackageSource(store *archivePages) ArchivedVersionPage {
	return func(ctx context.Context, page kernel.Page) ([]model.ArchivedItem, string, error) {
		return store.Items(ctx, port.ArchivedFilter{}, page)
	}
}

func TestUnitArchivedPackagesFilterAndGroupCopiesAcrossPages(t *testing.T) {
	now := time.UnixMilli(9000)
	pkg := func(id, at, execution int64, repo, kind, name, version string) model.ArchivedItem {
		r := archiveRecord(id, "file", 1)
		r.Item.RepoKey = repo
		r.PackageType, r.PackageName, r.PackageVersion = kind, name, version
		r.ArchivedAt, r.ExecutionID = time.UnixMilli(at), execution
		r.ManifestName = fmt.Sprintf("%s-%s-%d.json", name, version, id)
		return r
	}
	old := pkg(1, 2000, 11, "libs", "npm", "@team/widget", "1.1")
	current := pkg(2, 5000, 12, "libs", "npm", "@team/widget", "1.1")
	// Only one record of each archived version carries its manifest name.
	second := pkg(3, 5000, 12, "libs", "npm", "@team/widget", "1.1")
	second.ManifestName = ""
	outside := pkg(4, 5001, 99, "libs", "npm", "@team/widget", "1.1")
	foreign := pkg(5, 5000, 77, "other", "npm", "@team/widget", "1.1")
	wrongType := pkg(6, 5000, 77, "libs", "maven", "@team/widget", "1.1")
	wrongName := pkg(7, 5000, 77, "libs", "npm", "@other/widget", "1.1")
	expired := pkg(8, 4000, 77, "libs", "npm", "@team/widget", "1.1")
	expired.ExpiresAt = now.Add(-time.Microsecond)
	version := pkg(9, 4000, 77, "libs", "npm", "@team/widget", "2.0")
	noPackage := archiveRecord(10, "not-a-package", 1)
	s := &archivePages{pages: [][]model.ArchivedItem{{old, current, foreign}, {second, outside, wrongType, wrongName, expired, version, noPackage}}}
	got, err := ArchivedPackages(t.Context(), archivedPackageSource(s), artifactsapi.ArchivedPackageQuery{
		PackageType: "npm", Repositories: []string{"libs"}, Name: "@team/widg?t", Version: new("1.*"),
		TimeFrom: new(int64(2000)), TimeTo: new(int64(5000)),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, 0, len(got))
	for _, result := range got {
		ids = append(ids, result.ExecutionID)
	}
	if !slices.Equal(ids, []int64{12, 11}) || got[0].ArchiveTime.UnixMilli() != 5000 || got[0].ManifestName != current.ManifestName {
		t.Fatalf("unexpected archived versions %+v", got)
	}
	// An empty repository list and no name select everything in scope, as
	// PackageArchiveSearchCriteria allows (#2231 D5).
	all, err := ArchivedPackages(t.Context(), archivedPackageSource(&archivePages{pages: s.pages}),
		artifactsapi.ArchivedPackageQuery{PackageType: "NPM"}, now)
	if err != nil {
		t.Fatal(err)
	}
	storekit.Same(t, "every unexpired npm version in scope", 6, len(all))
}

// TestUnitArchivedPackagesRejectBadQueriesBeforeReading checks the 400
// messages of PackageArchiveSearchCriteria.validate (7.161.26).
func TestUnitArchivedPackagesRejectBadQueriesBeforeReading(t *testing.T) {
	good := artifactsapi.ArchivedPackageQuery{PackageType: "npm", Name: "widget", Repositories: []string{"libs"}}
	for name, tc := range map[string]struct {
		adjust  func(*artifactsapi.ArchivedPackageQuery)
		message string
	}{
		"blank_type":    {func(q *artifactsapi.ArchivedPackageQuery) { q.PackageType = " " }, "Package type cannot be blank"},
		"invalid_kind":  {func(q *artifactsapi.ArchivedPackageQuery) { q.PackageType = "madeup" }, "Invalid packageType value: 'madeup'"},
		"blank_repo":    {func(q *artifactsapi.ArchivedPackageQuery) { q.Repositories = []string{"libs", ""} }, "Repositories cannot contain blank values"},
		"wildcard_repo": {func(q *artifactsapi.ArchivedPackageQuery) { q.Repositories = []string{"libs*"} }, "archived package search requires original repository keys"},
		"empty_version": {func(q *artifactsapi.ArchivedPackageQuery) { q.Version = new("") }, "archived package name and version patterns must be printable"},
		"negative_from": {func(q *artifactsapi.ArchivedPackageQuery) { q.TimeFrom = new(int64(-1)) }, "Archive time cannot be negative"},
		"negative_to":   {func(q *artifactsapi.ArchivedPackageQuery) { q.TimeTo = new(int64(-1)) }, "Archive time cannot be negative"},
		"reversed_time": {
			func(q *artifactsapi.ArchivedPackageQuery) { q.TimeFrom = new(int64(2)); q.TimeTo = new(int64(1)) },
			"Param 'archiveTimeTo' should be greater or equal to 'archiveTimeFrom'",
		},
	} {
		t.Run(name, func(t *testing.T) {
			q := good
			tc.adjust(&q)
			_, err := ArchivedPackages(t.Context(), nil, q, time.Now())
			refused, ok := errors.AsType[*artifactsapi.ArchivedPackageQueryError](err)
			if !ok || !errors.Is(err, kernel.ErrInvalid) || refused.Message != tc.message {
				t.Fatalf("query %+v: %v, want %q", q, err, tc.message)
			}
		})
	}
	s := &archivePages{err: kernel.ErrConflict}
	if _, err := ArchivedPackages(t.Context(), archivedPackageSource(s), good, time.Now()); !errors.Is(err, kernel.ErrConflict) {
		t.Fatal(err)
	}
}

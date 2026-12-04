package search

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ArchivedVersionPage reads one ID-ordered metadata page within the
// caller's authorized scope.
type ArchivedVersionPage func(context.Context, kernel.Page) ([]model.ArchivedItem, string, error)

// ArchivedPackages groups files of an archived version after the scope and
// request predicates. The order breaks time ties by original coordinates.
func ArchivedPackages(ctx context.Context, read ArchivedVersionPage, q artifactsapi.ArchivedPackageQuery, now time.Time) ([]artifactsapi.ArchivedPackageVersion, error) {
	if err := validateArchivedPackageQuery(q); err != nil {
		return nil, err
	}
	name, version := Wildcard(&q.Name), Wildcard(q.Version)
	types := repo.PackageTypesNamed(q.PackageType)
	seen := make(map[artifactsapi.ArchivedPackageVersion]struct{})
	versions := []artifactsapi.ArchivedPackageVersion{}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("scan archived package versions: %w", err)
		}
		rows, next, err := read(ctx, page)
		if err != nil {
			return nil, fmt.Errorf("read archived package page: %w", err)
		}
		for _, row := range rows {
			if !publishedPackage(row, q, types, now) || !Matches(name, row.PackageName) || !Matches(version, row.PackageVersion) {
				continue
			}
			entry := artifactsapi.ArchivedPackageVersion{
				Namespace: row.Namespace, Repository: row.Item.RepoKey, PackageType: row.PackageType, Name: row.PackageName,
				Version: row.PackageVersion, ArchiveTime: row.ArchivedAt.UTC(), ExecutionID: row.ExecutionID,
			}
			if _, ok := seen[entry]; !ok {
				seen[entry] = struct{}{}
				versions = append(versions, entry)
			}
		}
		if next == "" {
			break
		}
		page.After = next
	}
	slices.SortFunc(versions, compareArchivedVersions)
	return versions, nil
}

func publishedPackage(row model.ArchivedItem, q artifactsapi.ArchivedPackageQuery, types []repo.PackageType, now time.Time) bool {
	if row.PackageName == "" || row.PackageVersion == "" || row.ArchivedAt.IsZero() || row.Expired(now) {
		return false
	}
	if !slices.Contains(q.Repositories, row.Item.RepoKey) || !slices.Contains(types, repo.PackageType(row.PackageType)) {
		return false
	}
	stamp := row.ArchivedAt.UnixMilli()
	return (q.TimeFrom == nil || stamp >= *q.TimeFrom) && (q.TimeTo == nil || stamp <= *q.TimeTo)
}

func validateArchivedPackageQuery(q artifactsapi.ArchivedPackageQuery) error {
	if len(q.Repositories) == 0 || !archiveQueryValue(q.Name) {
		return invalid("archived package search requires repositories and a package name", nil)
	}
	known := slices.Concat(repo.AllowedPackageTypes(repo.Local), repo.AllowedPackageTypes(repo.Federated))
	if !archiveQueryValue(q.PackageType) || !slices.ContainsFunc(repo.PackageTypesNamed(q.PackageType), func(typ repo.PackageType) bool {
		return slices.Contains(known, typ)
	}) {
		return invalid("archived package search requires a supported package type", nil)
	}
	for _, key := range q.Repositories {
		if !archiveQueryValue(key) || strings.ContainsAny(key, "/*?\\") {
			return invalid("archived package search requires original repository keys", nil)
		}
	}
	if q.Version != nil && !archiveQueryValue(*q.Version) {
		return invalid("archived package version pattern must be nonempty", nil)
	}
	if q.TimeFrom != nil && q.TimeTo != nil && *q.TimeFrom > *q.TimeTo {
		return invalid("archiveTimeFrom must be at or before archiveTimeTo", nil)
	}
	return nil
}

func archiveQueryValue(s string) bool {
	return strings.TrimSpace(s) != "" && !strings.ContainsFunc(s, unicode.IsControl)
}

func compareArchivedVersions(a, b artifactsapi.ArchivedPackageVersion) int {
	return cmp.Or(
		b.ArchiveTime.Compare(a.ArchiveTime),
		strings.Compare(a.Namespace, b.Namespace),
		strings.Compare(a.Repository, b.Repository),
		strings.Compare(a.PackageType, b.PackageType),
		strings.Compare(a.Name, b.Name),
		strings.Compare(a.Version, b.Version),
		cmp.Compare(b.ExecutionID, a.ExecutionID),
	)
}

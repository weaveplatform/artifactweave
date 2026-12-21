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
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ArchivedVersionPage reads one ID-ordered metadata page within the
// caller's authorized scope.
type ArchivedVersionPage func(context.Context, kernel.Page) ([]model.ArchivedItem, string, error)

// ArchivedPackageSearcher serves the Smart Archiving package search over the
// manifest records in scope; only the manifest records are read, one per
// archived version, and never cold content.
func ArchivedPackageSearcher(store interface{ ArchivedItems() port.ArchivedItemStore }, now func() time.Time) artifactsapi.ArchivedPackageSearch {
	return func(ctx context.Context, scope artifactsapi.ArchivedScope, q artifactsapi.ArchivedPackageQuery) ([]artifactsapi.ArchivedPackageVersion, error) {
		filter := port.ArchivedFilter{
			Project:       &model.ArchivedProject{Key: scope.ProjectKey, Incarnation: scope.Incarnation},
			ManifestsOnly: true,
		}
		return ArchivedPackages(ctx, func(ctx context.Context, page kernel.Page) ([]model.ArchivedItem, string, error) {
			return store.ArchivedItems().Items(ctx, filter, page) //nolint:wrapcheck // ArchivedPackages names the read
		}, q, now())
	}
}

// ArchivedPackages lists archived versions from their manifest records after
// the scope and request predicates. The order breaks time ties by original
// coordinates.
func ArchivedPackages(ctx context.Context, read ArchivedVersionPage, q artifactsapi.ArchivedPackageQuery, now time.Time) ([]artifactsapi.ArchivedPackageVersion, error) {
	if err := validateArchivedPackageQuery(q); err != nil {
		return nil, err
	}
	if strings.TrimSpace(q.Name) == "" {
		q.Name = "*"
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
			if row.ManifestName == "" || !publishedPackage(row, q, types, now) || !Matches(name, row.PackageName) || !Matches(version, row.PackageVersion) {
				continue
			}
			entry := artifactsapi.ArchivedPackageVersion{
				Namespace: row.Namespace, Repository: row.Item.RepoKey, PackageType: row.PackageType, Name: row.PackageName,
				Version: row.PackageVersion, ArchiveTime: row.ArchivedAt.UTC(), ExecutionID: row.ExecutionID,
				ManifestName: row.ManifestName,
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
	if len(q.Repositories) != 0 && !slices.Contains(q.Repositories, row.Item.RepoKey) || !slices.Contains(types, repo.PackageType(row.PackageType)) {
		return false
	}
	stamp := row.ArchivedAt.UnixMilli()
	return (q.TimeFrom == nil || stamp >= *q.TimeFrom) && (q.TimeTo == nil || stamp <= *q.TimeTo)
}

func refused(msg string) error { return &artifactsapi.ArchivedPackageQueryError{Message: msg} }

// validateArchivedPackageQuery answers with PackageArchiveSearchCriteria.validate's
// messages (7.161.26 [S]). As there, an empty repository list or a missing name
// means every repository or package in scope.
func validateArchivedPackageQuery(q artifactsapi.ArchivedPackageQuery) error {
	if strings.TrimSpace(q.PackageType) == "" {
		return refused("Package type cannot be blank")
	}
	// The local types alone: every type a federated repository holds a
	// package index for is a local type too. The federated class also
	// accepts the remote-only types (VCS, P2, AI Editor Extensions, JetBrains
	// Plugins, NIM), whose repositories index no packages, and naming them
	// here would change this answer with no 7.x evidence for it (#2577).
	known := repo.AllowedPackageTypes(repo.Local)
	if !archiveQueryValue(q.PackageType) || !slices.ContainsFunc(repo.PackageTypesNamed(q.PackageType), func(typ repo.PackageType) bool {
		return slices.Contains(known, typ)
	}) {
		return refused(fmt.Sprintf("Invalid packageType value: '%s'", q.PackageType))
	}
	for _, key := range q.Repositories {
		if strings.TrimSpace(key) == "" {
			return refused("Repositories cannot contain blank values")
		}
		if !archiveQueryValue(key) || strings.ContainsAny(key, "/*?\\") {
			return refused("archived package search requires original repository keys")
		}
	}
	if q.Name != "" && !archiveQueryValue(q.Name) || q.Version != nil && !archiveQueryValue(*q.Version) {
		return refused("archived package name and version patterns must be printable")
	}
	if q.TimeFrom != nil && *q.TimeFrom < 0 || q.TimeTo != nil && *q.TimeTo < 0 {
		return refused("Archive time cannot be negative")
	}
	if q.TimeFrom != nil && q.TimeTo != nil && *q.TimeFrom > *q.TimeTo {
		return refused("Param 'archiveTimeTo' should be greater or equal to 'archiveTimeFrom'")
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

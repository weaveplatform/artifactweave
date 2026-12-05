package archive

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func TestUnitArchiveRevalidationRefusesInvalidSnapshotsAndUnavailableIndexes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	at := storekit.At(1)
	index, version := packagePreviewIndex(at)
	items := []CandidateItem{{ID: 100, Repository: "libs-local", Path: "widget.pom"}}
	file := Candidate{Items: items}
	pkg := Candidate{Items: items, Version: &version}
	legacy := archivePolicy(model.ArchiveRetentionV1, `{"aqlQuery":"items.find({})"}`)
	smart := archivePolicy(model.ArchiveSmartV2, smartPreviewCriteria)
	corruptLegacy := archivePolicy(model.ArchiveRetentionV1, "{")
	index.refresh = func(artifactsapi.IndexVersion) (artifactsapi.IndexVersion, error) {
		return artifactsapi.IndexVersion{}, kernel.ErrStore
	}
	sel := Selector{
		Tx: previewTx{}, PackageIndex: index,
		Items: func(context.Context, artifactsapi.ArchiveItemQuery) ([]artifactsapi.ArchiveItem, error) {
			return nil, kernel.ErrStore
		},
	}
	for _, tc := range []struct {
		name string
		sel  Selector
		p    model.ArchivePolicy
		c    Candidate
		want error
	}{
		{"standalone_in_smart_run", sel, smart, file, kernel.ErrStore},
		{"unreadable_legacy_snapshot", sel, corruptLegacy, file, kernel.ErrInvalid},
		{"invalid_legacy_form", sel, archivePolicy(model.ArchiveRetentionV1, `{"searchCriteriaForm":{"includedProperties":{"operator":5}}}`), file, kernel.ErrInvalid},
		{"truncated_legacy_form", sel, archivePolicy(model.ArchiveRetentionV1, `{"searchCriteriaForm":{"includedProperties":`), file, kernel.ErrInvalid},
		{"item_store_error", sel, legacy, file, kernel.ErrStore},
		{"version_index_missing", Selector{}, smart, pkg, kernel.ErrStore},
		{"version_index_unavailable", sel, smart, pkg, kernel.ErrStore},
		{"package_policy_corrupt", sel, corruptLegacy, pkg, kernel.ErrInvalid},
		{"unknown_policy_family", sel, archivePolicy("unknown", "{}"), pkg, kernel.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storekit.WantErr(t, tc.sel.Revalidate(ctx, tc.p, at, tc.c), tc.want)
		})
	}

	t.Run("refresh_refuses_missing_store_or_policy", func(t *testing.T) {
		_, err := (Selector{}).refreshPackage(ctx, smart, at, pkg)
		storekit.WantErr(t, err, kernel.ErrStore)
		_, err = sel.refreshPackage(ctx, corruptLegacy, at, pkg)
		storekit.WantErr(t, err, kernel.ErrInvalid)
	})
	t.Run("refresh_refuses_inconsistent_file_page", func(t *testing.T) {
		index.refresh = func(v artifactsapi.IndexVersion) (artifactsapi.IndexVersion, error) {
			v.MutationRevision = "new but files are stale"
			return v, nil
		}
		_, err := sel.refreshPackage(ctx, smart, at, pkg)
		storekit.WantErr(t, err, kernel.ErrConflict)
	})
}

func TestUnitArchiveRevalidationRejectsInvalidSmartPackageCriteria(t *testing.T) {
	t.Parallel()
	at := storekit.At(1)
	index, version := packagePreviewIndex(at)
	sel := Selector{Tx: previewTx{}, PackageIndex: index}
	for _, tc := range []struct{ extra, label, project string }{
		{`,"keepLastNVersions":-1`, "must be nonnegative", ""},
		{`,"includeAllProjects":true`, "only global policies", "alpha"},
		{`,"excludedRepos":[""]`, "nonempty strings", ""},
		{`,"excludedPackages":["pkg*"]`, "exact names only", ""},
		{`,"includedPackageVersions":["*mid*"]`, "wildcard on one end", ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			p := archivePolicy(model.ArchiveSmartV2,
				fmt.Sprintf(`{"packageTypes":["npm"],"repos":["repo"],"includedPackages":["pkg"]%s}`, tc.extra))
			p.ProjectKey = tc.project
			err := sel.Revalidate(t.Context(), p, at, Candidate{Version: &version})
			if !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(err.Error(), tc.label) {
				t.Fatalf("wrong criteria rejection: %v", err)
			}
		})
	}
	p := archivePolicy(model.ArchiveSmartV2, `{"packageTypes":["unknown-archive-format"],"repos":["repo"],"includedPackages":["pkg"]}`)
	storekit.WantErr(t, sel.Revalidate(t.Context(), p, at, Candidate{Version: &version}), kernel.ErrInvalid)
}

func TestUnitArchiveRevalidationBoundsLegacyQueryLength(t *testing.T) {
	t.Parallel()
	at := storekit.At(1)
	p := archivePolicy(model.ArchiveRetentionV1, fmt.Sprintf(
		`{"searchCriteriaForm":{"includedRepositories":{"values":["%s"]}}}`,
		strings.Repeat("a", artifactsapi.MaxAQLQueryLength),
	))
	selector := Selector{Tx: previewTx{}, Items: func(context.Context, artifactsapi.ArchiveItemQuery) ([]artifactsapi.ArchiveItem, error) {
		t.Fatal("oversized query reached the item index")
		return nil, nil
	}}
	err := selector.Revalidate(t.Context(), p, at, Candidate{Items: []CandidateItem{{ID: 1, Repository: "repo", Path: "file"}}})
	storekit.WantErr(t, err, kernel.ErrInvalid)
}

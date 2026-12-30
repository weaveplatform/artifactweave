package archive

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

type previewIndex struct {
	repository artifactsapi.IndexRepository
	packages   []artifactsapi.IndexPackage
	versions   []artifactsapi.IndexVersion
	files      map[int64][]artifactsapi.IndexFile
	refresh    func(artifactsapi.IndexVersion) (artifactsapi.IndexVersion, error)
	query      artifactsapi.IndexRepositoryQuery
	filePages  []string
	err        error
}

func (i *previewIndex) Repositories(_ context.Context, q artifactsapi.IndexRepositoryQuery, p kernel.Page) ([]artifactsapi.IndexRepository, string, error) {
	i.query = q
	if i.err != nil {
		return nil, "", i.err
	}
	if p.After == "" {
		return nil, "more-repos", nil
	}
	return []artifactsapi.IndexRepository{i.repository}, "", nil
}

func (i *previewIndex) Packages(_ context.Context, _ artifactsapi.IndexRepository, _ kernel.Page) ([]artifactsapi.IndexPackage, string, error) {
	return i.packages, "", nil
}

func (i *previewIndex) Versions(_ context.Context, _ artifactsapi.IndexPackage, _ int, _ kernel.Page) ([]artifactsapi.IndexVersion, string, error) {
	return i.versions, "", nil
}

func (i *previewIndex) Version(_ context.Context, v artifactsapi.IndexVersion, _ int) (artifactsapi.IndexVersion, error) {
	if i.refresh != nil {
		return i.refresh(v)
	}
	return v, nil
}

// VersionsOfFile completes the contract; no archive selection reads it.
func (i *previewIndex) VersionsOfFile(context.Context, string, string) ([]artifactsapi.IndexVersion, error) {
	return nil, nil
}

func (i *previewIndex) Files(_ context.Context, v artifactsapi.IndexVersion, _ map[string][]string, p kernel.Page) ([]artifactsapi.IndexFile, string, error) {
	i.filePages = append(i.filePages, p.After)
	items := i.files[v.ID]
	if len(items) < 2 {
		return items, "", nil
	}
	if p.After == "" {
		return items[:1], "more-files", nil
	}
	return items[1:], "", nil
}

const smartPreviewCriteria = `{"packageTypes":["maven"],"repos":["libs*"],"excludedRepos":["libs-test"],
"includedPackages":["widget"],"excludedPackages":["widget-excluded"],"includedPackageVersions":["1.*"],
"excludedPackageVersions":["1.5"],"includedProjects":["default","release"],"keepLastNVersions":1,
"includedProperties":{"state":["ready"]},"excludedProperties":{"pin":["keep"]},
"createdBeforeInDays":3,"lastDownloadedBeforeInDays":3}`

func packagePreviewIndex(at time.Time) (*previewIndex, artifactsapi.IndexVersion) {
	r := artifactsapi.IndexRepository{Key: "libs-local", PackageType: repo.Maven, Class: repo.Local}
	p := artifactsapi.IndexPackage{Repository: r, ID: 1, Name: "widget"}
	v := artifactsapi.IndexVersion{Package: p, ID: 10, Version: "1.0", Created: at.Add(-96 * time.Hour), MutationRevision: "rev1"}
	return &previewIndex{
		repository: r,
		packages:   []artifactsapi.IndexPackage{p, {Name: "widget-excluded"}, {Name: "mismatch"}},
		versions: []artifactsapi.IndexVersion{
			v, {Version: "1.3", Protected: true}, {Version: "1.5"}, {Version: "2.0"},
		},
		files: map[int64][]artifactsapi.IndexFile{
			v.ID: {
				{Version: v, ID: 100, Path: "widget.pom", Size: 3, Lead: &artifactsapi.IndexLead{Found: true, Single: true, Rank: 1}},
				{
					Version: v, ID: 101, Path: "widget.jar", Size: 5, Lead: &artifactsapi.IndexLead{Found: true, Single: true, Rank: 2},
					Properties: map[string][]string{"state": {"ready"}},
				},
			},
		},
	}, v
}

func TestUnitArchiveSmartPreviewUsesWholeVersionsAndScopedPages(t *testing.T) {
	at := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	index, v := packagePreviewIndex(at)
	s := Selector{Tx: previewTx{}, PackageIndex: index}
	got, err := s.Select(t.Context(), archivePolicy(model.ArchiveSmartV2, smartPreviewCriteria), at)
	if err != nil || len(got) != 1 || got[0].Version == nil || got[0].Version.ID != v.ID {
		t.Fatalf("whole-version selection = %+v, %v", got, err)
	}
	want := []CandidateItem{{ID: 100, Repository: "libs-local", Path: "widget.pom", Size: 3}, {ID: 101, Repository: "libs-local", Path: "widget.jar", Size: 5}}
	if !reflect.DeepEqual(got[0].Items, want) || !slices.Equal(index.filePages, []string{"", "more-files"}) {
		t.Fatalf("items %+v from pages %v; want %+v across both pages", got[0].Items, index.filePages, want)
	}
	q := index.query
	if q.AllProjects || !slices.Equal(q.Projects, []string{"", "release"}) ||
		!slices.Equal(q.Repositories, []string{"libs*"}) || !slices.Equal(q.ExcludedRepositories, []string{"libs-test"}) ||
		!slices.Equal(q.PackageTypes, []repo.PackageType{repo.Maven}) {
		t.Fatalf("unexpected index scope: %+v", q)
	}
}

func TestUnitArchivePreviewRefusesIncompleteOrIneligibleVersions(t *testing.T) {
	at := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		adjust func(*previewIndex, artifactsapi.IndexVersion)
		err    error
	}{
		"repository_read": {func(i *previewIndex, _ artifactsapi.IndexVersion) { i.err = kernel.ErrNotFound }, kernel.ErrNotFound},
		"revision_changed_between_pages": {func(i *previewIndex, v artifactsapi.IndexVersion) {
			i.files[v.ID][1].Version.MutationRevision = "rev2"
		}, kernel.ErrConflict},
		"changed_protection_after_read": {func(i *previewIndex, _ artifactsapi.IndexVersion) {
			i.refresh = func(v artifactsapi.IndexVersion) (artifactsapi.IndexVersion, error) {
				v.Protected = true
				return v, nil
			}
		}, kernel.ErrConflict},
		"refresh_error": {func(i *previewIndex, _ artifactsapi.IndexVersion) {
			i.refresh = func(v artifactsapi.IndexVersion) (artifactsapi.IndexVersion, error) { return v, kernel.ErrNotFound }
		}, kernel.ErrNotFound},
		"mixed_lead_contracts":    {func(i *previewIndex, v artifactsapi.IndexVersion) { i.files[v.ID][0].Lead.Single = false }, kernel.ErrStore},
		"cached_file":             {func(i *previewIndex, v artifactsapi.IndexVersion) { i.files[v.ID][0].Cached = true }, nil},
		"recent_nonlead_download": {func(i *previewIndex, v artifactsapi.IndexVersion) { i.files[v.ID][0].LastDownloaded = at }, nil},
		"no_leads": {func(i *previewIndex, v artifactsapi.IndexVersion) {
			i.files[v.ID][0].Lead = nil
			i.files[v.ID][1].Lead = nil
		}, nil},
		"secondary_lead_veto": {func(i *previewIndex, v artifactsapi.IndexVersion) {
			i.files[v.ID][0].Lead.Single = false
			i.files[v.ID][1].Lead.Single = false
		}, nil},
		"pinned_winning_lead": {func(i *previewIndex, v artifactsapi.IndexVersion) {
			i.files[v.ID][0].Lead.Rank = 2
			i.files[v.ID][0].Lead.TieBreak = "wins"
			i.files[v.ID][0].Properties = map[string][]string{"state": {"ready"}, "pin": {"keep"}}
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			index, v := packagePreviewIndex(at)
			tc.adjust(index, v)
			s := Selector{Tx: previewTx{}, PackageIndex: index}
			got, err := s.Preview(t.Context(), archivePolicy(model.ArchiveSmartV2, smartPreviewCriteria), at)
			if got != (Estimate{}) || !errors.Is(err, tc.err) {
				t.Fatalf("preview = %+v, %v; want zero estimate and %v", got, err, tc.err)
			}
		})
	}
}

func TestUnitArchiveLegacyPackageCutoffs(t *testing.T) {
	const criteria = `{"packageRetention":true,"packageSearchCriteriaForm":{
"componentName":"wid*","version":"1.?","createdBefore":20000,"downloadedBefore":20000}}`
	at := time.UnixMilli(20000)
	for name, tc := range map[string]struct {
		created, downloaded time.Time
		count               int64
	}{
		"older_never_downloaded": {created: at.Add(-time.Second), count: 2},
		"created_on_cutoff":      {created: at},
		"downloaded_on_cutoff":   {created: at.Add(-time.Second), downloaded: at},
	} {
		t.Run(name, func(t *testing.T) {
			index, v := packagePreviewIndex(at)
			v.Created = tc.created
			for n := range index.files[v.ID] {
				index.files[v.ID][n].Version = v
				index.files[v.ID][n].LastDownloaded = tc.downloaded
			}
			index.versions = []artifactsapi.IndexVersion{v}
			s := Selector{Tx: previewTx{}, PackageIndex: index}
			got, err := s.Preview(t.Context(), archivePolicy(model.ArchiveRetentionV1, criteria), at)
			if err != nil || got.Count != tc.count || !slices.Equal(index.query.Repositories, []string{"**"}) {
				t.Fatalf("preview = %+v, %v, repository scope %v", got, err, index.query.Repositories)
			}
		})
	}
}

func TestUnitArchivePackageRefreshAllowsMetadataOnlyChange(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	ctx := t.Context()
	for _, name := range []string{"metadata_only", "file_changed", "membership_changed", "eligibility_changed", "keep_last", "not_found"} {
		t.Run(name, func(t *testing.T) {
			index, v := packagePreviewIndex(at)
			s := Selector{Tx: previewTx{}, PackageIndex: index}
			p := archivePolicy(model.ArchiveSmartV2, smartPreviewCriteria)
			selected, err := s.Select(ctx, p, at)
			if err != nil || len(selected) != 1 {
				t.Fatalf("initial selection = %v, %v", selected, err)
			}

			v.MutationRevision = "retagged"
			latest := index.files[v.ID]
			for i := range latest {
				latest[i].Version = v
			}
			switch name {
			case "file_changed":
				latest[1].Actual.SHA256 = "replacement"
			case "membership_changed":
				latest = append(latest, artifactsapi.IndexFile{Version: v, ID: 102, Path: "new-file", Size: 1})
			case "eligibility_changed":
				latest[1].Properties = nil
			case "keep_last":
				v.Protected = true
			}
			index.files[v.ID] = latest
			index.refresh = func(artifactsapi.IndexVersion) (artifactsapi.IndexVersion, error) {
				if name == "not_found" {
					return artifactsapi.IndexVersion{}, kernel.ErrNotFound
				}
				return v, nil
			}
			got, err := s.refreshPackage(ctx, p, at, selected[0])
			switch name {
			case "metadata_only":
				if err != nil || got.Version == nil || got.Version.MutationRevision != "retagged" {
					t.Fatalf("unchanged files could not refresh their metadata fence: %v, %v", got, err)
				}
				if err := s.Revalidate(ctx, p, at, got); err != nil {
					t.Fatalf("fresh revision refused at publication: %v", err)
				}
				v.MutationRevision = "changed-again"
				if err := s.Revalidate(ctx, p, at, got); !errors.Is(err, kernel.ErrConflict) {
					t.Fatalf("post-stage version change passed: %v", err)
				}
			case "not_found":
				if !errors.Is(err, kernel.ErrNotFound) {
					t.Fatalf("missing version not detected: %v", err)
				}
			default:
				if !errors.Is(err, kernel.ErrConflict) {
					t.Fatalf("changed package eligibility or identity passed: %v", err)
				}
			}
		})
	}
}

// Before #1770 the folder lists and month ages were kept in the stored
// document but ignored by selection, so every case below was archived.
func TestUnitArchiveSmartSelectionAppliesFolderPathsAndMonths(t *testing.T) {
	at := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	const base = `{"packageTypes":["maven"],"repos":["libs*"],"includedPackages":["widget"]`
	for name, tc := range map[string]struct {
		extra string
		want  int
	}{
		"no path rule":               {``, 1},
		"included folder":            {`,"includedFolderPaths":["com/acme/*"]`, 1},
		"folder not included":        {`,"includedFolderPaths":["org/other/*"]`, 0},
		"folder excluded":            {`,"excludedFolderPaths":["*/widget/1.0"]`, 0},
		"exclusion wins":             {`,"includedFolderPaths":["com/*"],"excludedFolderPaths":["com/acme/widget/1.0"]`, 0},
		"created months too recent":  {`,"createdBeforeInMonths":1`, 0},
		"download months too recent": {`,"lastDownloadedBeforeInMonths":1`, 0},
		"days override months":       {`,"createdBeforeInDays":3,"createdBeforeInMonths":1`, 1},
	} {
		t.Run(name, func(t *testing.T) {
			index, v := packagePreviewIndex(at)
			for i := range index.files[v.ID] {
				index.files[v.ID][i].Path = "com/acme/widget/1.0/" + index.files[v.ID][i].Path
			}
			s := Selector{Tx: previewTx{}, PackageIndex: index}
			got, err := s.Select(t.Context(), archivePolicy(model.ArchiveSmartV2, base+tc.extra+`}`), at)
			if err != nil || len(got) != tc.want {
				t.Fatalf("selected %d versions, %v; want %d", len(got), err, tc.want)
			}
		})
	}
}

func TestUnitArchiveSmartDefaultConditions(t *testing.T) {
	for name, tc := range map[string]struct {
		criteria string
		defaults bool
	}{
		"none":                     {`{"repos":["**"]}`, true},
		"explicit zero and null":   {`{"createdBeforeInDays":0,"keepLastNVersions":null}`, true},
		"empty included property":  {`{"includedProperties":{}}`, true},
		"excluded property only":   {`{"excludedProperties":{"pin":["keep"]}}`, true},
		"day age":                  {`{"createdBeforeInDays":3}`, false},
		"month age":                {`{"lastDownloadedBeforeInMonths":3}`, false},
		"keep count":               {`{"keepLastNVersions":2}`, false},
		"included property":        {`{"includedProperties":{"state":["ready"]}}`, false},
		"malformed age left alone": {`{"createdBeforeInDays":"soon"}`, false},
		"not an object":            {`[]`, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := normalizeSmartCriteria([]byte(tc.criteria))
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]any
			_ = json.Unmarshal(got, &doc)
			defaulted := doc["createdBeforeInDays"] == float64(730) && doc["lastDownloadedBeforeInDays"] == float64(730) && doc["keepLastNVersions"] == float64(0)
			if defaulted != tc.defaults || !tc.defaults && string(got) != tc.criteria {
				t.Fatalf("criteria %s became %s", tc.criteria, got)
			}
		})
	}
}

// TestUnitArchiveSmartFolderPathsAreTrimmedAndLimited applies the cleanup
// policy's folder rules to Smart Archive criteria (#1770).
func TestUnitArchiveSmartFolderPathsAreTrimmedAndLimited(t *testing.T) {
	got, err := normalizeSmartCriteria([]byte(`{"keepLastNVersions":1,"includedFolderPaths":[" releases/* ","releases/*"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"includedFolderPaths":["releases/*"],"keepLastNVersions":1}` {
		t.Fatalf("normalized criteria %s", got)
	}
	unchanged := `{"keepLastNVersions":1,"excludedFolderPaths":["*/snapshots"]}`
	same, err := normalizeSmartCriteria([]byte(unchanged))
	if err != nil || string(same) != unchanged {
		t.Fatalf("normalized criteria %s, %v", same, err)
	}
	for name, criteria := range map[string]string{
		"not a list":     `{"includedFolderPaths":"releases/*"}`,
		"inner wildcard": `{"excludedFolderPaths":["a/*/b"]}`,
		"in both lists":  `{"includedFolderPaths":["a"],"excludedFolderPaths":["a "]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := normalizeSmartCriteria([]byte(criteria)); !errors.Is(err, kernel.ErrInvalid) {
				t.Fatalf("criteria %s: %v", criteria, err)
			}
		})
	}
}

package archive

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

type previewTx struct{}

func (previewTx) Tx(ctx context.Context, read func(context.Context) error) error {
	if err := read(ctx); err != nil {
		return err
	}
	return nil
}

func (previewTx) AfterCommit(_ context.Context, f func()) { f() }

func archivePolicy(family model.ArchiveFamily, raw string) model.ArchivePolicy {
	return model.ArchivePolicy{Family: family, Criteria: []byte(raw)}
}

func TestUnitArchiveLegacySelectorModes(t *testing.T) {
	form := archivePolicy(model.ArchiveRetentionV1, `{"searchCriteriaForm":{"includedPathPatterns":{"values":["old"]}}}`)
	form.ProjectKey = "project"
	aql := archivePolicy(model.ArchiveRetentionV1, `{"aqlQuery":"items.find({})","searchCriteriaForm":null}`)
	at := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	rows := []artifactsapi.ArchiveItem{
		{ID: 1, Repository: "libs", Path: "old/a", Parent: "old", Size: 7},
		{ID: 2, Repository: "libs", Path: "new/b", Parent: "new", Size: 3},
	}
	s := Selector{Tx: previewTx{}, Items: func(_ context.Context, q artifactsapi.ArchiveItemQuery) ([]artifactsapi.ArchiveItem, error) {
		if !q.At.Equal(at) || !strings.HasPrefix(q.AQL, "items.find(") {
			t.Fatalf("query = %+v", q)
		}
		if q.AQL != "items.find({})" && q.ProjectKey != "project" {
			t.Fatalf("lost form project scope: %+v", q)
		}
		return rows, nil
	}}
	got, err := s.Select(t.Context(), form, at)
	if want := []Candidate{{Items: []CandidateItem{{ID: 1, Repository: "libs", Path: "old/a", Size: 7}}}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("form selection = %+v, %v; want %+v", got, err, want)
	}
	estimate, err := s.Preview(t.Context(), aql, at)
	if err != nil || estimate != (Estimate{Count: 2, TotalSize: 10}) {
		t.Fatalf("AQL estimate = %+v, %v", estimate, err)
	}
}

func TestUnitArchiveSelectorRejectsInvalidCriteria(t *testing.T) {
	for name, p := range map[string]model.ArchivePolicy{
		"unknown_family":          archivePolicy("unknown", "{}"),
		"invalid_json":            archivePolicy(model.ArchiveRetentionV1, "{"),
		"null":                    archivePolicy(model.ArchiveRetentionV1, "null"),
		"missing_selector":        archivePolicy(model.ArchiveRetentionV1, "{}"),
		"competing_selectors":     archivePolicy(model.ArchiveRetentionV1, `{"aqlQuery":"items.find({})","searchCriteriaForm":{}}`),
		"unexpected_package_form": archivePolicy(model.ArchiveRetentionV1, `{"packageSearchCriteriaForm":{}}`),
		"missing_package_form":    archivePolicy(model.ArchiveRetentionV1, `{"packageRetention":true,"aqlQuery":"items.find({})"}`),
		"invalid_legacy_packages": archivePolicy(model.ArchiveRetentionV1, `{"packageRetention":true,"packageSearchCriteriaForm":[]}`),
		"wildcard_legacy_repo":    archivePolicy(model.ArchiveRetentionV1, `{"packageRetention":true,"packageSearchCriteriaForm":{"packageRepos":["libs*"]}}`),
		"invalid_package_type":    archivePolicy(model.ArchiveRetentionV1, `{"packageRetention":true,"packageSearchCriteriaForm":{"packageType":"made-up"}}`),
		"unknown_form_criterion":  archivePolicy(model.ArchiveRetentionV1, `{"searchCriteriaForm":{"unknown":true}}`),
		"invalid_smart_json":      archivePolicy(model.ArchiveSmartV2, "[]"),
		"missing_smart_criteria":  archivePolicy(model.ArchiveSmartV2, "{}"),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := (Selector{}).Select(t.Context(), p, time.Time{})
			if got != nil || !errors.Is(err, kernel.ErrInvalid) {
				t.Fatalf("selection = %v, %v; want invalid criteria", got, err)
			}
		})
	}
}

func TestUnitArchivePreviewDoesNotPublishFailedReadsOrTotals(t *testing.T) {
	p := archivePolicy(model.ArchiveRetentionV1, `{"aqlQuery":"items.find({})"}`)
	for name, tc := range map[string]struct {
		items   []artifactsapi.ArchiveItem
		err     error
		want    Estimate
		wantErr error
	}{
		"duplicate_file_id": {items: []artifactsapi.ArchiveItem{{ID: 1, Size: 5}, {ID: 1, Size: 5}}, want: Estimate{Count: 1, TotalSize: 5}},
		"negative_size":     {items: []artifactsapi.ArchiveItem{{ID: 1, Size: -1}}, wantErr: kernel.ErrStore},
		"overflow":          {items: []artifactsapi.ArchiveItem{{ID: 1, Size: math.MaxInt64}, {ID: 2, Size: 1}}, wantErr: kernel.ErrStore},
		"reader_failure":    {err: kernel.ErrConflict, wantErr: kernel.ErrConflict},
	} {
		t.Run(name, func(t *testing.T) {
			s := Selector{Tx: previewTx{}, Items: func(_ context.Context, q artifactsapi.ArchiveItemQuery) ([]artifactsapi.ArchiveItem, error) {
				if q.At.IsZero() {
					t.Fatal("selector did not supply current time")
				}
				return tc.items, tc.err
			}}
			got, err := s.Preview(t.Context(), p, time.Time{})
			if got != tc.want || !errors.Is(err, tc.wantErr) {
				t.Fatalf("preview = %+v, %v; want %+v, %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
	for _, p := range []model.ArchivePolicy{
		p, archivePolicy(model.ArchiveRetentionV1, `{"packageRetention":true,"packageSearchCriteriaForm":{}}`),
	} {
		if _, err := (Selector{}).Preview(t.Context(), p, time.Time{}); !errors.Is(err, kernel.ErrStore) {
			t.Fatalf("missing index for %s: %v", p.Criteria, err)
		}
	}
}

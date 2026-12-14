package bundlev1

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

type recordedBundleMetrics struct {
	first   []bool
	signed  int
	bytes   int64
	deleted int
}

func (m *recordedBundleMetrics) Created(_ context.Context, _ model.BundleSpec, _ int, first bool) {
	m.first = append(m.first, first)
}

func (m *recordedBundleMetrics) Signed(_ context.Context, arts []model.BundleArtifact) {
	m.signed++
	for _, a := range arts {
		m.bytes += a.Size
	}
}

func (m *recordedBundleMetrics) Deleted(context.Context) { m.deleted++ }

func TestUnitBundleCountersFollowCommits(t *testing.T) {
	f := newSigning(t, true)
	ctx := admin(t)
	m := &recordedBundleMetrics{}
	f.svc.Metrics = m

	rollback := errors.New("abort outer bundle transaction")
	sign := content("both")
	sign.Sign, sign.Passphrase = true, testPassphrase
	err := f.store.Tx(ctx, func(ctx context.Context) error {
		if _, err := f.svc.Create(ctx, "app", "1", "", sign); err != nil {
			return err
		}
		if !reflect.DeepEqual(*m, recordedBundleMetrics{}) {
			t.Errorf("uncommitted operations recorded metrics: %+v", *m)
		}
		return rollback
	})
	if !errors.Is(err, rollback) || !reflect.DeepEqual(*m, recordedBundleMetrics{}) {
		t.Fatalf("rolled-back operations recorded metrics: %+v, err=%v", *m, err)
	}

	v, err := f.svc.Create(ctx, "app", "1", "", sign)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Create(ctx, "app", "2", "", content("both")); err != nil {
		t.Fatal(err)
	}
	w, err := f.svc.Sign(ctx, "app", "2", nil, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Sign(ctx, "app", "2", nil, testPassphrase); !errors.Is(err, ErrSigned) {
		t.Fatalf("repeated signing: %v", err)
	}
	if _, err := f.svc.Create(ctx, "app", "2", "", sign); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("repeat create: %v", err)
	}
	if err := f.svc.Delete(ctx, "app", "1", false); err != nil {
		t.Fatal(err)
	}
	want := recordedBundleMetrics{first: []bool{true, false}, signed: 2, deleted: 1}
	for _, arts := range [][]model.BundleArtifact{v.Artifacts, w.Artifacts} {
		for _, a := range arts {
			want.bytes += a.Size
		}
	}
	if !reflect.DeepEqual(*m, want) {
		t.Fatalf("committed metrics = %+v, want %+v", *m, want)
	}
	t.Logf("rollback and duplicate operations added nothing; two signed versions accounted for %d bytes and one deletion", m.bytes)
}

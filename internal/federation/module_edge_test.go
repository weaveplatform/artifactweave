package federation_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/federation/core/replication"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
)

// unlistable is a store whose replications cannot be listed.
type unlistable struct {
	*inmem.Store
	err error
}

func (u unlistable) Replications() port.ReplicationStore {
	return unlistableReplications{u.Store.Replications(), u.err}
}

type unlistableReplications struct {
	port.ReplicationStore
	err error
}

func (u unlistableReplications) List(context.Context) ([]model.Replication, error) { return nil, u.err }

// TestUnitEdgeReport: an edge's start names each replication it keeps and
// does not run and each federated repository it keeps read-only, and a
// store or contract it cannot read is a warning, never a failed start.
func TestUnitEdgeReport(t *testing.T) {
	boom := errors.New("boom")
	edge := api.DistributionSite{EdgeRole: true}
	report := func(t *testing.T, d federation.Deps) string {
		t.Helper()
		m, err := federation.New(d)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		m.EdgeReport(t.Context(), slog.New(slog.NewTextHandler(&out, nil)))
		return out.String()
	}

	store := inmem.New()
	if err := store.Replications().Put(t.Context(), model.Replication{
		RepoKey: "libs", Key: "target", URL: "https://b.example/artifactory/libs",
	}); err != nil {
		t.Fatal(err)
	}
	if got := report(t, federation.Deps{Store: store}); got != "" {
		t.Fatalf("off an edge: %q", got)
	}

	got := report(t, federation.Deps{Store: store, Distribution: edge, Repositories: linking{
		repos: []repo.Config{{Key: "fed", Class: repo.Federated}},
	}})
	for _, want := range []string{
		`msg="edge: replication kept but not run" repository=libs url=https://b.example/artifactory/libs`,
		`msg="edge: federated repository kept read-only; it neither sends nor applies changes" repository=fed`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("report %q lacks %q", got, want)
		}
	}

	got = report(t, federation.Deps{
		Store: unlistable{store, boom}, Distribution: edge, Repositories: linking{err: boom},
	})
	for _, want := range []string{`msg="edge: cannot list replications" err=boom`, `msg="edge: cannot list federated repositories" err=boom`} {
		if !strings.Contains(got, want) {
			t.Fatalf("report %q lacks %q", got, want)
		}
	}

	// Without a logger or the artifacts contract it still reports the
	// replications, to the default logger.
	m, err := federation.New(federation.Deps{Store: inmem.New(), Distribution: edge})
	if err != nil {
		t.Fatal(err)
	}
	m.EdgeReport(t.Context(), nil)
}

// TestUnitScheduleHandlersOnAnEdge: an edge keeps its replication schedules
// and fires none, where another instance refuses an occurrence while its
// drivers are not open.
func TestUnitScheduleHandlersOnAnEdge(t *testing.T) {
	for _, tc := range []struct {
		name string
		site api.DistributionSite
		want error
	}{
		{"edge", api.DistributionSite{EdgeRole: true}, nil},
		{"not open", api.DistributionSite{}, kernel.ErrStore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := federation.New(federation.Deps{Store: inmem.New(), Distribution: tc.site})
			if err != nil {
				t.Fatal(err)
			}
			handler := m.ScheduleHandlers()[replication.ScheduleKind]
			if handler == nil {
				t.Fatal("no replication schedule handler")
			}
			if err := handler(t.Context(), schedule.Trigger{}); !errors.Is(err, tc.want) || tc.want == nil && err != nil {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

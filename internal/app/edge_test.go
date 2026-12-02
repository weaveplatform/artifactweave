package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// An edge's start creates artifactory-edge-uploads and logs what it keeps
// but blocks; a second start finds it and creates nothing. Without the role
// the start creates no such repository.
func TestAccRuntimeEdgeStart(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t)
	rt, err := OpenRuntime(ctx, cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Store.Repos().Get(ctx, artifactsapi.EdgeUploadsRepository); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("an instance that is not an edge: %v", err)
	}
	if err := rt.Store.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "fed", Class: repo.Federated})); err != nil {
		t.Fatal(err)
	}
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}

	cfg.Distribution.EdgeRole = true
	for range 2 {
		var logs syncBuffer
		rt, err := OpenRuntime(ctx, cfg, slog.New(slog.NewTextHandler(&logs, nil)), RuntimeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got, err := rt.Store.Repos().Get(ctx, artifactsapi.EdgeUploadsRepository)
		if err != nil || !artifactsapi.IsEdgeUploads(got) {
			t.Fatalf("uploads repository %+v %v", got, err)
		}
		if !strings.Contains(logs.String(), "federated repository kept read-only") {
			t.Fatalf("logs:\n%s", logs.String())
		}
		if err := rt.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

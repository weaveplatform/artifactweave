package repos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func wantBadRequest(t *testing.T, what, msg string, err error) {
	t.Helper()
	var ae *apierror.Error
	if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest || ae.Message != msg {
		t.Fatalf("%s: %v", what, err)
	}
}

// On an edge a remote that is not smart is refused on create and on any
// update that leaves it so, and a federated repository on create and on
// conversion; a Smart Remote and a federated repository that predates the
// role keep their saves.
func TestUnitEdgeRefusal(t *testing.T) {
	smart := repo.Config{Key: "smart", Class: repo.Remote, ContentSynchronisation: &repo.ContentSynchronisation{Enabled: true}}
	plain := repo.Config{Key: "plain", Class: repo.Remote}
	fed := repo.Config{Key: "fed", Class: repo.Federated}
	local := repo.Config{Key: "local", Class: repo.Local}
	wantBadRequest(t, "a plain remote's create", artifactsapi.MsgEdgeRemote, EdgeRefusal(plain, nil))
	wantBadRequest(t, "a plain remote's update", artifactsapi.MsgEdgeRemote, EdgeRefusal(plain, &plain))
	wantBadRequest(t, "a smart remote made plain", artifactsapi.MsgEdgeRemote, EdgeRefusal(plain, &smart))
	wantBadRequest(t, "a federated create", artifactsapi.MsgEdgeFederation, EdgeRefusal(fed, nil))
	wantBadRequest(t, "a conversion to federated", artifactsapi.MsgEdgeFederation, EdgeRefusal(fed, &local))
	for name, err := range map[string]error{
		"a smart remote's create":           EdgeRefusal(smart, nil),
		"a plain remote made smart":         EdgeRefusal(smart, &plain),
		"a federated repository's update":   EdgeRefusal(fed, &fed),
		"a local repository's create":       EdgeRefusal(local, nil),
		"a federated repository made local": EdgeRefusal(local, &fed),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// OnEdge adds the refusals to the binding's PrepareCreate and Merge, after
// the binding's own checks, and changes nothing else. (Merge never changes
// a class, so a conversion to federated is the federation API's migrate.)
func TestUnitRepositoriesOnEdge(t *testing.T) {
	db := world(t)
	r := OnEdge(bound(db))
	_, err := r.PrepareCreate(repo.Config{Key: "up", Class: repo.Remote, URL: "https://up.example"}, nil)
	wantBadRequest(t, "create", artifactsapi.MsgEdgeRemote, err)
	if _, err := r.PrepareCreate(repo.Config{Key: "libs", Class: repo.Remote, URL: "https://up.example"},
		[]repo.Config{{Key: "libs"}}); err == nil || strings.Contains(err.Error(), "smart") {
		t.Fatalf("the binding's own refusal comes first: %v", err)
	}
	if _, err := r.PrepareCreate(repo.Config{Key: "fresh", Class: repo.Local}, nil); err != nil {
		t.Fatal(err)
	}
	libs, err := r.Get(t.Context(), "libs")
	if err != nil {
		t.Fatal(err)
	}
	plain := *repo.Defaults(&repo.Config{Key: "plain", Class: repo.Remote, URL: "https://up.example"})
	_, err = r.Merge(plain, map[string]json.RawMessage{"description": json.RawMessage(`"d"`)})
	wantBadRequest(t, "a plain remote's update", artifactsapi.MsgEdgeRemote, err)
	if _, err := r.Merge(libs, map[string]json.RawMessage{"rclass": json.RawMessage(`"nope"`)}); err == nil {
		t.Fatal("the binding's own refusal passed")
	}
	if _, err := r.Merge(libs, map[string]json.RawMessage{"description": json.RawMessage(`"d"`)}); err != nil {
		t.Fatal(err)
	}
}

// failingRepos fails every read or create with err.
type failingRepos struct {
	port.RepoStore
	get, create error
}

func (f failingRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	if f.get != nil {
		return repo.Config{}, f.get
	}
	return f.RepoStore.Get(ctx, key) //nolint:wrapcheck // the store's own
}

func (f failingRepos) Create(ctx context.Context, c repo.Config) error {
	if f.create != nil {
		return f.create
	}
	return f.RepoStore.Create(ctx, c) //nolint:wrapcheck // the store's own
}

func (f failingRepos) List(ctx context.Context, filter port.RepoFilter) ([]repo.Config, error) {
	if f.get != nil {
		return nil, f.get
	}
	return f.RepoStore.List(ctx, filter) //nolint:wrapcheck // the store's own
}

// EnsureEdgeUploads creates the uploads repository once, keeps a repository
// of another kind under its key with a warning, and treats another node's
// create as done; ReportEdge warns of each remote that is not smart.
func TestUnitEnsureEdgeUploads(t *testing.T) {
	ctx := t.Context()
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	db := world(t)
	for range 2 {
		if err := EnsureEdgeUploads(ctx, db.Repos(), log); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.Repos().Get(ctx, artifactsapi.EdgeUploadsRepository)
	if err != nil || !artifactsapi.IsEdgeUploads(got) || got.Description != "A generic repository for uploads" ||
		got.RepoLayoutRef != repo.LayoutSimple {
		t.Fatalf("created %+v %v", got, err)
	}
	if strings.Count(logs.String(), "edge uploads repository created") != 1 {
		t.Fatalf("logs %s", logs.String())
	}

	other := world(t)
	if err := other.Repos().Create(ctx, *repo.Defaults(&repo.Config{
		Key: artifactsapi.EdgeUploadsRepository, Class: repo.Local, PackageType: repo.Maven,
	})); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	if err := EnsureEdgeUploads(ctx, other.Repos(), log); err != nil {
		t.Fatal(err)
	}
	if kept, _ := other.Repos().Get(ctx, artifactsapi.EdgeUploadsRepository); kept.PackageType != repo.Maven ||
		!strings.Contains(logs.String(), "key is taken by another kind of repository") {
		t.Fatalf("kept %+v, logs %s", kept, logs.String())
	}

	racing := failingRepos{RepoStore: world(t).Repos(), create: kernel.ErrConflict}
	if err := EnsureEdgeUploads(ctx, racing, nil); err != nil {
		t.Fatalf("another node's create: %v", err)
	}
	broken := errors.New("broken")
	for name, st := range map[string]port.RepoStore{
		"read":   failingRepos{RepoStore: world(t).Repos(), get: broken},
		"create": failingRepos{RepoStore: world(t).Repos(), create: broken},
	} {
		if err := EnsureEdgeUploads(ctx, st, log); !errors.Is(err, broken) {
			t.Errorf("a failed %s: %v", name, err)
		}
	}

	if err := db.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "plain", Class: repo.Remote, URL: "https://up.example"})); err != nil {
		t.Fatal(err)
	}
	if err := db.Repos().Create(ctx, *repo.Defaults(&repo.Config{
		Key: "smart", Class: repo.Remote, URL: "https://up.example",
		ContentSynchronisation: &repo.ContentSynchronisation{Enabled: true},
	})); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	if err := ReportEdge(ctx, db.Repos(), log); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "repository=plain") || strings.Contains(logs.String(), "repository=smart") {
		t.Fatalf("logs %s", logs.String())
	}
	if err := ReportEdge(ctx, failingRepos{RepoStore: db.Repos(), get: broken}, nil); !errors.Is(err, broken) {
		t.Fatalf("a failed list: %v", err)
	}
	if err := ReportEdge(ctx, db.Repos(), nil); err != nil {
		t.Fatal(err)
	}
}

package repos_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/apptest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// failingLifecycle refuses every repository's refresh, as a lifecycle
// consumer that fails inside the change's transaction does.
type failingLifecycle struct{}

var errLifecycle = errors.New("lifecycle consumer failed")

func (failingLifecycle) ResetRepository(context.Context, string) error   { return nil }
func (failingLifecycle) RefreshRepository(context.Context, string) error { return errLifecycle }

// repositoryEvents returns the repository events st holds, in order, as
// "topic key".
func repositoryEvents(t *testing.T, st repos.Store) ([]string, []artifactsapi.RepositoryEvent) {
	t.Helper()
	ctx := t.Context()
	origin, err := instance.EnsureID(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Events().RegisterConsumer(ctx, origin, "repository-proof"); err != nil {
		t.Fatal(err)
	}
	list, _, err := st.Events().Next(ctx, origin, "repository-proof", 1000)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var facts []artifactsapi.RepositoryEvent
	for _, e := range list {
		if !strings.HasPrefix(e.Topic, "repository.") {
			continue
		}
		var f artifactsapi.RepositoryEvent
		if err := json.Unmarshal(e.Payload, &f); err != nil {
			t.Fatal(err)
		}
		names = append(names, e.Topic+" "+f.Repository.Key)
		facts = append(facts, f)
	}
	return names, facts
}

// TestAccRepositoryEvents: Create, Update and Remove each stage exactly
// one repository event in their transaction, whoever calls them, with the
// repository's identity and, for an update, its changes with the password
// masked; a lifecycle consumer's failure and a failure of the enclosing
// transaction after staging stage none; removing a missing key stages
// none, and neither does the first-start seed's create.
func TestAccRepositoryEvents(t *testing.T) {
	for _, b := range apptest.FormatBackends() {
		t.Run(b.Name, func(t *testing.T) {
			st, ok := b.Open(t).(repos.Store)
			if !ok {
				t.Skip("the backend is not a repositories store")
			}
			ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin"})
			rs := repos.NewRepositories(st, nil, nil)
			c := *repo.Defaults(&repo.Config{
				Key: "team-remote", Class: repo.Remote, PackageType: repo.Generic, URL: "https://up.example",
				Password: "s3cret", Environments: []string{"DEV"},
			})
			if err := rs.Create(ctx, c); err != nil {
				t.Fatal(err)
			}
			updated := c
			updated.Description, updated.Password = "described", "n3w"
			if err := rs.Update(ctx, updated); err != nil {
				t.Fatal(err)
			}
			// A failing lifecycle consumer rolls the update back, event
			// included.
			again := updated
			again.Description = "never"
			if err := repos.NewRepositories(st, nil, nil, failingLifecycle{}).Update(ctx, again); !errors.Is(err, errLifecycle) {
				t.Fatalf("a failing lifecycle's update = %v", err)
			}
			// A failure after staging rolls the create back, event included.
			errForced := errors.New("forced")
			err := st.Tx(ctx, func(ctx context.Context) error {
				if err := rs.Create(ctx, *repo.Defaults(&repo.Config{Key: "ghost", Class: repo.Local, PackageType: repo.Generic})); err != nil {
					return err
				}
				return errForced
			})
			if !errors.Is(err, errForced) {
				t.Fatalf("the rolled-back create: %v", err)
			}
			if err := rs.Create(artifactsapi.Seeding(ctx), *repo.Defaults(&repo.Config{
				Key: "seeded-local", Class: repo.Local, PackageType: repo.Generic,
			})); err != nil {
				t.Fatal(err)
			}
			if _, found, err := rs.Remove(ctx, "missing", "admin"); err != nil || found {
				t.Fatalf("removing a missing key: %v %v", found, err)
			}
			if _, _, err := rs.Remove(ctx, "team-remote", "admin"); err != nil {
				t.Fatal(err)
			}
			names, facts := repositoryEvents(t, st)
			want := []string{
				"repository.created team-remote", "repository.updated team-remote", "repository.deleted team-remote",
			}
			if !slices.Equal(names, want) {
				t.Fatalf("events %v, want %v", names, want)
			}
			for _, f := range facts {
				if f.Class != repo.Remote || f.Actor.Name != "admin" || !slices.Equal(f.Environments, []string{"DEV"}) {
					t.Fatalf("event %+v", f)
				}
			}
			raw, _ := json.Marshal(facts)
			if strings.Contains(string(raw), "s3cret") || strings.Contains(string(raw), "n3w") ||
				strings.Contains(string(raw), "up.example") {
				t.Fatalf("an event carries configuration: %s", raw)
			}
			var changed []string
			for _, a := range facts[1].Changes {
				changed = append(changed, a.AttributeName)
			}
			if !slices.Equal(changed, []string{"description", "password"}) || *facts[1].Changes[1].NewValue != artifactsapi.MaskedValue {
				t.Fatalf("changes %v", changed)
			}
		})
	}
}

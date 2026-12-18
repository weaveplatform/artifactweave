package bundlev1

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// fakeQueries answers each AQL text with its items, leaving out those the
// caller in ctx is not among the readers of, and counts its calls.
type fakeQueries struct {
	items   map[string][]artifactsapi.BundleItem
	readers map[string][]string // source path -> who may read it; absent is everyone
	calls   int
	err     error
}

func (f *fakeQueries) Resolve(ctx context.Context, aql string) ([]artifactsapi.BundleItem, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	p, _ := kernel.FromContext(ctx)
	var out []artifactsapi.BundleItem
	for _, it := range f.items[aql] {
		readers, limited := f.readers[it.Repository+"/"+it.Path]
		if !limited || p.Admin || containsString(readers, p.Name) {
			out = append(out, it)
		}
	}
	return out, nil
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

type fixture struct {
	svc     Service
	queries *fakeQueries
	store   port.Store
	clock   *time.Time
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	q := &fakeQueries{items: map[string][]artifactsapi.BundleItem{
		"both": {item("libs", "a.jar", "a", map[string][]string{"k": {"v"}}), item("libs", "b.jar", "b", nil)},
		"a":    {item("libs", "a.jar", "a", map[string][]string{"k": {"v"}})},
		"none": nil,
	}}
	clock := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f := fixture{queries: q, store: relinmem.New(memtx.New()), clock: &clock}
	f.svc = Service{Store: f.store, Queries: q, Now: func() time.Time {
		*f.clock = f.clock.Add(time.Minute)
		return *f.clock
	}}
	return f
}

func admin(t *testing.T) context.Context {
	return kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
}

func content(aql ...string) Content {
	c := Content{Description: "d", Notes: model.ReleaseNotes{Syntax: "markdown", Content: "n"}}
	for _, a := range aql {
		c.Spec.Queries = append(c.Spec.Queries, model.BundleQuery{AQL: a})
	}
	return c
}

func targets(v Version) string {
	var out []string
	for _, a := range v.Artifacts {
		out = append(out, a.TargetPath)
	}
	return strings.Join(out, ",")
}

// Create resolves, freezes and stores an OPEN version created by the
// caller; a dry run stores nothing; an existing version is a conflict found
// before any query runs.
func TestUnitServiceCreate(t *testing.T) {
	f := newFixture(t)
	ctx := admin(t)
	dry := content("both")
	dry.DryRun = true
	v, err := f.svc.Create(ctx, "app", "1", "", dry)
	if err != nil || targets(v) != "libs/a.jar,libs/b.jar" || v.Bundle.State != model.BundleOpen {
		t.Fatalf("dry run = %+v, %v", v, err)
	}
	if _, err := f.store.Bundles().Get(ctx, "app", "1"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a dry run stored the version: %v", err)
	}

	c := content("both")
	c.StoringRepository, c.SourceArtifactoryID = "release-bundles", "jfrt@x"
	v, err = f.svc.Create(ctx, "app", "1", "proj", c)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := f.svc.Get(ctx, "app", "1")
	if err != nil || targets(stored) != "libs/a.jar,libs/b.jar" {
		t.Fatalf("Get = %+v, %v", stored, err)
	}
	b := stored.Bundle
	if b.State != model.BundleOpen || b.Origin != model.BundleSource || b.CreatedBy != "admin" ||
		b.ProjectKey != "proj" || b.StoringRepository != "release-bundles" || b.SourceArtifactoryID != "jfrt@x" ||
		!b.Created.Equal(v.Bundle.Created) || stored.Artifacts[0].BundleName != "app" {
		t.Fatalf("stored = %+v", stored)
	}

	calls := f.queries.calls
	if _, err := f.svc.Create(ctx, "app", "1", "", content("both")); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("an existing version: %v", err)
	}
	if f.queries.calls != calls {
		t.Fatal("a conflicting create ran its queries")
	}
}

// A body without a name, version or query, a query without AQL, a bad
// query_name, an added property without a key, a bad mapping, a query that
// selects nothing and a resolution error are refused, and nothing is stored.
func TestUnitServiceCreateRefusals(t *testing.T) {
	f := newFixture(t)
	ctx := admin(t)
	named := func(name string) Content {
		c := content("a")
		c.Spec.Queries[0].Name = name
		return c
	}
	withProps := content("a")
	withProps.Spec.Queries[0].AddedProps = []model.PropertyValues{{Values: []string{"x"}}}
	withMapping := content("a")
	withMapping.Spec.Queries[0].Mappings = []model.PathMapping{{Input: "(", Output: "x"}}
	for name, c := range map[string]struct {
		name, version string
		content       Content
		want          string
	}{
		"no name":          {"", "1", content("a"), "needs a name and a version"},
		"no version":       {"app", "", content("a"), "needs a name and a version"},
		"no query":         {"app", "1", content(), "at least one query"},
		"no aql":           {"app", "1", content(""), "has no aql"},
		"short query name": {"app", "1", named("q"), "query_name"},
		"bad query name":   {"app", "1", named("1q"), "query_name"},
		"prop without key": {"app", "1", withProps, "without a key"},
		"bad mapping":      {"app", "1", withMapping, "not a valid regular expression"},
		"empty query":      {"app", "1", content("a", "none"), "query 2 selects no artifacts"},
	} {
		_, err := f.svc.Create(ctx, c.name, c.version, "", c.content)
		if !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	f.queries.err = fmt.Errorf("bad aql: %w", kernel.ErrInvalid)
	if _, err := f.svc.Create(ctx, "app", "1", "", content("a")); !errors.Is(err, kernel.ErrInvalid) ||
		err.Error() != "query 1: bad aql: "+kernel.ErrInvalid.Error() {
		t.Errorf("a resolution error: %v", err)
	}
	if page, _, _ := f.store.Bundles().List(ctx, port.BundleFilter{}, port.BundlePage{}); len(page) != 0 {
		t.Fatalf("a refused create stored %v", page)
	}
}

// Resolution runs as the caller: a principal who cannot read a file gets a
// version without it.
func TestUnitServiceResolvesAsCaller(t *testing.T) {
	f := newFixture(t)
	f.queries.readers = map[string][]string{"libs/b.jar": {"other"}}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "user"})
	v, err := f.svc.Create(ctx, "app", "1", "", content("both"))
	if err != nil || targets(v) != "libs/a.jar" || v.Bundle.CreatedBy != "user" {
		t.Fatalf("Create as user = %+v, %v", v, err)
	}
}

// Update re-resolves and replaces an OPEN version's content, keeping its
// creation fields; a dry run stores nothing; an unknown version is not
// found and a signed one refused, both before any query runs.
func TestUnitServiceUpdate(t *testing.T) {
	f := newFixture(t)
	ctx := admin(t)
	created, err := f.svc.Create(ctx, "app", "1", "proj", content("both"))
	if err != nil {
		t.Fatal(err)
	}
	dry := content("a")
	dry.DryRun = true
	if v, err := f.svc.Update(ctx, "app", "1", dry); err != nil || targets(v) != "libs/a.jar" {
		t.Fatalf("dry update = %+v, %v", v, err)
	}
	if v, _ := f.svc.Get(ctx, "app", "1"); targets(v) != "libs/a.jar,libs/b.jar" {
		t.Fatalf("a dry update stored %s", targets(v))
	}
	c := content("a")
	c.Description = "changed"
	if _, err := f.svc.Update(ctx, "app", "1", c); err != nil {
		t.Fatal(err)
	}
	v, err := f.svc.Get(ctx, "app", "1")
	if err != nil || targets(v) != "libs/a.jar" || v.Bundle.Description != "changed" ||
		!v.Bundle.Created.Equal(created.Bundle.Created) || v.Bundle.ProjectKey != "proj" {
		t.Fatalf("after update = %+v, %v", v, err)
	}

	calls := f.queries.calls
	if _, err := f.svc.Update(ctx, "app", "9", content("a")); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("an unknown version: %v", err)
	}
	signed := v.Bundle
	signed.State = model.BundleSigned
	if err := f.store.Bundles().Update(ctx, signed); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Update(ctx, "app", "1", content("a")); !errors.Is(err, ErrSigned) {
		t.Fatalf("a signed version: %v", err)
	}
	if f.queries.calls != calls {
		t.Fatal("a refused update ran its queries")
	}
	if _, err := f.svc.Update(ctx, "app", "1", content()); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("an invalid spec: %v", err)
	}
}

// signingQueries signs the version while its query runs, as a concurrent
// sign would.
type signingQueries struct {
	*fakeQueries
	store port.Store
}

func (s signingQueries) Resolve(ctx context.Context, aql string) ([]artifactsapi.BundleItem, error) {
	b, err := s.store.Bundles().Get(ctx, "app", "1")
	if err != nil {
		return nil, err
	}
	b.State = model.BundleSigned
	if err := s.store.Bundles().Update(ctx, b); err != nil {
		return nil, err
	}
	return s.fakeQueries.Resolve(ctx, aql)
}

// A version signed while the update's queries ran is not changed.
func TestUnitServiceUpdateRacesSigning(t *testing.T) {
	f := newFixture(t)
	ctx := admin(t)
	if _, err := f.svc.Create(ctx, "app", "1", "", content("both")); err != nil {
		t.Fatal(err)
	}
	f.svc.Queries = signingQueries{f.queries, f.store}
	if _, err := f.svc.Update(ctx, "app", "1", content("a")); !errors.Is(err, ErrSigned) {
		t.Fatalf("update racing a sign: %v", err)
	}
	if v, _ := f.svc.Get(ctx, "app", "1"); targets(v) != "libs/a.jar,libs/b.jar" {
		t.Fatalf("the signed version changed: %s", targets(v))
	}
}

// Lists are newest first and page by offset; LATEST is the newest; a name
// without versions is not found, though a page past the end of an existing
// one is empty.
func TestUnitServiceReads(t *testing.T) {
	f := newFixture(t)
	ctx := admin(t)
	for _, nv := range [][2]string{{"app", "1"}, {"lib", "1"}, {"app", "2"}} {
		if _, err := f.svc.Create(ctx, nv[0], nv[1], "", content("a")); err != nil {
			t.Fatal(err)
		}
	}
	all, more, err := f.svc.List(ctx, 0)
	if err != nil || more || len(all) != 3 || all[0].Name+all[0].Version != "app2" || all[2].Version != "1" {
		t.Fatalf("List = %+v, %t, %v", all, more, err)
	}
	if rest, _, err := f.svc.List(ctx, 2); err != nil || len(rest) != 1 || rest[0].Name+rest[0].Version != "app1" {
		t.Fatalf("List from 2 = %+v, %v", rest, err)
	}
	byName, _, err := f.svc.ListByName(ctx, "app", 0)
	if err != nil || len(byName) != 2 || byName[0].Version != "2" {
		t.Fatalf("ListByName = %+v, %v", byName, err)
	}
	if page, more, err := f.svc.ListByName(ctx, "app", 5); err != nil || len(page) != 0 || more {
		t.Fatalf("ListByName past the end = %+v, %v", page, err)
	}
	if _, _, err := f.svc.ListByName(ctx, "none", 0); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("ListByName of no bundle: %v", err)
	}
	if _, _, err := f.svc.ListByName(ctx, "app", -1); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("ListByName at -1: %v", err)
	}
	latest, err := f.svc.Latest(ctx, "app")
	if err != nil || latest.Bundle.Version != "2" || targets(latest) != "libs/a.jar" {
		t.Fatalf("Latest = %+v, %v", latest, err)
	}
	if _, err := f.svc.Latest(ctx, "none"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Latest of no bundle: %v", err)
	}
	if _, err := f.svc.Get(ctx, "app", "9"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Get of no version: %v", err)
	}
}

// Delete removes one version and DeleteAll every version of a name, across
// more than one store window; both are not found for nothing to delete.
func TestUnitServiceDeletes(t *testing.T) {
	f := newFixture(t)
	ctx := admin(t)
	for i := range kernel.DefaultLimit + 2 {
		b := model.ReleaseBundle{Name: "app", Version: fmt.Sprint(i), State: model.BundleOpen}
		if err := f.store.Bundles().Create(ctx, b, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.svc.Create(ctx, "lib", "1", "", content("a")); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(ctx, "lib", "1", false); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(ctx, "lib", "1", false); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("deleting a deleted version: %v", err)
	}
	if err := f.svc.DeleteAll(ctx, "app", false); err != nil {
		t.Fatal(err)
	}
	if all, _, _ := f.svc.List(ctx, 0); len(all) != 0 {
		t.Fatalf("after DeleteAll %d versions remain", len(all))
	}
	if err := f.svc.DeleteAll(ctx, "app", false); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("DeleteAll of no bundle: %v", err)
	}
}

// archive=true keeps each version and marks it archived, as Distribution
// 1.x documented it (#2146); before, both deletes answered 400 (DV-213). A
// kept version can still be archived, a missing one is ErrNotFound, and a
// later delete without the flag removes an archived version for good.
func TestUnitServiceDeleteArchives(t *testing.T) {
	f := newFixture(t)
	ctx := admin(t)
	for _, v := range []string{"1", "2", "3"} {
		if _, err := f.svc.Create(ctx, "app", v, "", content("a")); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.store.Bundles().PutRetentionConfig(ctx, model.BundleRetentionConfig{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Bundles().SetKeep(ctx, "app", "1", true); err != nil {
		t.Fatal(err)
	}
	archived := func(version string) bool {
		t.Helper()
		b, err := f.svc.Get(ctx, "app", version)
		if err != nil {
			t.Fatal(err)
		}
		return b.Bundle.Archived
	}
	for range 2 {
		if err := f.svc.Delete(ctx, "app", "1", true); err != nil || !archived("1") || archived("2") {
			t.Fatalf("archiving one kept version: %v", err)
		}
	}
	for call, err := range map[string]error{
		"Delete absent":          f.svc.Delete(ctx, "app", "9", true),
		"DeleteAll of no bundle": f.svc.DeleteAll(ctx, "none", true),
	} {
		if !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s with archive: %v", call, err)
		}
	}
	if err := f.svc.DeleteAll(ctx, "app", true); err != nil || !archived("2") || !archived("3") {
		t.Fatalf("archiving every version: %v", err)
	}
	if err := f.store.Bundles().PutRetentionConfig(ctx, model.BundleRetentionConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(ctx, "app", "2", false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Get(ctx, "app", "2"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a permanent delete kept the archived version: %v", err)
	}
}

// Without a clock the service reads the time.
func TestUnitServiceClock(t *testing.T) {
	before := time.Now()
	if got := (Service{}).now(); got.Before(before) {
		t.Fatalf("now = %v, before %v", got, before)
	}
}

package bundlev1

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	relstoretest "github.com/weaveplatform/artifactweave/internal/releases/adapters/storetest"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// wantTopics checks the releases events f's store holds, in order.
func wantTopics(t *testing.T, f fixture, want ...string) {
	t.Helper()
	if got := relstoretest.Topics(t, f.store); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
}

// A version's release_bundle events: created by a create (not a dry run
// or a refused one), signed by a sign or a create or update that signs,
// deleted by a delete or a delete of every version, each once, naming the
// version and the caller, and none for a write that rolls back.
func TestUnitBundleEvents(t *testing.T) {
	f := newSigning(t, true)
	ctx := admin(t)
	dry := content("both")
	dry.DryRun, dry.Sign, dry.Passphrase = true, true, testPassphrase
	if _, err := f.svc.Create(ctx, "app", "1", "proj", dry); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Create(ctx, "app", "1", "proj", content("none")); err == nil {
		t.Fatal("a create selecting nothing was stored")
	}
	wantTopics(t, f.fixture)

	if _, err := f.svc.Create(ctx, "app", "1", "proj", content("both")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Create(ctx, "app", "1", "proj", content("both")); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("second create = %v", err)
	}
	if _, err := f.svc.Sign(ctx, "app", "1", nil, testPassphrase); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Sign(ctx, "app", "1", nil, testPassphrase); !errors.Is(err, ErrSigned) {
		t.Fatalf("second sign = %v", err)
	}
	signed := content("a")
	signed.Sign, signed.Passphrase = true, testPassphrase
	if _, err := f.svc.Create(ctx, "app", "2", "", signed); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Create(ctx, "app", "3", "", content("a")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Update(ctx, "app", "3", signed); err != nil {
		t.Fatal(err)
	}
	wantTopics(t, f.fixture,
		releasesapi.ReleaseBundleCreated, releasesapi.ReleaseBundleSigned,
		releasesapi.ReleaseBundleCreated, releasesapi.ReleaseBundleSigned,
		releasesapi.ReleaseBundleCreated, releasesapi.ReleaseBundleSigned)

	// A delete that rolls back with its transaction stages nothing.
	rollback := errors.New("rolled back")
	if err := f.store.Tx(ctx, func(ctx context.Context) error {
		if err := f.svc.Delete(ctx, "app", "1", false); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if err := f.svc.Delete(ctx, "app", "1", false); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(ctx, "app", "1", false); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
	if err := f.svc.DeleteAll(ctx, "app", false); err != nil {
		t.Fatal(err)
	}
	events := relstoretest.ModuleEvents(t, f.store)
	if len(events) != 9 {
		t.Fatalf("events %+v", events)
	}
	var got []string
	for _, e := range events[6:] {
		var p releasesapi.BundleEvent
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if e.Topic != releasesapi.ReleaseBundleDeleted || p.Actor.Name != "admin" || p.Version != releasesapi.EventVersion {
			t.Fatalf("event %s %+v", e.Topic, p)
		}
		got = append(got, p.Bundle.Name+"/"+p.Bundle.Version+"@"+p.Bundle.ProjectKey)
	}
	// DeleteAll removes the newest version first.
	if !slices.Equal(got, []string{"app/1@proj", "app/3@", "app/2@"}) {
		t.Fatalf("deleted %v", got)
	}
	var first releasesapi.BundleEvent
	if err := json.Unmarshal(events[0].Payload, &first); err != nil {
		t.Fatal(err)
	}
	if events[0].Key != "release_bundle:app:1" || first.Bundle.ProjectKey != "proj" || first.Actor.Name != "admin" ||
		!first.At.Equal(events[0].At) {
		t.Fatalf("created %+v: %+v", events[0], first)
	}
}

// A kept version's refused delete, and a signing whose store request
// fails, stage nothing; no payload holds the signature, the JWS, the
// manifest or the passphrase.
func TestUnitBundleEventsRefusedAndSecretFree(t *testing.T) {
	f := newSigning(t, true)
	ctx := admin(t)
	if _, err := f.svc.Create(ctx, "app", "1", "", content("both")); err != nil {
		t.Fatal(err)
	}
	f.work.err = errors.New("queue down")
	if _, err := f.svc.Sign(ctx, "app", "1", nil, testPassphrase); err == nil {
		t.Fatal("a sign whose store request failed committed")
	}
	f.work.err = nil
	v, err := f.svc.Sign(ctx, "app", "1", nil, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Bundles().PutRetentionConfig(ctx, model.BundleRetentionConfig{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Bundles().SetKeep(ctx, "app", "1", true); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(ctx, "app", "1", false); !errors.Is(err, ErrKept) {
		t.Fatalf("kept delete = %v", err)
	}
	wantTopics(t, f.fixture, releasesapi.ReleaseBundleCreated, releasesapi.ReleaseBundleSigned)
	for _, e := range relstoretest.ModuleEvents(t, f.store) {
		p := string(e.Payload)
		for _, secret := range []string{string(v.Bundle.Signature), v.Bundle.ManifestJWS, testPassphrase, "PGP", "manifest"} {
			if strings.Contains(p, secret) {
				t.Fatalf("%s payload holds %q: %s", e.Topic, secret, p)
			}
		}
	}
}

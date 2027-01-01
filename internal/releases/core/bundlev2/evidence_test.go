package bundlev2

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// fakeRecorder keeps what it was asked to record and remove.
type fakeRecorder struct {
	recorded []evidenceapi.Generated
	removed  []string
	err      error
}

func (f *fakeRecorder) Record(_ context.Context, g evidenceapi.Generated) (evidenceapi.Evidence, error) {
	if f.err != nil {
		return evidenceapi.Evidence{}, f.err
	}
	f.recorded = append(f.recorded, g)
	return evidenceapi.Evidence{}, nil
}

func (f *fakeRecorder) Remove(_ context.Context, repository, subjectPath, name string) error {
	f.removed = append(f.removed, repository+"/"+subjectPath+" "+name)
	return f.err
}

func (f *fakeRecorder) RemoveSubject(_ context.Context, repository, subjectPath string) error {
	f.removed = append(f.removed, repository+"/"+subjectPath)
	return f.err
}

// oneVersion is a version store that holds v alone.
type oneVersion struct {
	port.VersionStore
	v   model.Version
	err error
}

func (o oneVersion) Get(context.Context, model.VersionKey) (model.Version, error) { return o.v, o.err }

// noVersions is a version store that must not be asked.
type noVersions struct{ port.VersionStore }

func generated(keyName string) GeneratedEvidence {
	return GeneratedEvidence{
		Name: "promotion-1.json", PredicateType: "https://example.test/promotion/v1",
		Predicate: map[string]string{"text": "a < b & c"}, KeyName: keyName, Stage: "DEV", CreatedBy: "alice",
		At: time.Date(2027, 1, 1, 12, 0, 0, 5_000_000, time.FixedZone("east", 7200)),
	}
}

// TestUnitReleaseBundleEvidenceWithoutRecorder: on a server without the
// evidence module a write, a removal and a prepare do nothing and are no
// error: no pair is read or made, and no version is read.
func TestUnitReleaseBundleEvidenceWithoutRecorder(t *testing.T) {
	w := newWorld(t)
	keys := &recordingKeys{Keys: w.api.Keys}
	e := EvidenceWriter{Signer: Signer{Keys: keys, Ensurer: w.api.KeypairEnsurer}, Versions: noVersions{}}
	k := bundleKey("1.0.0")
	must(t, e.Prepare(t.Context(), ""))
	must(t, e.Write(t.Context(), k, generated("")))
	must(t, e.Remove(t.Context(), k, "promotion-1.json"))
	if keys.reads != 0 || len(w.pairs(t)) != 0 {
		t.Fatalf("without a recorder %d pairs were read and %d are stored", keys.reads, len(w.pairs(t)))
	}
}

// TestUnitReleaseBundleEvidence: the evidence is a statement about the
// version's signed statement, in the member order jf writes and without
// HTML escaping, signed with the pair named and recorded under its name.
// The default pair signs without a name and for a pair that is gone, and
// Prepare makes it in both cases. A failure to read, sign or store is the
// writer's.
func TestUnitReleaseBundleEvidence(t *testing.T) {
	ctx, w := t.Context(), newWorld(t)
	key, _ := rsaKeys(t)
	w.store(t, rsaPair(t, "release-rsa", key))
	rec := &fakeRecorder{}
	k := bundleKey("1.0.0")
	v := model.Version{Key: k, ManifestSHA256: strings.Repeat("ab", 32)}
	e := EvidenceWriter{Signer: w.signer, Recorder: rec, Versions: oneVersion{v: v}}

	must(t, e.Prepare(ctx, "release-rsa"))
	if got := w.pairs(t); len(got) != 1 {
		t.Fatalf("a prepare for a pair that is there left %d pairs", len(got))
	}
	// Nothing creates the default pair inside the caller's transaction.
	for _, named := range []string{"gone", ""} {
		if err := e.Write(ctx, k, generated(named)); !errors.Is(err, ErrNoPair) || len(w.pairs(t)) != 1 {
			t.Fatalf("a write for %q without the default pair = %v, %d pairs", named, err, len(w.pairs(t)))
		}
	}
	must(t, e.Prepare(ctx, "gone"))
	if got := w.pairs(t); len(got) != 2 {
		t.Fatalf("a prepare for a pair that is gone left %d pairs, want the default one too", len(got))
	}

	const payload = `{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"%"}}],` +
		`"predicateType":"https://example.test/promotion/v1","predicate":{"text":"a < b & c"},` +
		`"createdAt":"2027-01-01T10:00:00.005Z","createdBy":"alice","stage":"DEV"}`
	for named, signer := range map[string]string{"release-rsa": "release-rsa", "": model.DefaultKeyName, "gone": model.DefaultKeyName} {
		rec.recorded = nil
		must(t, e.Write(ctx, k, generated(named)))
		if len(rec.recorded) != 1 {
			t.Fatalf("pair %q: %d records", named, len(rec.recorded))
		}
		got := rec.recorded[0]
		env := open(t, got.Envelope)
		if want := strings.Replace(payload, "%", v.ManifestSHA256, 1); string(env.payload) != want || env.keyID != signer {
			t.Fatalf("pair %q: signed by %q\n got %s\nwant %s", named, env.keyID, env.payload, want)
		}
		got.Envelope = nil
		if want := (evidenceapi.Generated{
			Repository: k.Repository, SubjectPath: k.ManifestPath(), Name: "promotion-1.json", KeyAlias: signer,
			ProviderID: "jfrog", CreatedBy: "alice", CreatedAt: generated("").At,
		}); !reflect.DeepEqual(got, want) {
			t.Fatalf("pair %q: recorded %+v, want %+v", named, got, want)
		}
	}

	// A statement without a stage has no such member.
	rec.recorded = nil
	bare := generated("")
	bare.Stage = ""
	must(t, e.Write(ctx, k, bare))
	var statement map[string]any
	must(t, json.Unmarshal(open(t, rec.recorded[0].Envelope).payload, &statement))
	if _, has := statement["stage"]; has {
		t.Fatalf("without a stage the statement is %v", statement)
	}

	must(t, e.Remove(ctx, k, "promotion-1.json"))
	if want := []string{k.Repository + "/" + k.ManifestPath() + " promotion-1.json"}; !slices.Equal(rec.removed, want) {
		t.Fatalf("removed %q, want %q", rec.removed, want)
	}

	errStore := errors.New("the store is down")
	rec.recorded = nil
	unknown := e
	unknown.Versions = oneVersion{err: errStore}
	if err := unknown.Write(ctx, k, generated("")); !errors.Is(err, errStore) {
		t.Errorf("a write without the version = %v", err)
	}
	bare.Predicate = func() {}
	if err := e.Write(ctx, k, bare); err == nil {
		t.Error("a predicate that is no JSON was written")
	}
	if len(rec.recorded) != 0 {
		t.Errorf("the failures recorded %+v", rec.recorded)
	}
	rec.err = kernel.ErrConflict
	if err := e.Write(ctx, k, generated("")); !errors.Is(err, kernel.ErrConflict) {
		t.Errorf("a name that is taken = %v, want kernel.ErrConflict", err)
	}
	rec.err = errStore
	if err := e.Remove(ctx, k, "promotion-1.json"); !errors.Is(err, errStore) {
		t.Errorf("a removal that fails = %v", err)
	}
}

// TestUnitBundleV2DeleteTakesEvidence: a delete removes all evidence about
// the version once, and evidence that cannot be removed fails the delete,
// which then changed nothing.
func TestUnitBundleV2DeleteTakesEvidence(t *testing.T) {
	w, k := newDeleteWorld(t)
	rec := &fakeRecorder{err: errors.New("the evidence store is down")}
	d := w.svc.Deleter
	d.Evidence = rec
	if err := d.Delete(t.Context(), k, "bob"); !errors.Is(err, rec.err) {
		t.Fatalf("a delete whose evidence stays = %v", err)
	}
	if w.version(t, k).Status != model.VersionCompleted {
		t.Fatalf("the failed delete left the version %s", w.version(t, k).Status)
	}
	rec.err, rec.removed = nil, nil
	must(t, d.Delete(t.Context(), k, "bob"))
	w.absent(t, "the delete", k)
	if want := []string{k.Repository + "/" + k.ManifestPath()}; !slices.Equal(rec.removed, want) {
		t.Fatalf("removed the evidence about %q, want %q", rec.removed, want)
	}
}

package lifecycle

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"slices"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// fakeRecorder holds the evidence of the versions by name.
type fakeRecorder struct {
	f    *faults
	held map[string]evidenceapi.Generated
}

func (r *fakeRecorder) Record(_ context.Context, g evidenceapi.Generated) (evidenceapi.Evidence, error) {
	if err := r.f.hit("Recorder.Record"); err != nil {
		return evidenceapi.Evidence{}, err
	}
	r.held[g.Name] = g
	return evidenceapi.Evidence{}, nil
}

func (r *fakeRecorder) Remove(_ context.Context, _, _, name string) error {
	if err := r.f.hit("Recorder.Remove"); err != nil {
		return err
	}
	delete(r.held, name)
	return nil
}

func (r *fakeRecorder) RemoveSubject(context.Context, string, string) error { return nil }

// recording gives the world an evidence writer over a fake recorder and a
// default pair that can sign.
func (w *world) recording() *fakeRecorder {
	w.t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	must(w.t, err)
	private, err := x509.MarshalPKCS8PrivateKey(key)
	must(w.t, err)
	w.keys.pairs[model.DefaultKeyName] = accessapi.Keypair{
		Name: model.DefaultKeyName, Type: accessapi.KeypairRSA, Alias: model.DefaultKeyName,
		PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})),
	}
	rec := &fakeRecorder{f: w.f, held: map[string]evidenceapi.Generated{}}
	writer := bundlev2.EvidenceWriter{Signer: w.svc.Signer, Recorder: rec, Versions: w.store.Versions()}
	w.svc.Evidence, w.svc.Promoter.Evidence = writer, writer
	return rec
}

// names is the evidence held, in order.
func (r *fakeRecorder) names() []string {
	out := make([]string, 0, len(r.held))
	for name := range r.held {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// TestUnitPromotionEvidence: a promotion that completes records one
// evidence under its creation time, whose predicate is the captured one,
// its lists never null; a server without a base URL names an empty one.
// Deleting the promotion and rolling it back remove that evidence alone.
func TestUnitPromotionEvidence(t *testing.T) {
	w := newWorld(t)
	rec := w.recording()
	predicate := func(p model.Promotion) string {
		t.Helper()
		var env struct{ Payload string }
		must(t, json.Unmarshal(rec.held[evidenceName(p.Created)].Envelope, &env))
		payload, err := base64.StdEncoding.DecodeString(env.Payload)
		must(t, err)
		var statement struct{ Predicate json.RawMessage }
		must(t, json.Unmarshal(payload, &statement))
		return string(statement.Predicate)
	}
	dev := w.promoted("to DEV", w.to("DEV"))
	if got, want := predicate(dev), `{"timestamp":"2027-01-01T10:00:01.000Z","createdBy":"alice","serviceId":"jfrt@unit","baseUrl":"",`+
		`"operationType":"COPY","target":{"environment":"DEV","includedRepositoryKeys":["dev-a","dev-b"],"excludedRepositoryKeys":[],`+
		`"pathMappings":[]},"mutable":false}`; got != want {
		t.Fatalf("the predicate is\n%s, want\n%s", got, want)
	}
	w.svc.Promoter.BaseURL = func(context.Context) string { return "https://platform.example.com" }
	qa := w.promoted("a move to QA", w.moving("QA"))
	if got, want := predicate(qa), `{"timestamp":"2027-01-01T10:00:02.000Z","createdBy":"alice","serviceId":"jfrt@unit",`+
		`"baseUrl":"https://platform.example.com","operationType":"MOVE","target":{"environment":"QA","includedRepositoryKeys":["qa-a"],`+
		`"excludedRepositoryKeys":[],"pathMappings":[]},"mutable":false}`; got != want {
		t.Fatalf("the predicate of a move is\n%s, want\n%s", got, want)
	}
	if got, want := rec.names(), []string{evidenceName(dev.Created), evidenceName(qa.Created)}; !slices.Equal(got, want) {
		t.Fatalf("the evidence is %q, want %q", got, want)
	}
	_, err := w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "QA"})
	must(t, err)
	if got, want := rec.names(), []string{evidenceName(dev.Created)}; !slices.Equal(got, want) {
		t.Fatalf("after the rollback the evidence is %q, want %q", got, want)
	}
	must(t, w.svc.DeletePromotion(w.ctx(), w.key, dev.Created))
	if got := rec.names(); len(got) != 0 {
		t.Fatalf("after the delete the evidence is %q", got)
	}
}

// TestUnitPromotionEvidenceFaults: a store that fails to record the
// evidence leaves the promotion to the queue, which completes it; a pair
// that cannot sign fails it. Evidence that cannot be removed keeps the
// promotion, for a delete and for a rollback.
func TestUnitPromotionEvidenceFaults(t *testing.T) {
	w := newWorld(t)
	rec := w.recording()
	w.f.fail["Recorder.Record"] = 1
	_, err := w.svc.Promote(w.ctx(), w.to("DEV"))
	wantFault(t, "a record that fails", err)
	if got := w.promotions(w.key)[0].Status; got != model.PromotionStarted {
		t.Fatalf("after a record that failed the promotion is %s", got)
	}
	clear(w.f.fail)
	must(t, w.handle(w.work.keys[0]))
	w.settled("after the next run", w.key)
	dev := w.promotions(w.key)[0]
	if got := rec.names(); dev.Status != model.PromotionCompleted || !slices.Equal(got, []string{evidenceName(dev.Created)}) {
		t.Fatalf("after the next run the promotion is %s with the evidence %q", dev.Status, got)
	}

	for name, act := range map[string]func() error{
		"a delete": func() error { return w.svc.DeletePromotion(w.ctx(), w.key, dev.Created) },
		"a rollback": func() error {
			_, err := w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "DEV"})
			return err
		},
	} {
		w.f.fail["Recorder.Remove"] = everyCall
		wantFault(t, name, act())
		clear(w.f.fail)
		if got := w.promotions(w.key); len(got) != 1 || got[0].Status != model.PromotionCompleted {
			t.Fatalf("after %s that failed the promotions are %+v", name, got)
		}
	}

	// The pair turns unusable between the request and the work.
	r := w.to("QA")
	r.Sync = false
	w.clock = w.clock.Add(1e9)
	_, err = w.svc.Promote(w.ctx(), r)
	must(t, err)
	pair := w.keys.pairs[model.DefaultKeyName]
	pair.Type = accessapi.KeypairEd25519
	w.keys.pairs[model.DefaultKeyName] = pair
	must(t, w.svc.Promoter.Handle(t.Context(), work.WorkItem{Kind: PromoteKind, Key: w.work.keys[len(w.work.keys)-1]}))
	if got := w.promotions(w.key)[0]; got.Status != model.PromotionFailed || len(rec.held) != 1 {
		t.Fatalf("a promotion whose evidence cannot be signed is %s with the evidence %q", got.Status, rec.names())
	}
}

// ensuredKeys creates a pair in the world's keys, and counts the pairs it
// made.
type ensuredKeys struct {
	fakeKeys
	made int
}

func (k *ensuredKeys) EnsureKeypair(_ context.Context, pair accessapi.Keypair) (accessapi.Keypair, error) {
	k.made++
	k.pairs[pair.Name] = pair
	return pair, nil
}

// TestUnitPromotionEvidencePairGone: a pair that is deleted after the work
// prepared it, where no default pair exists yet, costs the promotion
// nothing: the default pair is made between two transactions and signs. A
// pair that goes a second time fails the promotion.
func TestUnitPromotionEvidencePairGone(t *testing.T) {
	for name, tc := range map[string]struct {
		deletions int
		want      model.PromotionStatus
		made      int
	}{
		"once":  {1, model.PromotionCompleted, 1},
		"twice": {2, model.PromotionFailed, 1},
	} {
		w := newWorld(t)
		rec := w.recording()
		w.keys.pairs["release-rsa"] = w.keys.pairs[model.DefaultKeyName]
		delete(w.keys.pairs, model.DefaultKeyName)
		keys := &ensuredKeys{fakeKeys: w.keys}
		w.svc.Promoter.Evidence.Signer.Ensurer = keys
		r := w.to("DEV")
		r.Sync, r.KeyName = false, "release-rsa"
		_, err := w.svc.Promote(w.ctx(), r)
		must(t, err)
		w.store.onLock = func(context.Context) {
			if keys.made < tc.deletions {
				clear(w.keys.pairs)
			}
		}
		must(t, w.svc.Promoter.Handle(t.Context(), work.WorkItem{Kind: PromoteKind, Key: w.work.keys[len(w.work.keys)-1]}))
		w.store.onLock = nil
		got := w.promotions(w.key)[0]
		if got.Status != tc.want || keys.made != tc.made {
			t.Fatalf("%s: the promotion is %s (%v), %d pairs made; want %s, %d", name, got.Status, got.Messages, keys.made, tc.want, tc.made)
		}
		if tc.want == model.PromotionCompleted && rec.held[evidenceName(got.Created)].KeyAlias != model.DefaultKeyName {
			t.Fatalf("%s: the evidence is %+v", name, rec.held)
		}
	}
}

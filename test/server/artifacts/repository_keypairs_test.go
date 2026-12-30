package artifacts_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraform/terraformtest"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	repoConfigs   = "/artifactory/api/repositories/"
	repoConfigsV2 = "/artifactory/api/v2/repositories/"
)

// keyPairWorld is the production router over a store of its own, for the
// operations on a repository's key pairs. reader reads the repositories
// that newKeyPairWorld names readable; outsider reads nothing.
type keyPairWorld struct {
	t      *testing.T
	rt     *app.Runtime
	h      http.Handler
	logs   bytes.Buffer
	origin string
	// asked are the reindexes the router asks for.
	asked *askedReindexes
}

// askedReindexes is a router's store that keeps the key of each reindex
// asked for. The queue itself cannot tell: the runtime's own workers poll
// the same table, and one that takes an item right after the request
// leaves none to find. It embeds the store itself and not its
// interface, since the product also asks a store for methods, such as InTx,
// that the interface does not name.
type askedReindexes struct {
	*support.AccessArtifactsSQLStore
	mu   sync.Mutex
	keys map[string]bool
}

func (s *askedReindexes) WorkQueue() work.WorkQueue {
	return askedQueue{WorkQueue: s.AccessArtifactsSQLStore.WorkQueue(), store: s}
}

func (s *askedReindexes) has(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keys[key]
}

type askedQueue struct {
	work.WorkQueue
	store *askedReindexes
}

func (q askedQueue) Enqueue(ctx context.Context, kind, key string, payload []byte, now time.Time) error {
	if err := q.WorkQueue.Enqueue(ctx, kind, key, payload, now); err != nil {
		return err
	}
	if kind == format.KindReindex {
		q.store.mu.Lock()
		defer q.store.mu.Unlock()
		q.store.keys[key] = true
	}
	return nil
}

// onBothDatabases runs test over SQLite and PostgreSQL.
func onBothDatabases(t *testing.T, test func(t *testing.T, backend string)) {
	t.Helper()
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { test(t, backend) })
	}
}

func newKeyPairWorld(t *testing.T, backend string, tune ...func(*Config)) *keyPairWorld {
	t.Helper()
	var dsn string
	if backend == "postgres" {
		dsn = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	w := &keyPairWorld{t: t}
	w.rt = harness.App(t, func(c *config.Config) {
		c.Bootstrap.AdminPassword = "pw"
		c.MasterKey = "0123456789abcdef0123456789abcdef"
		if dsn != "" {
			c.Database = config.Database{Driver: "postgres", DSN: dsn}
		}
	})
	ctx := t.Context()
	for _, name := range []string{"reader", "outsider"} {
		if err := w.rt.Store.Users().Create(ctx, accesstest.User{Name: name, PasswordHash: support.CheapHash}); err != nil {
			t.Fatal(err)
		}
	}
	origin, err := instance.EnsureID(ctx, w.rt.Store)
	if err != nil {
		t.Fatal(err)
	}
	w.origin = origin
	if _, err := w.rt.Store.Events().RegisterConsumer(ctx, origin, "proof"); err != nil {
		t.Fatal(err)
	}
	w.asked = &askedReindexes{AccessArtifactsSQLStore: w.rt.Store, keys: map[string]bool{}}
	c := Config{
		Store: w.asked, Blobs: w.rt.Blobs, Auth: w.rt.Auth, Tokens: w.rt.Tokens, Keys: w.rt.Keys,
		Logger: slog.New(slog.NewJSONHandler(&w.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	for _, f := range tune {
		f(&c)
	}
	w.h = New(c)
	return w
}

// call sends the request as user, or without credentials when user is empty.
func (w *keyPairWorld) call(method, path, user, contentType, body string) *httptest.ResponseRecorder {
	w.t.Helper()
	r := httptest.NewRequestWithContext(w.t.Context(), method, path, strings.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	if user != "" {
		r.SetBasicAuth(user, "pw")
	}
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	return rec
}

// keyPairs sends the key pair operation at suffix of the repository key.
func (w *keyPairWorld) keyPairs(method, key, suffix, user, body string) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.call(method, repoConfigsV2+key+"/keyPairs"+suffix, user, "text/plain", body)
}

func (w *keyPairWorld) repository(c repo.Config) {
	w.t.Helper()
	if err := w.rt.Store.Repos().Create(w.t.Context(), *repo.Defaults(&c)); err != nil {
		w.t.Fatal(err)
	}
}

func (w *keyPairWorld) pair(k accessapi.Keypair) {
	w.t.Helper()
	if err := w.rt.Store.Keys().CreateKeypair(w.t.Context(), k); err != nil {
		w.t.Fatal(err)
	}
}

// readable lets reader read each repository of keys.
func (w *keyPairWorld) readable(keys ...string) {
	w.t.Helper()
	targets := map[string]accesstest.Target{}
	for _, key := range keys {
		targets[key] = accesstest.Target{Include: []string{"**"}}
	}
	if err := w.rt.Store.Permissions().Create(w.t.Context(), accesstest.Permission{
		Name: "read-signed",
		Resources: map[accessapi.ResourceType]accesstest.Resource{accessapi.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]accessapi.Actions{"reader": accessapi.ActionRead}},
			Targets: targets,
		}},
	}); err != nil {
		w.t.Fatal(err)
	}
}

// wantRefs checks the references that the repository's configuration shows
// a client.
func (w *keyPairWorld) wantRefs(key, primary, secondary string) {
	w.t.Helper()
	rec := w.call(http.MethodGet, repoConfigs+key, "admin", "", "")
	wantStatus(w.t, rec, http.StatusOK)
	var c struct {
		Primary   string `json:"primaryKeyPairRef"`
		Secondary string `json:"secondaryKeyPairRef"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
		w.t.Fatal(err)
	}
	if c.Primary != primary || c.Secondary != secondary {
		w.t.Errorf("%s names the pairs %q and %q, want %q and %q", key, c.Primary, c.Secondary, primary, secondary)
	}
}

// updates are the repository update events of key.
func (w *keyPairWorld) updates(key string) []artifactsapi.RepositoryEvent {
	w.t.Helper()
	var out []artifactsapi.RepositoryEvent
	for _, e := range w.events() {
		if e.Topic != artifactsapi.RepositoryUpdated {
			continue
		}
		var facts artifactsapi.RepositoryEvent
		if err := json.Unmarshal(e.Payload, &facts); err != nil {
			w.t.Fatal(err)
		}
		if facts.Repository.Key == key {
			out = append(out, facts)
		}
	}
	return out
}

func (w *keyPairWorld) events() []outbox.Event {
	w.t.Helper()
	all, _, err := w.rt.Store.Events().Next(w.t.Context(), w.origin, "proof", 1000)
	if err != nil {
		w.t.Fatal(err)
	}
	return all
}

// keyPairState is all that a write on a repository's key pairs changes.
type keyPairState struct {
	config  repo.Config
	events  int
	reindex bool
}

func (w *keyPairWorld) state(key string) keyPairState {
	w.t.Helper()
	c, err := w.rt.Store.Repos().Get(w.t.Context(), key)
	if err != nil {
		w.t.Fatal(err)
	}
	return keyPairState{config: c, events: len(w.events()), reindex: w.asked.has(key)}
}

// refused checks that the key pair operation answers status with an error
// containing message, and changes nothing about the repository kept, which
// is the one it names or, where that does not exist, any other.
func (w *keyPairWorld) refused(op keyPairOp, key, kept string, status int, message string) {
	w.t.Helper()
	before := w.state(kept)
	rec := w.keyPairs(op.method, key, op.suffix, "admin", op.body)
	if rec.Code != status {
		w.t.Fatalf("%s %s%s %q: %d %s, want %d", op.method, key, op.suffix, op.body, rec.Code, rec.Body, status)
	}
	wantMessage(w.t, rec.Body.String(), status, message)
	if after := w.state(kept); !reflect.DeepEqual(before, after) {
		w.t.Errorf("%s %s%s %q changed %+v to %+v", op.method, key, op.suffix, op.body, before, after)
	}
}

// keyPairOp is one request under a repository's /keyPairs.
type keyPairOp struct{ method, suffix, body string }

// keyPairWrites are the seven writes, naming the pair second where one
// takes a name.
func keyPairWrites() []keyPairOp {
	return []keyPairOp{
		{http.MethodPost, "", "second"},
		{http.MethodPost, "/primary", "second"},
		{http.MethodPost, "/secondary", "second"},
		{http.MethodPost, "/promote", ""},
		{http.MethodDelete, "/primary", ""},
		{http.MethodDelete, "/secondary", ""},
		{http.MethodDelete, "/second", ""},
	}
}

// pemPair is the pair name of the PKCS#8 private key and its public half.
func pemPair(t *testing.T, name string, kind accessapi.KeypairType, private, public any) accessapi.Keypair {
	t.Helper()
	priv, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return accessapi.Keypair{
		Name: name, Alias: name, Type: kind,
		PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv})),
		PublicKey:  string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub})),
	}
}

func ecdsaPair(t *testing.T, name string) accessapi.Keypair {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pemPair(t, name, accessapi.KeypairECDSA, k, &k.PublicKey)
}

func gpgPair(t *testing.T, name string) accessapi.Keypair {
	t.Helper()
	k, err := terraformtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return accessapi.Keypair{
		Name: name, Alias: name, Type: accessapi.KeypairGPG, PrivateKey: k.Private, PublicKey: k.Public,
	}
}

// Each operation answers the text a live platform gave (research 46,
// "Repository key pairs"), and what it did shows in the repository's
// configuration. A download is the key alone.
func TestAccRepositoryKeyPairs(t *testing.T) {
	first, second := ecdsaPair(t, "first"), ecdsaPair(t, "second")
	onBothDatabases(t, func(t *testing.T, backend string) {
		w := newKeyPairWorld(t, backend)
		w.pair(first)
		w.pair(second)
		w.repository(repo.Config{Key: "signed", Class: repo.Local, PackageType: repo.Generic, Notes: "kept"})
		w.readable("signed")
		download := func(slot string, want accessapi.Keypair) {
			t.Helper()
			for _, user := range []string{"admin", "reader"} {
				rec := w.keyPairs(http.MethodGet, "signed", "/"+slot+"/public", user, "")
				wantText(t, rec, want.PublicKey)
				if got := rec.Header().Get("Content-Disposition"); got != "" {
					t.Errorf("the %s public key has the disposition %q", slot, got)
				}
			}
			head := w.keyPairs(http.MethodHead, "signed", "/"+slot+"/public", "reader", "")
			if head.Code != http.StatusOK || head.Body.Len() != 0 {
				t.Errorf("HEAD of the %s public key: %d with %d bytes", slot, head.Code, head.Body.Len())
			}
		}

		wantText(t, w.keyPairs(http.MethodPost, "signed", "/primary", "admin", "first"),
			"Key Pair 'first' of repo 'signed' was set as primary.")
		w.wantRefs("signed", "first", "")
		download("primary", first)
		// curl --data-binary @file sends the file's last newline.
		wantText(t, w.keyPairs(http.MethodPost, "signed", "/secondary", "admin", " second\r\n"),
			"Key Pair 'second' of repo 'signed' was set as secondary.")
		w.wantRefs("signed", "first", "second")
		download("primary", first)
		download("secondary", second)

		wantText(t, w.keyPairs(http.MethodDelete, "signed", "/primary", "admin", ""),
			"Primary Key Pair of repo 'signed' deleted successfully.")
		w.wantRefs("signed", "", "second")
		wantText(t, w.keyPairs(http.MethodDelete, "signed", "/secondary", "admin", ""),
			"Secondary Key Pair of repo 'signed' deleted successfully.")
		w.wantRefs("signed", "", "")

		// Without a slot the pair becomes the primary one, and one pair may
		// be both.
		wantText(t, w.keyPairs(http.MethodPost, "signed", "", "admin", "first"),
			"Key Pair 'first' of repo 'signed' was set as primary.")
		wantText(t, w.keyPairs(http.MethodPost, "signed", "/secondary", "admin", "second"),
			"Key Pair 'second' of repo 'signed' was set as secondary.")
		wantText(t, w.keyPairs(http.MethodDelete, "signed", "/second", "admin", ""),
			"Key Pair 'second' of repo 'signed' deleted successfully.")
		w.wantRefs("signed", "first", "")
		wantText(t, w.keyPairs(http.MethodPost, "signed", "/secondary", "admin", "first"),
			"Key Pair 'first' of repo 'signed' was set as secondary.")
		w.wantRefs("signed", "first", "first")
		wantText(t, w.keyPairs(http.MethodDelete, "signed", "/first", "admin", ""),
			"Key Pair 'first' of repo 'signed' deleted successfully.")
		w.wantRefs("signed", "", "")

		// The writes changed the references alone, and no pair was deleted.
		if c := w.state("signed").config; c.Notes != "kept" {
			t.Errorf("the notes became %q", c.Notes)
		}
		for _, name := range []string{"first", "second"} {
			if _, err := w.rt.Store.Keys().Keypair(t.Context(), name); err != nil {
				t.Errorf("the pair %s: %v", name, err)
			}
		}
		wantStatus(t, w.keyPairs(http.MethodGet, "signed", "", "admin", ""), http.StatusMethodNotAllowed)
	})
}

// A promotion moves the secondary pair to the primary slot and clears the
// secondary in one update: one event holds both changes. With nothing left
// to promote, another changes nothing.
func TestAccRepositoryKeyPairPromote(t *testing.T) {
	first, second := ecdsaPair(t, "first"), ecdsaPair(t, "second")
	onBothDatabases(t, func(t *testing.T, backend string) {
		w := newKeyPairWorld(t, backend)
		w.pair(first)
		w.pair(second)
		w.repository(repo.Config{
			Key: "signed", Class: repo.Local, PackageType: repo.Generic,
			PrimaryKeyPairRef: "first", SecondaryKeyPairRef: "second",
		})
		wantText(t, w.keyPairs(http.MethodPost, "signed", "/promote", "admin", ""),
			"Secondary Key Pair of repo 'signed' promoted.")
		w.wantRefs("signed", "second", "")
		updates := w.updates("signed")
		if len(updates) != 1 {
			t.Fatalf("the promotion published %d updates, want 1: %+v", len(updates), updates)
		}
		changed := map[string]string{}
		for _, c := range updates[0].Changes {
			changed[c.AttributeName] = attribute(c.OldValue) + " to " + attribute(c.NewValue)
		}
		want := map[string]string{
			"primaryKeyPairRef": "first to second", "secondaryKeyPairRef": "second to none",
		}
		if !reflect.DeepEqual(changed, want) {
			t.Errorf("the promotion changed %v, want %v", changed, want)
		}
		wantText(t, w.keyPairs(http.MethodGet, "signed", "/primary/public", "admin", ""), second.PublicKey)

		w.refused(keyPairOp{http.MethodPost, "/promote", ""}, "signed", "signed", http.StatusBadRequest,
			"Repository 'signed' has no secondary key pair to promote")
		w.wantRefs("signed", "second", "")
	})
}

// attribute is a change's value, "none" where it was or becomes absent.
func attribute(v *string) string {
	if v == nil || *v == "" {
		return "none"
	}
	return *v
}

// Every refusal has its status and changes nothing, and tells a caller who
// may not read a repository nothing about whether it exists.
func TestAccRepositoryKeyPairRefusals(t *testing.T) {
	first, second := ecdsaPair(t, "first"), ecdsaPair(t, "second")
	onBothDatabases(t, func(t *testing.T, backend string) {
		w := newKeyPairWorld(t, backend)
		w.pair(first)
		w.pair(second)
		w.repository(repo.Config{Key: "bare", Class: repo.Local, PackageType: repo.Generic})
		w.repository(repo.Config{Key: "alpine", Class: repo.Local, PackageType: repo.Alpine})
		w.repository(repo.Config{
			Key: "signed", Class: repo.Local, PackageType: repo.Generic,
			PrimaryKeyPairRef: "first", SecondaryKeyPairRef: "second",
		})
		w.repository(repo.Config{
			Key: "closed-view", Class: repo.Virtual, PackageType: repo.Generic,
			PrimaryKeyPairRef: "first", Repositories: []string{"signed"},
		})
		w.repository(repo.Config{
			Key: "open-view", Class: repo.Virtual, PackageType: repo.Generic,
			PrimaryKeyPairRef: "first", Repositories: []string{"signed", "bare"},
		})
		w.readable("bare")

		for _, suffix := range []string{"", "/primary", "/secondary"} {
			set := func(body string) keyPairOp { return keyPairOp{http.MethodPost, suffix, body} }
			w.refused(set("absent"), "bare", "bare", http.StatusBadRequest, "Key pair 'absent' does not exist")
			w.refused(set(""), "bare", "bare", http.StatusBadRequest, "A key pair name is required")
			w.refused(set(" \n"), "bare", "bare", http.StatusBadRequest, "A key pair name is required")
			w.refused(set("first\nsecond"), "bare", "bare", http.StatusBadRequest, "The request body is not a key pair name")
			w.refused(set("first"), "alpine", "alpine", http.StatusBadRequest, "signs APKINDEX with RSA only")
			w.refused(set("first"), "missing", "bare", http.StatusBadRequest, "Repository 'missing' does not exist")
		}
		for _, c := range []struct {
			op      keyPairOp
			status  int
			message string
		}{
			{keyPairOp{http.MethodPost, "/promote", ""}, http.StatusBadRequest, "no secondary key pair to promote"},
			{keyPairOp{http.MethodDelete, "/primary", ""}, http.StatusNotFound, "Repository 'bare' has no primary key pair"},
			{keyPairOp{http.MethodDelete, "/secondary", ""}, http.StatusNotFound, "Repository 'bare' has no secondary key pair"},
			{keyPairOp{http.MethodDelete, "/first", ""}, http.StatusNotFound, "Key pair 'first' is not assigned to repository 'bare'"},
			{keyPairOp{http.MethodGet, "/primary/public", ""}, http.StatusNotFound, "Repository 'bare' has no primary key pair"},
			{keyPairOp{http.MethodGet, "/secondary/public", ""}, http.StatusNotFound, "Repository 'bare' has no secondary key pair"},
		} {
			w.refused(c.op, "bare", "bare", c.status, c.message)
			w.refused(c.op, "missing", "bare", http.StatusNotFound, "Repository 'missing' does not exist")
		}

		// Only administrators write, and only a reader downloads. Each
		// refusal reads the same for a repository that does not exist.
		downloads := []keyPairOp{
			{http.MethodGet, "/primary/public", ""}, {http.MethodGet, "/secondary/public", ""},
		}
		before := w.state("signed")
		same := func(op keyPairOp, user string, status int) {
			t.Helper()
			stored := w.keyPairs(op.method, "signed", op.suffix, user, op.body)
			none := w.keyPairs(op.method, "missing", op.suffix, user, op.body)
			// The one header that is the request's own.
			stored.Header().Del("X-Request-ID")
			none.Header().Del("X-Request-ID")
			if stored.Code != status || none.Code != status || stored.Body.String() != none.Body.String() ||
				!reflect.DeepEqual(stored.Header(), none.Header()) {
				t.Errorf("%s %s as %q: %d %v %s for a repository and %d %v %s for none, want %d alike",
					op.method, op.suffix, user, stored.Code, stored.Header(), stored.Body,
					none.Code, none.Header(), none.Body, status)
			}
		}
		for _, op := range append(keyPairWrites(), downloads...) {
			same(op, "outsider", http.StatusForbidden)
			same(op, "reader", http.StatusForbidden)
			same(op, "", http.StatusUnauthorized)
		}
		if err := w.rt.Store.Settings().Put(t.Context(), settings.SettingAnonymousAccess, true); err != nil {
			t.Fatal(err)
		}
		for _, op := range append(keyPairWrites(), downloads...) {
			same(op, "", http.StatusUnauthorized)
		}
		// Reading a repository does not let a caller change its pairs.
		for _, op := range keyPairWrites() {
			wantStatus(t, w.keyPairs(op.method, "bare", op.suffix, "reader", op.body), http.StatusForbidden)
		}
		// A virtual repository is read by whoever reads a member.
		wantStatus(t, w.keyPairs(http.MethodGet, "closed-view", "/primary/public", "reader", ""), http.StatusForbidden)
		wantText(t, w.keyPairs(http.MethodGet, "open-view", "/primary/public", "reader", ""), first.PublicKey)
		if after := w.state("signed"); !reflect.DeepEqual(before, after) {
			t.Errorf("the refusals changed %+v to %+v", before, after)
		}
	})
}

// keyPairGate records the repository updates it is asked about and, once
// refuse is set, refuses them.
type keyPairGate struct {
	asked  []artifactsapi.GateRequest
	refuse bool
}

func (*keyPairGate) Wants(action, _, _ string) bool {
	return action == artifactsapi.ActionBeforeRepoUpdate
}

func (g *keyPairGate) Before(_ context.Context, req artifactsapi.GateRequest) (artifactsapi.GateDecision, error) {
	g.asked = append(g.asked, req)
	if g.refuse {
		return artifactsapi.GateDecision{Outcome: artifactsapi.GateRefuse, Message: "frozen", Worker: "freeze"}, nil
	}
	return artifactsapi.GateDecision{}, nil
}

// changes are the changes to key that the gate was asked about.
func (g *keyPairGate) changes(t *testing.T, key string) [][]artifactsapi.RepoChangeAttribute {
	t.Helper()
	var out [][]artifactsapi.RepoChangeAttribute
	for _, req := range g.asked {
		if req.RepoKey != key {
			continue
		}
		p, ok := req.Payload.(artifactsapi.RepositoryPayload)
		if !ok || p.ChangeAttributes == nil {
			t.Fatalf("the gate was asked about %T without changes", req.Payload)
		}
		out = append(out, *p.ChangeAttributes)
	}
	return out
}

// Each write is the repository update that a client could have sent to
// /api/repositories: made on two repositories alike, one through each API,
// both ask the worker gate the same, publish the same event and owe the
// same reindex. A refusing gate and an edge stop every write.
func TestAccRepositoryKeyPairSideEffects(t *testing.T) {
	first, second := ecdsaPair(t, "first"), ecdsaPair(t, "second")
	npm := repo.Config{Class: repo.Local, PackageType: repo.NPM, PrimaryKeyPairRef: "first"}
	rotating := npm
	rotating.SecondaryKeyPairRef = "second"
	federated := npm
	federated.Class = repo.Federated
	remote := repo.Config{Class: repo.Remote, PackageType: repo.NPM, URL: "https://up.example", PrimaryKeyPairRef: "first"}
	generic := repo.Config{Class: repo.Local, PackageType: repo.Generic, PrimaryKeyPairRef: "first"}
	cases := []struct {
		name    string
		config  repo.Config
		op      keyPairOp
		patch   string
		reindex bool
	}{
		{"set", npm, keyPairOp{http.MethodPost, "", "second"}, `{"primaryKeyPairRef":"second"}`, true},
		{"primary", npm, keyPairOp{http.MethodPost, "/primary", "second"}, `{"primaryKeyPairRef":"second"}`, true},
		{"primary-again", npm, keyPairOp{http.MethodPost, "/primary", "first"}, `{"primaryKeyPairRef":"first"}`, false},
		{"primary-federated", federated, keyPairOp{http.MethodPost, "/primary", "second"}, `{"primaryKeyPairRef":"second"}`, true},
		{"primary-remote", remote, keyPairOp{http.MethodPost, "/primary", "second"}, `{"primaryKeyPairRef":"second"}`, false},
		{"primary-generic", generic, keyPairOp{http.MethodPost, "/primary", "second"}, `{"primaryKeyPairRef":"second"}`, false},
		{"secondary", npm, keyPairOp{http.MethodPost, "/secondary", "second"}, `{"secondaryKeyPairRef":"second"}`, false},
		{"promote", rotating, keyPairOp{http.MethodPost, "/promote", ""}, `{"primaryKeyPairRef":"second","secondaryKeyPairRef":null}`, true},
		{"unset-primary", rotating, keyPairOp{http.MethodDelete, "/primary", ""}, `{"primaryKeyPairRef":null}`, true},
		{"unset-secondary", rotating, keyPairOp{http.MethodDelete, "/secondary", ""}, `{"secondaryKeyPairRef":null}`, false},
		{"unset-named", rotating, keyPairOp{http.MethodDelete, "/first", ""}, `{"primaryKeyPairRef":null}`, true},
	}
	onBothDatabases(t, func(t *testing.T, backend string) {
		gate := &keyPairGate{}
		w := newKeyPairWorld(t, backend, func(c *Config) { c.Gate = gate })
		w.pair(first)
		w.pair(second)
		for _, c := range cases {
			key, twin := c.name, c.name+"-twin"
			for _, name := range []string{key, twin} {
				c.config.Key = name
				w.repository(c.config)
			}
			wantStatus(t, w.keyPairs(c.op.method, key, c.op.suffix, "admin", c.op.body), http.StatusOK)
			wantStatus(t, w.call(http.MethodPost, repoConfigs+twin, "admin", "application/json", c.patch), http.StatusOK)

			got, want := w.state(key), w.state(twin)
			if got.config.PrimaryKeyPairRef != want.config.PrimaryKeyPairRef ||
				got.config.SecondaryKeyPairRef != want.config.SecondaryKeyPairRef {
				t.Errorf("%s: stored %+v, the configuration update %+v", c.name, got.config, want.config)
			}
			if got.reindex != c.reindex || want.reindex != c.reindex {
				t.Errorf("%s: owes a reindex %t, the configuration update %t, want %t", c.name, got.reindex, want.reindex, c.reindex)
			}
			events, twins := w.updates(key), w.updates(twin)
			if len(events) != 1 || len(twins) != 1 || !reflect.DeepEqual(events[0].Changes, twins[0].Changes) ||
				events[0].Actor != twins[0].Actor {
				t.Errorf("%s: published %+v, the configuration update %+v", c.name, events, twins)
			}
			asked := gate.changes(t, key)
			if len(asked) != 1 || !reflect.DeepEqual(asked, gate.changes(t, twin)) {
				t.Errorf("%s: asked the gate %+v, the configuration update %+v", c.name, asked, gate.changes(t, twin))
			}
		}

		// The state in which none of the writes is refused for what the
		// repository lacks.
		rotating.Key = "frozen"
		w.repository(rotating)
		remote.Key, remote.SecondaryKeyPairRef = "plain-remote", "second"
		w.repository(remote)
		gate.refuse = true
		for _, op := range keyPairWrites() {
			w.refused(op, "frozen", "frozen", http.StatusConflict, "frozen")
		}
		w.h = New(Config{
			Store: w.asked, Blobs: w.rt.Blobs, Auth: w.rt.Auth, Tokens: w.rt.Tokens, Keys: w.rt.Keys,
			EdgeRole: true,
		})
		for _, op := range keyPairWrites() {
			w.refused(op, "plain-remote", "plain-remote", http.StatusBadRequest, artifactsapi.MsgEdgeRemote)
		}
	})
}

// No answer and no log line of any operation holds private key material:
// not for a pair of any type, not for one an older version stored with its
// private half in the public field, and not when a private key is sent
// where a name belongs.
func TestAccRepositoryKeyPairKeepsPrivateHalf(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	edPublic, edPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pairs := []accessapi.Keypair{
		gpgPair(t, "gpg"),
		pemPair(t, "rsa", accessapi.KeypairRSA, rsaKey, &rsaKey.PublicKey),
		ecdsaPair(t, "ecdsa"),
		pemPair(t, "ed25519", accessapi.KeypairEd25519, edPrivate, edPublic),
	}
	instanceKey := gpgPair(t, accessapi.DefaultGPGKey)
	onBothDatabases(t, func(t *testing.T, backend string) {
		w := newKeyPairWorld(t, backend)
		w.pair(instanceKey)
		// Bodies are withheld from the failures, which would print the key.
		private := func(body string, k accessapi.Keypair) bool {
			secret := 0
			for line := range strings.Lines(k.PrivateKey) {
				line = strings.TrimSpace(line)
				// An OpenPGP private key block holds the public key too, so some of
				// its lines are the public block's own.
				if len(line) <= 40 || strings.HasPrefix(line, "-----") || strings.Contains(k.PublicKey, line) {
					continue
				}
				secret++
				if strings.Contains(body, line) {
					return true
				}
			}
			if secret == 0 {
				t.Fatalf("%s has no line to look for", k.Name)
			}
			return strings.Contains(body, "PRIVATE KEY")
		}
		for _, k := range pairs {
			w.pair(k)
			legacy := k
			legacy.Name, legacy.Alias = "legacy-"+k.Name, "legacy-"+k.Name
			legacy.PublicKey = k.PublicKey + k.PrivateKey
			w.pair(legacy)
			halfless := k
			halfless.Name, halfless.Alias, halfless.PublicKey = "half-"+k.Name, "half-"+k.Name, ""
			w.pair(halfless)
			key := "signed-" + k.Name
			w.repository(repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic})
			do := func(op keyPairOp, status int) string {
				t.Helper()
				rec := w.keyPairs(op.method, key, op.suffix, "admin", op.body)
				if private(rec.Body.String(), k) {
					t.Fatalf("%s %s of %s answers private key material (withheld)", op.method, op.suffix, key)
				}
				if rec.Code != status {
					t.Fatalf("%s %s of %s: %d, want %d (body withheld)", op.method, op.suffix, key, rec.Code, status)
				}
				return rec.Body.String()
			}
			for _, slot := range []string{"/primary", "/secondary"} {
				get := keyPairOp{http.MethodGet, slot + "/public", ""}
				// An unset slot does not fall back to the instance's key.
				do(get, http.StatusNotFound)
				do(keyPairOp{http.MethodPost, slot, k.PrivateKey}, http.StatusBadRequest)
				do(keyPairOp{http.MethodPost, slot, k.Name}, http.StatusOK)
				if do(get, http.StatusOK) != k.PublicKey {
					t.Fatalf("%s of %s is not the pair's public half (withheld)", get.suffix, key)
				}
				do(keyPairOp{http.MethodPost, slot, legacy.Name}, http.StatusOK)
				do(get, http.StatusInternalServerError)
				do(keyPairOp{http.MethodPost, slot, halfless.Name}, http.StatusOK)
				do(get, http.StatusNotFound)
			}
			do(keyPairOp{http.MethodPost, "", k.PrivateKey}, http.StatusBadRequest)
			do(keyPairOp{http.MethodPost, "/promote", ""}, http.StatusOK)
			do(keyPairOp{http.MethodPost, "", k.Name}, http.StatusOK)
			do(keyPairOp{http.MethodPost, "/secondary", k.Name}, http.StatusOK)
			do(keyPairOp{http.MethodDelete, "/secondary", ""}, http.StatusOK)
			do(keyPairOp{http.MethodDelete, "/" + k.Name, ""}, http.StatusOK)
			do(keyPairOp{http.MethodDelete, "/primary", ""}, http.StatusNotFound)
			if private(w.logs.String(), k) {
				t.Fatalf("the server's log holds private key material of %s (withheld)", k.Name)
			}
		}
		// The failed downloads were logged, so the log was captured.
		if !strings.Contains(w.logs.String(), "download key pair public material") {
			t.Error("the server's log does not name the refused downloads")
		}
	})
}

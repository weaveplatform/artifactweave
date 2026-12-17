package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	fedmodel "github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

const clonePeerID = "jfrt@00000000-0000-4000-8000-0000000000cc"

// cloneWorld is a stopped instance's database, as a restore leaves it: an
// identity, a token signing key, a peer, a federated repository with the
// peer as a member, a stored urlBase and a module event with a consumer.
func cloneWorld(t *testing.T) (config.Config, instance.InstanceIdentity) {
	t.Helper()
	ctx := t.Context()
	cfg := testConfig(t)
	cfg.MasterKey = keyOne
	st := openCloneStore(t, cfg)
	defer func() { _ = st.Close() }()
	if _, err := openRuntimeTokens(ctx, st, tokenKeyBits); err != nil {
		t.Fatal(err)
	}
	id, err := st.Instance().Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Peers().Put(ctx, fedmodel.Peer{
		InstanceID: clonePeerID, BaseURL: "https://peer.example/artifactory", UseCases: []fedmodel.UseCase{fedmodel.UseFederatedRepo},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Repos().Create(ctx, repo.Config{Key: "fed", Class: repo.Federated, PackageType: repo.Generic, Members: []repo.Member{
		{URL: "https://peer.example/artifactory/fed"}, {URL: repo.SelfMemberURL("fed")},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Configs().Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigURLBase, Key: configdoc.BaseURLKey, Enabled: true,
		Document: []byte(`{"urlBase":"https://original.example"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Events().AppendEvent(ctx, outbox.Event{Origin: id.InstanceID, Topic: "artifact.deployed", Key: "a", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Events().RegisterConsumer(ctx, id.InstanceID, "webhooks"); err != nil {
		t.Fatal(err)
	}
	return cfg, id
}

func openCloneStore(t *testing.T, cfg config.Config) *appsql.Store {
	t.Helper()
	keys, err := Keyring(cfg)
	if err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(t.Context(), cfg, appsql.Options{Keyring: keys})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// unchanged checks that the copy still holds the original's identity and
// peer trust.
func unchanged(t *testing.T, cfg config.Config, id instance.InstanceIdentity) {
	t.Helper()
	st := openCloneStore(t, cfg)
	defer func() { _ = st.Close() }()
	got, err := st.Instance().Get(t.Context())
	if err != nil || got.InstanceID != id.InstanceID || got.ClonedFrom != "" {
		t.Fatalf("identity after a refused clone: %+v %v", got, err)
	}
	if _, err := st.Peers().Get(t.Context(), clonePeerID); err != nil {
		t.Fatalf("the peer after a refused clone: %v", err)
	}
}

// TestAccCloneInstanceRefusals: each check refuses with its message before
// anything changes.
func TestAccCloneInstanceRefusals(t *testing.T) {
	ctx := t.Context()
	cfg, id := cloneWorld(t)
	base := CloneOptions{From: id.InstanceID, BaseURL: "https://clone.example"}
	refused := func(name string, with config.Config, o CloneOptions, want string) {
		t.Helper()
		var out bytes.Buffer
		err := CloneInstance(ctx, with, o, &out)
		if err == nil || !strings.HasPrefix(err.Error(), "instance clone:") || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v, want %q", name, err, want)
		}
		unchanged(t, cfg, id)
	}
	refused("no --from", cfg, CloneOptions{}, "--from is required")
	noKey := cfg
	noKey.MasterKey = ""
	refused("no master key", noKey, base, "master_key")
	weak := cfg
	weak.MasterKey = "short"
	refused("weak master key", weak, base, "master key")
	wrongKey := cfg
	wrongKey.MasterKey = keyTwo
	refused("another master key", wrongKey, base, "the configured master key does not open the stored identity")
	refused("wrong --from", cfg, CloneOptions{From: clonePeerID, BaseURL: base.BaseURL},
		"--from "+clonePeerID+" is not this database's instance id "+id.InstanceID)
	refused("no --base-url", cfg, CloneOptions{From: id.InstanceID}, "the copy stores urlBase, the original's address")
	refused("a bad --base-url", cfg, CloneOptions{From: id.InstanceID, BaseURL: "ftp://clone"}, "nothing was changed")

	st := openCloneStore(t, cfg)
	now := time.Now()
	if ok, err := st.Leases().Acquire(ctx, work.Lease{Name: "gc", Holder: "node-1", Expires: now.Add(time.Hour)}, now); err != nil || !ok {
		t.Fatalf("lease: %v %v", ok, err)
	}
	_ = st.Close()
	refused("a held lease", cfg, base, "the database is in use (lease gc is held by node-1")

	empty := testConfig(t)
	empty.MasterKey = keyOne
	var out bytes.Buffer
	if err := CloneInstance(ctx, empty, base, &out); !errors.Is(err, ErrCloneRefused) || !strings.Contains(err.Error(), "holds no instance identity") {
		t.Fatalf("an empty database: %v", err)
	}
	unopenable := cfg
	unopenable.Database.Driver, unopenable.Database.DSN = "postgres", "postgres://%zz"
	if err := CloneInstance(ctx, unopenable, base, &out); err == nil {
		t.Fatal("an unopenable store")
	}
}

// TestAccCloneInstance: a dry run and a run that fails part way change
// nothing; the run gives the copy its own identity, drops the original's
// peer trust, and a second run reports the copy as prepared.
func TestAccCloneInstance(t *testing.T) {
	ctx := t.Context()
	cfg, id := cloneWorld(t)
	o := CloneOptions{From: id.InstanceID, BaseURL: "https://clone.example", DryRun: true}
	var out bytes.Buffer
	if err := CloneInstance(ctx, cfg, o, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "dry run; nothing was changed") || !strings.Contains(got, "  peers: 1\n") ||
		strings.Contains(got, "next steps") {
		t.Fatalf("dry run report:\n%s", got)
	}
	unchanged(t, cfg, id)

	o.DryRun = false
	boom := errors.New("injected")
	out.Reset()
	err := cloneInstance(ctx, cfg, o, &out, time.Now, func(context.Context) error { return boom })
	if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "instance clone: nothing was changed") || out.Len() != 0 {
		t.Fatalf("a failure part way: %v, %q", err, out.String())
	}
	unchanged(t, cfg, id)

	at := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	if err := cloneInstance(ctx, cfg, o, &out, func() time.Time { return at }, nil); err != nil {
		t.Fatal(err)
	}
	st := openCloneStore(t, cfg)
	next, err := st.Instance().Get(ctx)
	if err != nil || next.InstanceID == id.InstanceID || next.ClonedFrom != id.InstanceID || !next.ClonedAt.Equal(at) ||
		next.NamespaceID == id.NamespaceID {
		t.Fatalf("identity after the clone: %+v %v", next, err)
	}
	report := out.String()
	for _, want := range []string{
		"instance clone: prepared " + next.InstanceID + " as a clone of " + id.InstanceID,
		"archive namespace: " + id.NamespaceID + " -> " + next.NamespaceID,
		"  peers: 1\n", "  federated repositories left with only their own member: 1\n",
		"  stored base URLs set to --base-url: 1\n", "  token signing keys rotated: 1\n",
		"  hot: fs ", "  cold: none\n",
		"GET /artifactory/api/system/service_id answers " + next.InstanceID,
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report lacks %q:\n%s", want, report)
		}
	}
	if _, err := st.Peers().Get(ctx, clonePeerID); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the original's peer on the clone: %v", err)
	}
	if fed, err := st.Repos().Get(ctx, "fed"); err != nil || len(fed.Members) != 1 {
		t.Fatalf("federated repository on the clone: %+v %v", fed, err)
	}
	if base, _, err := configdoc.StoredScalar(ctx, st.Configs(), configdoc.ConfigURLBase, configdoc.URLBaseField); err != nil || base != "https://clone.example" {
		t.Fatalf("urlBase on the clone: %q %v", base, err)
	}
	if _, pos, err := st.Events().Next(ctx, next.InstanceID, "webhooks", 1); err != nil || pos.Seq != 0 {
		t.Fatalf("the moved consumer: %+v %v", pos, err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	for range 2 {
		if err := announceClone(ctx, st, log); err != nil {
			t.Fatal(err)
		}
	}
	want := "instance " + next.InstanceID + " was prepared as a clone of " + id.InstanceID + " at 2026-12-17T09:30:00Z"
	if strings.Count(logs.String(), "level=INFO") != 1 || !strings.Contains(logs.String(), want) {
		t.Fatalf("announcement:\n%s", logs.String())
	}
	_ = st.Close()

	out.Reset()
	if err := CloneInstance(ctx, cfg, o, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "instance clone: this copy was already prepared as "+next.InstanceID+
		" from "+id.InstanceID+" at 2026-12-17T09:30:00Z; nothing changed\n" {
		t.Fatalf("second run: %q", got)
	}
}

// TestUnitCloneStoreLocation names each backend's location.
func TestUnitCloneStoreLocation(t *testing.T) {
	cfg := testConfig(t)
	for _, tc := range []struct {
		b    config.Blob
		cold bool
		want string
	}{
		{config.Blob{}, true, "none"},
		{config.Blob{BlobBackend: config.BlobBackend{Backend: "fs"}}, true, "fs " + filepath.Join(cfg.DataDir, "cold-blobs")},
		{config.Blob{BlobBackend: config.BlobBackend{Backend: "s3", S3: config.BlobS3{Bucket: "b"}}}, false, "s3 bucket b"},
		{config.Blob{BlobBackend: config.BlobBackend{Backend: "gcs", GCS: config.BlobGCS{Bucket: "g"}}}, false, "gcs bucket g"},
		{config.Blob{BlobBackend: config.BlobBackend{Backend: "azure", Azure: config.BlobAzure{Container: "c"}}}, false, "azure container c"},
		{config.Blob{BlobBackend: config.BlobBackend{Backend: "mirror"}, Mirror: config.BlobMirror{Members: []string{"a", "b"}}}, false, "mirror of a, b"},
	} {
		if got := cloneStoreLocation(cfg, tc.b, tc.cold); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.b, got, tc.want)
		}
	}
}

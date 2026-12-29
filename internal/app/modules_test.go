package app

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	workersmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// buildModules over a store whose every call panics, because its embedded
// moduleStore is nil, succeeds: no constructor reads or writes anything, so
// building the modules after the work queue moves none of OpenRuntime's I/O.
// Without a store, the first constructor's refusal names its module.
func TestUnitBuildModulesDoesNoIO(t *testing.T) {
	mods, err := buildModules(t.Context(), config.Default(), moduleDeps{store: struct{ moduleStore }{}})
	if err != nil {
		t.Fatal(err)
	}
	if mods.access == nil || mods.artifacts == nil || mods.configuration == nil || mods.notifications == nil ||
		mods.retention == nil || mods.federation == nil || mods.releases == nil || mods.workers == nil ||
		mods.evidence == nil {
		t.Fatalf("modules = %+v, want all nine", mods)
	}
	// The worker-host pool is built without starting a helper, and closing
	// it, as every failed start and Runtime.Close does, needs none.
	if mods.sandbox == nil {
		t.Fatal("no worker-host pool")
	}
	if err := mods.closeSandbox(t.Context()); err != nil {
		t.Fatalf("close the unused pool: %v", err)
	}
	if err := (modules{}).closeSandbox(t.Context()); err != nil {
		t.Fatalf("close without a pool: %v", err)
	}
	if _, err := buildModules(t.Context(), config.Default(), moduleDeps{}); err == nil ||
		!strings.HasPrefix(err.Error(), "access: ") {
		t.Fatalf("buildModules without a store = %v, want the access module's refusal", err)
	}
}

// TestUnitPoolOptionsFromWorkerLimits: every workers.* limit the pool
// enforces reaches its options under its own name.
func TestUnitPoolOptionsFromWorkerLimits(t *testing.T) {
	cfg, err := config.Load(config.LoadOptions{Flags: map[string]string{
		"workers.hosts": "2", "workers.queue_timeout": "1s", "workers.timeout": "3s",
		"workers.call_timeout": "2s", "workers.memory_limit": "16MiB", "workers.cpu_limit": "500ms",
		"workers.payload_limit": "1KiB", "workers.host_recycle_after": "3",
	}})
	if err != nil {
		t.Fatal(err)
	}
	got := poolOptions(cfg.WorkerLimits(), nil)
	if got.Hosts != 2 || got.QueueTimeout != time.Second || got.Timeout != 3*time.Second ||
		got.CallTimeout != 2*time.Second || got.MemoryLimit != 16<<20 || got.CPULimit != 500*time.Millisecond ||
		got.PayloadLimit != 1<<10 || got.RecycleAfter != 3 {
		t.Fatalf("pool options %+v", got)
	}
}

// TestUnitWorkerFilterPatternsAreAnt: a worker's includePatterns and
// excludePatterns are Ant patterns, as the specification states (baseline
// rule 6), read as a repository's include and exclude patterns read them:
// only the composition root sees both modules, so it holds the workers
// model to the artifacts module's answers for files. "**" crosses folders
// and matches none, so "**/*.jar" matches a.jar and org/acme/a.jar.
func TestUnitWorkerFilterPatternsAreAnt(t *testing.T) {
	yes := true
	for _, c := range []struct {
		include, exclude []string
		name             string
		want             bool
	}{
		{nil, nil, "a.jar", true},
		{[]string{"**/*.jar"}, nil, "a.jar", true},
		{[]string{"**/*.jar"}, nil, "org/acme/a.jar", true},
		{[]string{"**/*.jar"}, nil, "org/acme/a.pom", false},
		{[]string{"org/**"}, nil, "org/acme/a.jar", true},
		{[]string{"org/**"}, nil, "com/acme/a.jar", false},
		{[]string{"**/*.jar"}, []string{"tmp/**"}, "tmp/x/y.jar", false},
		{[]string{"**/*.jar"}, []string{"tmp/**"}, "lib/x/y.jar", true},
		{[]string{"*.jar"}, nil, "a.jar", true},
		// A single star stays within one folder.
		{[]string{"*.jar"}, nil, "org/a.jar", false},
		{[]string{"a/*"}, nil, "a/b/c", false},
		{[]string{"team-?"}, []string{"team-s"}, "team-a", true},
		{[]string{"team-?"}, []string{"team-s"}, "team-s", false},
	} {
		worker := workersmodel.WorkerFilter{
			AnyLocal: &yes, IncludePatterns: c.include, ExcludePatterns: c.exclude,
		}.Matches("libs", repo.Local, c.name)
		cfg := repo.Config{}
		if len(c.include) > 0 {
			in := strings.Join(c.include, ",")
			cfg.IncludesPattern = &in
		}
		if len(c.exclude) > 0 {
			ex := strings.Join(c.exclude, ",")
			cfg.ExcludesPattern = &ex
		}
		repository := repo.PatternsOf(cfg).Accepts(c.name, false)
		if worker != c.want || repository != c.want {
			t.Errorf("%+v: worker %t, repository %t, want %t", c, worker, repository, c.want)
		}
	}
}

// TestAccRuntimeTokens: the first start creates the instance identity and the
// signing key; a restart keeps both, so a token issued before it still
// verifies.
func TestAccRuntimeTokens(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rt, err := OpenRuntime(ctx, cfg, log, RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id, err := rt.Store.Instance().Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if instance.ValidateInstanceID(id.InstanceID) != nil || rt.Tokens.Issuer() == "" {
		t.Fatalf("identity %q, issuer %q", id.InstanceID, rt.Tokens.Issuer())
	}
	issued, err := rt.Tokens.Issue(ctx, token.Request{Username: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}
	rt, err = OpenRuntime(ctx, cfg, log, RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close(ctx) }()
	again, err := rt.Store.Instance().Get(ctx)
	if err != nil || again.InstanceID != id.InstanceID {
		t.Fatalf("identity changed: %q, %v", again.InstanceID, err)
	}
	keys, err := rt.Store.Keys().SigningKeys(ctx)
	if err != nil || len(keys) != 1 {
		t.Fatalf("signing keys %d, %v", len(keys), err)
	}
	if _, err := rt.Tokens.Verify(ctx, issued.AccessToken); err != nil {
		t.Fatalf("a token issued before the restart: %v", err)
	}
}

// instanceOf replaces a store's instance identity store.
type instanceOf struct {
	*inmem.Store
	inst instance.InstanceStore
}

func (s instanceOf) Instance() instance.InstanceStore { return s.inst }

type fakeInstance struct {
	instance.InstanceStore
	getErr, initErr error
}

func (f fakeInstance) Init(context.Context, instance.InstanceIdentity) error { return f.initErr }

func (f fakeInstance) Get(context.Context) (instance.InstanceIdentity, error) {
	return instance.InstanceIdentity{}, f.getErr
}

func (f fakeInstance) ID(context.Context) (string, error) { return "", f.getErr }

func (f fakeInstance) Update(context.Context, instance.InstanceIdentity) error { return nil }

func TestAccOpenTokensWithoutIdentity(t *testing.T) {
	ctx := context.Background()
	// The identity cannot be read back: the token service refuses to start.
	if _, err := openTokens(
		ctx,
		instanceOf{inmem.New(), fakeInstance{getErr: kernel.ErrNotFound}},
		tokenKeyBits,
	); err == nil {
		t.Fatal("tokens without an identity")
	}
}

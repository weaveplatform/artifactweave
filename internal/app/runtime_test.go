package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/s3"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
)

// syncBuffer is a log sink the repair goroutine and the test share.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p) //nolint:wrapcheck // test sink
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestAccRuntimeRunsRepair(t *testing.T) {
	orig := repairEvery
	repairEvery = 10 * time.Millisecond
	t.Cleanup(func() { repairEvery = orig })
	var logs syncBuffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cfg := testConfig(t)
	cfg.Blob = mirrorConfig()
	cfg.ColdBlob = config.Blob{BlobBackend: config.BlobBackend{Backend: "fs"}}
	ctx := context.Background()
	rt, err := OpenRuntime(ctx, cfg, log, RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rt.coldBlobs == nil || len(rt.mirrors) != 1 {
		t.Fatalf("runtime %+v", rt)
	}
	blobtest.Put(ctx, t, rt.coldBlobs, []byte("archived"))
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(logs.String(),
		"blob mirror repair: nothing to do"); {
		if time.Now().After(deadline) {
			t.Fatalf("no repair pass logged:\n%s", logs.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAccOpenRuntimeErrors(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ghost := func(b *config.Blob) { b.Mirror.Members = append(b.Mirror.Members, "ghost") }
	for name, tune := range map[string]func(*config.Config){
		"bad master key": func(c *config.Config) { c.MasterKey = "not a key" },
		"bad database": func(c *config.Config) {
			c.Database.Driver, c.Database.DSN = "postgres", "postgres://%zz"
		},
		"hot tier":  func(c *config.Config) { c.Blob = mirrorConfig(); ghost(&c.Blob) },
		"cold tier": func(c *config.Config) { c.ColdBlob = mirrorConfig(); ghost(&c.ColdBlob) },
	} {
		cfg := testConfig(t)
		tune(&cfg)
		if _, err := OpenRuntime(ctx, cfg, log, RuntimeOptions{}); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
	// run reports a failed start without listening.
	cfg := testConfig(t)
	cfg.Blob = mirrorConfig()
	ghost(&cfg.Blob)
	if err := run(ctx, cfg, log, nil); !errors.Is(err, errBlobStore) ||
		!strings.HasPrefix(err.Error(), "start:") {
		t.Fatalf("run = %v", err)
	}
}

func TestAccRuntimeCloseReportsStoreError(t *testing.T) {
	boom := errors.New("boom")
	rt := &Runtime{stopLoops: func() {}, closeStore: func() error { return boom }}
	if err := rt.Close(context.Background()); !errors.Is(err, boom) ||
		!strings.HasPrefix(err.Error(), "close:") {
		t.Fatalf("close = %v", err)
	}
}

// TestAccRuntimeOnPostgresAndMinIO starts the runtime the way a production
// install would: PostgreSQL metadata and an S3 blob store whose credentials
// come from the AWS default chain. It needs Docker and skips without it; CI
// runs it on Linux.
func TestAccRuntimeOnPostgresAndMinIO(t *testing.T) {
	dsn := sqltest.PostgresDSN(t)
	minio := containertest.MinIO(t)
	isolateAWS(t)
	t.Setenv("AWS_ACCESS_KEY_ID", minio.User)
	t.Setenv("AWS_SECRET_ACCESS_KEY", minio.Password)
	ctx := context.Background()
	client, _, err := s3.NewClient(ctx, s3.ClientConfig{
		Endpoint: minio.URL, Region: "us-east-1", PathStyle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.CreateBucket(ctx, &awss3.CreateBucketInput{
		Bucket: aws.String("artifacts"),
	}); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(t)
	cfg.Database.Driver, cfg.Database.DSN = "postgres", dsn
	cfg.Blob = config.Blob{BlobBackend: config.BlobBackend{
		Backend: "s3",
		S3: config.BlobS3{
			Bucket: "artifacts", Endpoint: minio.URL, Region: "us-east-1", PathStyle: true,
		},
	}}
	rt, err := OpenRuntime(
		ctx,
		cfg,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeOptions{},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rt.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	body := blobtest.Content(42, 9<<20)
	info := blobtest.Put(ctx, t, rt.Blobs, body)
	r, _, err := rt.Blobs.Open(ctx, info.Digests.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("read back %d bytes, %v", len(got), err)
	}
}

// TestAccRuntimeRunsGC applies gcConfig through the bootstrap descriptor and
// sees the shared scheduler run passes on it; a restart keeps the one
// schedule the descriptor set rather than adding the default beside it.
func TestAccRuntimeRunsGC(t *testing.T) {
	var logs syncBuffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cfg := testConfig(t)
	cfg.Bootstrap.Descriptor = writeFile(t, "gcConfig:\n  cronExp: '* * * * * ?'\n")
	ctx := context.Background()
	for start := range 2 {
		rt, err := OpenRuntime(ctx, cfg, log, RuntimeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rt.modules.artifacts.GC() == nil || rt.location.Type != "file-system" {
			t.Fatalf("runtime %+v", rt)
		}
		// A fire every second is always overdue by the time its occurrence
		// runs on a loaded runner, so this also proves lateness alone never
		// skips a pass. The bound is for a stalled scheduler, not a timing.
		passes := strings.Count(logs.String(), "garbage collection: nothing to do")
		for deadline := time.Now().Add(30 * time.Second); strings.Count(logs.String(),
			"garbage collection: nothing to do") == passes; {
			if time.Now().After(deadline) {
				t.Fatalf("start %d: no scheduled garbage collection pass logged:\n%s", start, logs.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
		policy, err := artifacts.StoragePoliciesOf(rt.Store).Current(ctx)
		if err != nil || policy.GCCron != "* * * * * ?" {
			t.Fatalf("start %d: effective policy %+v, %v", start, policy, err)
		}
		if err := rt.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAccRuntimeSQLitePathsKeepArtifactStoresIndependent(t *testing.T) {
	for _, kind := range []repo.PackageType{repo.PyPI, repo.Conan} {
		t.Run(string(kind), func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"state#one", "state#two", "stateplain"} {
				cfg := config.Default()
				cfg.DataDir = filepath.Join(dir, name)
				rt, err := OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
				if err != nil {
					t.Fatal(err)
				}
				createErr := rt.Store.Repos().Create(t.Context(), repo.Config{Key: string(kind), Class: repo.Local, PackageType: kind})
				if err := rt.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				t.Logf("%s %s create repository: %v", kind, name, createErr)
				if createErr != nil {
					t.Errorf("different data directory reused artifact store: %v", createErr)
				}
				if _, err := os.Stat(cfg.SQLitePath()); err != nil {
					t.Errorf("configured database file missing: %v", err)
				}
			}
		})
	}
}

func TestAccRuntimeSQLiteExplicitPathsRemainLiteral(t *testing.T) {
	for _, prefix := range []string{"", "file:"} {
		t.Run(map[bool]string{false: "path", true: "file-prefix"}[prefix != ""], func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"state#one.db", "state#two.db", "state%23one.db", "state space.db"} {
				cfg := testConfig(t)
				path := filepath.Join(dir, name)
				cfg.Database.DSN = prefix + path
				rt, err := OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
				if err != nil {
					t.Fatal(err)
				}
				createErr := rt.Store.Repos().Create(t.Context(), repo.Config{Key: "pypi", Class: repo.Local, PackageType: repo.PyPI})
				if err := rt.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				if createErr != nil {
					t.Fatal("explicit path reused another store", createErr)
				}
				if _, err := os.Stat(path); err != nil {
					t.Fatal("configured file missing", err)
				}
			}
		})
	}
}

func TestAccOpenRuntimeRejectsSharedBlobStorageBeforeOpeningStores(t *testing.T) {
	for _, tc := range []struct {
		name, diagnostic string
		setup            func(*config.Config)
	}{
		{"filesystem defaults", "blob.fs and cold_blob.fs overlap", func(c *config.Config) {
			c.Blob = config.Blob{BlobBackend: config.BlobBackend{Backend: "fs"}}
			c.ColdBlob = config.Blob{BlobBackend: config.BlobBackend{
				Backend: "fs", FS: config.BlobFS{Root: c.BlobRoot()},
			}}
		}},
		{"shared cloud bucket", "blob.s3 and cold_blob.s3 overlap", func(c *config.Config) {
			c.Blob = config.Blob{BlobBackend: config.BlobBackend{
				Backend: "s3", S3: config.BlobS3{Bucket: "archive-test", Endpoint: "https://s3.us-east-1.amazonaws.com", Prefix: "/packages"},
			}}
			c.ColdBlob = config.Blob{BlobBackend: config.BlobBackend{
				Backend: "s3", S3: config.BlobS3{Bucket: "archive-test", Endpoint: "https://S3.eu-west-1.amazonaws.com.:443/", Prefix: "packages/cold"},
			}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.DataDir = filepath.Join(cfg.DataDir, "not-created")
			tc.setup(&cfg)
			rt, err := OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
			if rt != nil {
				t.Cleanup(func() { _ = rt.Close(context.Background()) })
			}
			if rt != nil || !errors.Is(err, config.ErrInvalidValue) || !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("runtime = %v, error = %v", rt, err)
			}
			if _, err := os.Stat(cfg.DataDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("runtime opened a store before validating blob isolation: %v", err)
			}
		})
	}
}

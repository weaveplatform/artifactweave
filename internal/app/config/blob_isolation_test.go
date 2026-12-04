package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func isolatedBlob(backend BlobBackend) Blob { return Blob{BlobBackend: backend} }

func isolationFS(root string) BlobBackend { return BlobBackend{Backend: "fs", FS: BlobFS{Root: root}} }

func isolationMirror(member string, backend BlobBackend) Blob {
	return Blob{
		BlobBackend: BlobBackend{Backend: "mirror"},
		Mirror:      BlobMirror{Members: []string{member}},
		Stores:      map[string]BlobStore{member: {BlobBackend: backend}},
	}
}

func TestUnitValidateFilesystemBlobIsolation(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	single := filepath.Join(base, "shared")
	for _, tc := range []struct {
		name      string
		hot, cold Blob
		conflict  []string
	}{
		{
			name: "no cold tier", hot: isolatedBlob(isolationFS("")), cold: Blob{},
		},
		{
			name: "different defaults", hot: isolatedBlob(isolationFS("")), cold: isolatedBlob(isolationFS("")),
		},
		{
			name: "same name in different mirror roots", hot: isolationMirror("disk", isolationFS("")), cold: isolationMirror("disk", isolationFS("")),
		},
		{
			name: "inactive mirror assignment is ignored", hot: Blob{
				BlobBackend: isolationFS(""),
				Stores:      map[string]BlobStore{"unused": {BlobBackend: isolationFS(single)}},
			}, cold: isolatedBlob(isolationFS(single)),
		},
		{
			name: "same directory with dot segments", hot: isolatedBlob(isolationFS(single)), cold: isolatedBlob(isolationFS(base + "/child/../shared")),
			conflict: []string{"blob.fs", "cold_blob.fs"},
		},
		{
			name: "explicit cold root matches hot default", hot: isolatedBlob(isolationFS("")), cold: isolatedBlob(isolationFS(filepath.Join(base, "blobs"))),
			conflict: []string{"blob.fs", "cold_blob.fs"},
		},
		{
			name: "explicit hot root matches cold mirror default", hot: isolatedBlob(isolationFS(filepath.Join(base, "cold-blob-stores", "disk"))),
			cold: isolationMirror("disk", isolationFS("")), conflict: []string{"blob.fs", "cold_blob.stores.disk.fs"},
		},
		{
			name: "nested content directories", hot: isolationMirror("disk", isolationFS(single)), cold: isolatedBlob(isolationFS(filepath.Join(single, "sha256", "archive"))),
			conflict: []string{"blob.stores.disk.fs", "cold_blob.fs"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := Default()
			cfg.DataDir, cfg.Blob, cfg.ColdBlob = base, tc.hot, tc.cold
			err := cfg.Validate()
			if len(tc.conflict) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			requireBlobConflict(t, err, tc.conflict...)
		})
	}
}

func TestUnitValidateFilesystemBlobAliases(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target, alias := filepath.Join(base, "target"), filepath.Join(base, "alias")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, alias); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("host cannot create a symlink: %v", err)
		}
		t.Fatal(err)
	}
	cfg := Default()
	cfg.Blob = isolatedBlob(isolationFS(filepath.Join(target, "new-store")))
	cfg.ColdBlob = isolatedBlob(isolationFS(filepath.Join(alias, "new-store")))
	requireBlobConflict(t, cfg.Validate(), "blob.fs", "cold_blob.fs")
	if _, err := os.Stat(filepath.Join(target, "new-store")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("validation created the backend directory: %v", err)
	}

	// Two different roots can still share their actual content directory.
	rootA, rootB := filepath.Join(base, "a"), filepath.Join(base, "b")
	for _, root := range []string{rootA, rootB} {
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(root, "sha256")); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Blob, cfg.ColdBlob = isolatedBlob(isolationFS(rootA)), isolatedBlob(isolationFS(rootB))
	requireBlobConflict(t, cfg.Validate(), "blob.fs", "cold_blob.fs")
}

func requireBlobConflict(t *testing.T, err error, locations ...string) {
	t.Helper()
	if !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("want invalid blob isolation, got %v", err)
	}
	for _, location := range locations {
		if !strings.Contains(err.Error(), location) {
			t.Errorf("error should identify %q: %v", location, err)
		}
	}
}

func TestUnitBlobIsolationAzureAddressUsesEffectiveConnection(t *testing.T) {
	t.Parallel()
	address := func(settings BlobAzure) blobServiceAddress {
		t.Helper()
		got, err := azureBlobAddress(blobDestination{
			configKey: "cold_blob.stores.vault", backend: BlobBackend{Backend: "azure", Azure: settings},
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, tc := range []struct {
		name     string
		settings BlobAzure
	}{
		{"explicit primary URL", BlobAzure{Endpoint: "https://ARCHIVES.blob.core.windows.net.:443/"}},
		{"private link alias", BlobAzure{Endpoint: "https://archives.privatelink.blob.core.windows.net"}},
		{"secondary replica alias", BlobAzure{Endpoint: "https://archives-secondary.blob.core.windows.net"}},
		{"connection string precedes endpoint", BlobAzure{
			Endpoint:         "https://other.blob.core.windows.net",
			ConnectionString: "DefaultEndpointsProtocol=https;AccountName=archives;AccountKey=c2VjcmV0",
		}},
		{"SAS supplied by connection string", BlobAzure{
			ConnectionString: "BlobEndpoint=https://archives.blob.core.windows.net/;SharedAccessSignature=sv=test&sig=secret-test-marker",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := address(tc.settings), address(BlobAzure{Account: "archives"}); got != want {
				t.Fatalf("Azure namespace address = %+v, want %+v", got, want)
			}
		})
	}
}

func isolationS3(bucket, prefix, endpoint string) BlobBackend {
	return BlobBackend{Backend: "s3", S3: BlobS3{Bucket: bucket, Prefix: prefix, Endpoint: endpoint}}
}

func isolationGCS(bucket, prefix, endpoint string) BlobBackend {
	return BlobBackend{Backend: "gcs", GCS: BlobGCS{Bucket: bucket, Prefix: prefix, Endpoint: endpoint}}
}

func TestUnitValidateCloudBlobIsolation(t *testing.T) {
	t.Setenv("STORAGE_EMULATOR_HOST", "")
	const bucket = "archives"
	drained := isolationMirror("old", isolationS3(bucket, "/archive", "https://S3.dualstack.eu-west-1.AMAZONAWS.com.:443/"))
	no := false
	old := drained.Stores["old"]
	old.WriteEnabled = &no
	drained.Stores["old"] = old
	drained.Stores["active"] = BlobStore{BlobBackend: isolationFS("")}
	drained.Mirror.Members = append(drained.Mirror.Members, "active")

	for _, tc := range []struct {
		name      string
		hot, cold Blob
		conflict  []string
	}{
		{
			name: "draining mirror member still overlaps regional AWS alias and child prefix",
			hot:  drained, cold: isolationMirror("remote", isolationS3(bucket, "archive/cold/", "https://s3-us-east-1.amazonaws.com")),
			conflict: []string{"blob.stores.old.s3", "cold_blob.stores.remote.s3"},
		},
		{
			name: "default GCS and explicit JSON endpoint",
			hot:  isolatedBlob(isolationGCS(bucket, "/archive", "")),
			cold: isolatedBlob(isolationGCS(bucket, "archive/", "https://storage.googleapis.com/storage/v1/")), conflict: []string{"blob.gcs", "cold_blob.gcs"},
		},
		{
			name: "GCS interoperability over S3",
			hot:  isolatedBlob(isolationS3(bucket, "", "https://storage.googleapis.com")),
			cold: isolatedBlob(isolationGCS(bucket, "cold", "")), conflict: []string{"blob.s3", "cold_blob.gcs"},
		},
		{
			name: "S3 endpoint credentials do not split a namespace",
			hot:  isolatedBlob(isolationS3(bucket, "", "http://user:userinfo-secret@storage.invalid:9000/tenant?token=query-secret")),
			cold: isolatedBlob(isolationS3(bucket, "cold", "http://STORAGE.invalid:9000/tenant/")), conflict: []string{"blob.s3", "cold_blob.s3"},
		},
		{
			name: "same S3 service with disjoint prefixes",
			hot:  isolatedBlob(isolationS3(bucket, "archive", "https://s3.us-east-1.amazonaws.com")),
			cold: isolatedBlob(isolationS3(bucket, "archived", "https://s3.eu-west-1.amazonaws.com")),
		},
		{
			name: "same S3 bucket at distinct explicit private endpoints",
			hot:  isolatedBlob(isolationS3(bucket, "", "http://one.invalid:9000")),
			cold: isolatedBlob(isolationS3(bucket, "", "http://two.invalid:9000")),
		},
		{
			name:     "implicit S3 can target the explicit private endpoint",
			hot:      isolatedBlob(isolationS3(bucket, "", "")),
			cold:     isolatedBlob(isolationS3(bucket, "cold", "http://private.invalid:9000")),
			conflict: []string{"blob.s3", "cold_blob.s3", "set the S3 endpoint explicitly"},
		},
		{
			name:     "implicit S3 can target a GCS interoperability gateway",
			hot:      isolatedBlob(isolationS3(bucket, "", "")),
			cold:     isolatedBlob(isolationGCS(bucket, "cold", "")),
			conflict: []string{"blob.s3", "cold_blob.gcs", "set the S3 endpoint explicitly"},
		},
		{
			name:     "two implicit S3 endpoints can be shared despite different profiles and regions",
			hot:      isolatedBlob(BlobBackend{Backend: "s3", S3: BlobS3{Bucket: bucket, Region: "us-east-1", Profile: "hot"}}),
			cold:     isolatedBlob(BlobBackend{Backend: "s3", S3: BlobS3{Bucket: bucket, Region: "us-west-2", Profile: "cold"}}),
			conflict: []string{"blob.s3", "cold_blob.s3", "set the S3 endpoint explicitly"},
		},
		{
			name: "different known providers with explicit endpoints",
			hot:  isolatedBlob(isolationS3(bucket, "", "https://s3.amazonaws.com")),
			cold: isolatedBlob(isolationGCS(bucket, "", "https://storage.googleapis.com")),
		},
		{
			name: "same S3 service with different buckets",
			hot:  isolatedBlob(isolationS3(bucket, "", "")), cold: isolatedBlob(isolationS3("cold-archives", "", "")),
		},
		{
			name:     "custom bucket service exposes S3 and GCS interfaces",
			hot:      isolatedBlob(isolationS3(bucket, "", "http://emulator.invalid:9000/tenant")),
			cold:     isolatedBlob(isolationGCS(bucket, "cold", "http://EMULATOR.invalid:9000/tenant/storage/v1/")),
			conflict: []string{"blob.s3", "cold_blob.gcs"},
		},
		{
			name: "same GCS bucket name at distinct explicit endpoints",
			hot:  isolatedBlob(isolationGCS(bucket, "", "http://emulator.invalid:9000/storage/v1")),
			cold: isolatedBlob(isolationGCS(bucket, "", "http://emulator.invalid:9100/storage/v1")),
		},
		{
			name: "Azure connection string overlaps an account endpoint",
			hot:  isolatedBlob(BlobBackend{Backend: "azure", Azure: BlobAzure{Account: "archives", Container: "packages", Prefix: "/old", SASToken: "hot-secret"}}),
			cold: isolationMirror("vault", BlobBackend{Backend: "azure", Azure: BlobAzure{
				Container: "packages", Prefix: "old/cold", Endpoint: "https://ignored.invalid",
				ConnectionString: "BlobEndpoint=https://archives.blob.core.windows.net/;SharedAccessSignature=sv=test&sig=cold-secret",
			}}),
			conflict: []string{"blob.azure", "cold_blob.stores.vault.azure"},
		},
		{
			name: "same Azure account with different containers",
			hot:  isolatedBlob(BlobBackend{Backend: "azure", Azure: BlobAzure{Account: "archives", Container: "packages"}}),
			cold: isolatedBlob(BlobBackend{Backend: "azure", Azure: BlobAzure{Account: "archives", Container: "archived"}}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Default()
			cfg.Blob, cfg.ColdBlob = tc.hot, tc.cold
			err := cfg.Validate()
			if len(tc.conflict) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			requireBlobConflict(t, err, tc.conflict...)
			for _, secret := range []string{"userinfo-secret", "query-secret", "hot-secret", "cold-secret"} {
				if strings.Contains(err.Error(), secret) {
					t.Error("blob isolation error disclosed a credential")
				}
			}
		})
	}
}

func TestUnitValidateGCSBlobIsolationMatchesEmulatorEndpoint(t *testing.T) {
	t.Setenv("STORAGE_EMULATOR_HOST", "emulator.invalid:9000")
	cfg := Default()
	cfg.Blob = isolatedBlob(isolationGCS("archives", "", "http://EMULATOR.invalid:9000/storage/v1/"))
	cfg.ColdBlob = isolatedBlob(isolationGCS("archives", "", ""))
	requireBlobConflict(t, cfg.Validate(), "blob.gcs", "cold_blob.gcs")
}

func TestUnitValidateBlobIsolationRedactsUnparseableAzureCredentials(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.Blob = isolatedBlob(BlobBackend{Backend: "azure", Azure: BlobAzure{Account: "archives", Container: "packages"}})
	cfg.ColdBlob = isolatedBlob(BlobBackend{Backend: "azure", Azure: BlobAzure{
		Container:        "packages",
		ConnectionString: "AccountName=archives;AccountKey=connection-secret-not-base64!",
	}})
	err := cfg.Validate()
	requireBlobConflict(t, err, "cold_blob.azure.connection_string")
	if strings.Contains(err.Error(), "connection-secret") {
		t.Fatal("invalid Azure connection string error disclosed its key")
	}
}

func TestUnitLoadBlobIsolationUsesFinalConfiguration(t *testing.T) {
	file := writeFile(t, `blob:
  backend: s3
  s3:
    bucket: archive-test
    endpoint: https://s3.us-east-1.amazonaws.com
    prefix: hot
cold_blob:
  backend: s3
  s3:
    bucket: archive-test
    endpoint: https://s3.eu-west-1.amazonaws.com
    prefix: hot/cold
`)
	_, err := Load(LoadOptions{File: file})
	requireBlobConflict(t, err, "blob.s3", "cold_blob.s3")

	cfg, err := Load(LoadOptions{File: file, Env: envOf(map[string]string{
		"ARTIFACTWEAVE_COLD_BLOB_S3_PREFIX": "cold",
	})})
	if err != nil || cfg.ColdBlob.S3.Prefix != "cold" {
		t.Fatalf("isolated environment override did not load: %v", err)
	}
}

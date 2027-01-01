package artifacts_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1" //nolint:gosec // apk v2's wire format.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	alpinefmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/alpine"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// unsignedAPK is an apk v2 package without a signature stream, which a
// deploy accepts.
func unsignedAPK(t *testing.T, name, version string) string {
	t.Helper()
	stream := func(file, body string, last bool) []byte {
		var out bytes.Buffer
		gz := gzip.NewWriter(&out)
		tw := tar.NewWriter(gz)
		h := &tar.Header{Name: file, Mode: 0o644, Size: int64(len(body))}
		if last {
			sum := sha1.Sum([]byte(body)) //nolint:gosec // apk v2's checksum of a file.
			h.PAXRecords = map[string]string{"APK-TOOLS.checksum.SHA1": hex.EncodeToString(sum[:])}
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
		// apk reads the streams as one tar, so only the last ends it.
		end := tw.Flush
		if last {
			end = tw.Close
		}
		if err := end(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	data := stream("message", name+" "+version, true)
	sum := sha256.Sum256(data)
	control := stream(".PKGINFO", fmt.Sprintf(
		"pkgname = %s\npkgver = %s\narch = x86_64\nsize = 1\ndatahash = %s\n",
		name, version, hex.EncodeToString(sum[:])), false)
	return string(control) + string(data)
}

// A local Alpine index is built without a package the repository's patterns
// reject, and a change of the patterns rebuilds it, as captured on JFrog
// 7.184.0: apk then resolves the version it can download.
func TestAccAlpineIndexLeavesOutAnExcludedPackage(t *testing.T) {
	w := harness.NewRemoteWorld(t)
	if err := w.Runtime.Store.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{
		Key: "apk-local", Class: repo.Local, PackageType: repo.Alpine,
	})); err != nil {
		t.Fatal(err)
	}
	const folder = "v3/main/x86_64/"
	for _, v := range []string{"1.0.0-r0", "2.0.0-r0"} {
		wantStatus(t, w.Request(http.MethodPut, "/artifactory/apk-local/"+folder+"demo-"+v+".apk",
			"admin", unsignedAPK(t, "demo", v)), http.StatusCreated)
	}
	listed := func() []string {
		t.Helper()
		if err := w.Runtime.Work.EnsureFresh(t.Context(), alpinefmt.KindIndex, "apk-local"); err != nil {
			t.Fatal(err)
		}
		const index = folder + alpinefmt.IndexName
		rec := w.Request(http.MethodGet, "/artifactory/apk-local/"+index, "admin", "")
		wantStatus(t, rec, http.StatusOK)
		packages, err := alpinefmt.DecodeIndex(t.Context(), rec.Body.Bytes(), index)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range packages {
			out = append(out, p.Version)
		}
		slices.Sort(out)
		return out
	}
	for _, c := range []struct {
		exclude string
		want    []string
	}{
		{"", []string{"1.0.0-r0", "2.0.0-r0"}},
		{"**/demo-2.0.0-r0.apk", []string{"1.0.0-r0"}},
		{"", []string{"1.0.0-r0", "2.0.0-r0"}},
	} {
		wantStatus(t, w.Request(http.MethodPost, "/artifactory/api/repositories/apk-local", "admin",
			`{"excludesPattern":"`+c.exclude+`"}`, "Content-Type", "application/json"), http.StatusOK)
		if _, err := w.Runtime.Store.WorkQueue().Get(t.Context(), format.KindReindex, "apk-local"); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("a change of the patterns queued a full reindex: %v", err)
		}
		if got := listed(); !slices.Equal(got, c.want) {
			t.Errorf("excluding %q the index lists %s, want %s", c.exclude,
				strings.Join(got, ", "), strings.Join(c.want, ", "))
		}
	}
}

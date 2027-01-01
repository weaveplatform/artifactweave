package maven_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// wantPolicyRefusal fails t unless rec, the answer to method, is 409 and,
// on a GET, message in Artifactory's error envelope.
func wantPolicyRefusal(t *testing.T, rec *httptest.ResponseRecorder, method, message string) {
	t.Helper()
	if method == http.MethodHead {
		wantStatus(t, rec, http.StatusConflict)
		return
	}
	if status, got := support.ArtifactoryError(t, rec); rec.Code != http.StatusConflict ||
		status != http.StatusConflict || got != message {
		t.Fatalf("%s: %d %s, want 409 %q", method, rec.Code, rec.Body, message)
	}
}

// policyRefusal is SnapshotPolicyException's reason for file in key, with
// the path asked for, in key too, after it.
func policyRefusal(key, file string) string {
	return "The repository '" + key + "' rejected the resolution of an artifact '" + key + ":" +
		file + "' due to conflict in the snapshot release handling policy.; Path: '" + key + ":" +
		file + "'"
}

// A download the release and snapshot handling refuses answers 409 with
// SnapshotPolicyException's reason and the path the download names, as
// 7.161.26's DownloadServiceImpl.respondResourceNotFound answers the
// unfound resource createUnfoundRepoResource makes of the refusal (#1630).
// With maven.authentication.nonPreemptive off, its default,
// checkDownloadIsAllowed checks the policy on the file a checksum or an
// archive entry names (DownloadRequestContext.getResourcePath,
// ArtifactoryRequestBase.zipResourcePath) before getInfo looks, so those
// are refused too, and named as that file. Before, the reason came alone,
// and a checksum or an archive entry answered 404 "Could not find
// resource".
func TestAccMavenPolicyRefusalNamesThePath(t *testing.T) {
	w := newItemWorld(t, false)
	for _, c := range []repo.Config{
		{Key: "mvn-rel", Class: repo.Local, PackageType: repo.Maven, HandleSnapshots: new(false)},
		{Key: "mvn-snap", Class: repo.Local, PackageType: repo.Maven, HandleReleases: new(false)},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	const (
		snapshot = "com/acme/app/1.0-SNAPSHOT/app-1.0-SNAPSHOT.jar"
		release  = "com/acme/app/1.0/app-1.0.jar"
	)
	for _, c := range []struct{ key, path, file string }{
		{"mvn-rel", snapshot, snapshot},
		{"mvn-rel", snapshot + ".sha1", snapshot},
		{"mvn-rel", snapshot + "!/META-INF/MANIFEST.MF", snapshot},
		{"mvn-snap", release, release},
		{"mvn-snap", release + ".sha1", release},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			rec := w.do(method, "/artifactory/"+c.key+"/"+c.path, "reader", "")
			wantPolicyRefusal(t, rec, method, policyRefusal(c.key, c.file))
		}
	}
}

// A download both the release and snapshot handling and the patterns
// refuse answers the policy's 409, as 7.161.26's RealRepoBase.assertValidPath
// checks the policy before the patterns for a download (#2500); before, the
// patterns' 404 answered. A path only the patterns refuse keeps their 404,
// and a blacked-out repository's 404 comes before either.
func TestAccMavenPolicyBeforePatterns(t *testing.T) {
	w := newItemWorld(t, false)
	excludes := "com/acme/**"
	for _, c := range []repo.Config{
		{Key: "mvn-rel", Class: repo.Local, PackageType: repo.Maven, HandleSnapshots: new(false), ExcludesPattern: &excludes},
		{Key: "mvn-dark", Class: repo.Local, PackageType: repo.Maven, HandleSnapshots: new(false), ExcludesPattern: &excludes, BlackedOut: new(true)},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	const snapshot = "com/acme/app/1.0-SNAPSHOT/app-1.0-SNAPSHOT.jar"
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := w.do(method, "/artifactory/mvn-rel/"+snapshot, "reader", "")
		wantPolicyRefusal(t, rec, method, policyRefusal("mvn-rel", snapshot))
	}
	for path, reason := range map[string]string{
		"mvn-rel/com/acme/app/1.0/app-1.0.jar": "include/exclude pattern settings",
		"mvn-dark/" + snapshot:                 "is blacked out",
	} {
		rec := w.do(http.MethodGet, "/artifactory/"+path, "reader", "")
		wantStatus(t, rec, http.StatusNotFound)
		if !strings.Contains(rec.Body.String(), reason) {
			t.Errorf("%s: %s, want %q", path, rec.Body, reason)
		}
	}
}

// GET and HEAD of a version token or a -SNAPSHOT name serve the file the
// Maven format resolves, with its checksums, through a virtual repository
// too, and filtered by matrix parameters; the storage API reads the path as
// given.
func TestAccMavenDownloadsResolveVersions(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	for _, c := range []repo.Config{
		{Key: "mvn-local", Class: repo.Local, PackageType: repo.Maven},
		{Key: "mvn", Class: repo.Virtual, PackageType: repo.Maven, Repositories: []string{"mvn-local"}},
	} {
		if err := w.db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	dir := "/artifactory/mvn-local/com/acme/app/"
	for path, body := range map[string]string{
		"1.9/app-1.9.jar;tier=gold":                        "jar 1.9",
		"1.10/app-1.10.jar;tier=silver":                    "jar 1.10",
		"1.0-SNAPSHOT/app-1.0-20261017.090000-1.jar":       "build 1",
		"1.0-SNAPSHOT/app-1.0-20261017.100000-2.jar":       "build 2",
		"1.0-SNAPSHOT/app-1.0-20261017.090000-1-tests.jar": "tests 1",
	} {
		wantStatus(t, w.do("PUT", dir+path, "admin", body), http.StatusCreated)
	}
	// Maven sends the SHA-1 after the file; under client-checksums the
	// sidecar serves it, and nothing until it is sent.
	wantStatus(t, w.do("PUT", dir+"1.0-SNAPSHOT/app-1.0-20261017.100000-2.jar.sha1", "admin",
		sha1Hex("build 2")), http.StatusCreated)
	for _, tc := range []struct {
		method, path, want string
	}{
		{"GET", dir + "[RELEASE]/app-[RELEASE].jar", "jar 1.10"},
		{"GET", dir + "[RELEASE]/app-[RELEASE].jar;tier=gold", "jar 1.9"},
		{"GET", "/artifactory/mvn/com/acme/app/[RELEASE]/app-[RELEASE].jar", "jar 1.10"},
		{"GET", dir + "1.0-SNAPSHOT/app-1.0-SNAPSHOT.jar", "build 2"},
		{"GET", dir + "1.0-SNAPSHOT/app-1.0-SNAPSHOT-tests.jar", "tests 1"},
		{"GET", dir + "1.0-SNAPSHOT/app-1.0-SNAPSHOT.jar.sha1", sha1Hex("build 2")},
		{"HEAD", dir + "1.0-SNAPSHOT/app-1.0-SNAPSHOT.jar", ""},
	} {
		rec := w.do(tc.method, tc.path, "reader", "")
		wantStatus(t, rec, http.StatusOK)
		if rec.Body.String() != tc.want {
			t.Errorf("%s %s: %q, want %q", tc.method, tc.path, rec.Body, tc.want)
		}
		if tc.method == "HEAD" && rec.Header().Get("X-Checksum-Sha1") != sha1Hex("build 2") {
			t.Errorf("HEAD checksum %q", rec.Header().Get("X-Checksum-Sha1"))
		}
	}
	wantStatus(t, w.do("GET", dir+"[RELEASE]/app-[RELEASE].war", "reader", ""), http.StatusNotFound)
	wantStatus(
		t,
		w.do(
			"GET",
			"/artifactory/api/storage/mvn-local/com/acme/app/1.0-SNAPSHOT/app-1.0-SNAPSHOT.jar",
			"reader",
			"",
		),
		http.StatusNotFound,
	)
}

// A version token names the newest release though the repository's patterns
// exclude it, and the download is refused: an older release never stands in
// for it (captured on JFrog 7.184.0).
func TestAccMavenTokensRefuseExcludedReleases(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	c := *repo.Defaults(&repo.Config{Key: "mvn-local", Class: repo.Local, PackageType: repo.Maven})
	v := *repo.Defaults(&repo.Config{
		Key: "mvn", Class: repo.Virtual, PackageType: repo.Maven, Repositories: []string{"mvn-local"},
	})
	for _, created := range []repo.Config{c, v} {
		if err := w.db.Repos().Create(ctx, created); err != nil {
			t.Fatal(err)
		}
	}
	dir := "/artifactory/mvn-local/com/acme/app/"
	for path, body := range map[string]string{"1.0/app-1.0.jar": "jar 1.0", "2.0/app-2.0.jar": "jar 2.0"} {
		wantStatus(t, w.do("PUT", dir+path, "admin", body), http.StatusCreated)
	}
	// The patterns change after the deploys, which they would refuse.
	exclude := func(pattern string) {
		t.Helper()
		c.ExcludesPattern = &pattern
		if err := w.db.Repos().Update(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	exclude("com/acme/app/2.0/**")
	rec := w.do("GET", dir+"[RELEASE]/app-[RELEASE].jar", "reader", "")
	wantStatus(t, rec, http.StatusNotFound)
	if !strings.Contains(rec.Body.String(), "mvn-local:com/acme/app/2.0/app-2.0.jar") {
		t.Errorf("newest release excluded: %s", rec.Body)
	}
	for _, path := range []string{
		dir + "[RELEASE]/app-[RELEASE].jar.sha1",
		"/artifactory/mvn/com/acme/app/[RELEASE]/app-[RELEASE].jar",
	} {
		wantStatus(t, w.do("GET", path, "reader", ""), http.StatusNotFound)
	}
	exclude("com/acme/app/1.0/**")
	rec = w.do("GET", dir+"[RELEASE]/app-[RELEASE].jar", "reader", "")
	wantStatus(t, rec, http.StatusOK)
	if rec.Body.String() != "jar 2.0" {
		t.Errorf("older release excluded: %q", rec.Body)
	}
}

// The repository's patterns never refuse the Maven index, a system path in
// 6.20 (NamingUtils.isSystem, [I], #216), though its blackout does.
func TestAccMavenIndexIgnoresPatterns(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	c := *repo.Defaults(&repo.Config{Key: "mvn-local", Class: repo.Local, PackageType: repo.Maven})
	if err := w.db.Repos().Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	index := "/artifactory/mvn-local/.index/nexus-maven-repository-index.gz"
	wantStatus(t, w.do("PUT", index, "admin", "index"), http.StatusCreated)
	includes, on := "org/**", true
	c.IncludesPattern = &includes
	if err := w.db.Repos().Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, w.do("GET", index, "reader", ""), http.StatusOK)
	c.BlackedOut = &on
	if err := w.db.Repos().Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, w.do("GET", index, "reader", ""), http.StatusNotFound)
}

// Under a layout without both integration revisions a version token is part
// of the name looked up, so the download is 404 though a release exists.
func TestAccMavenLayoutWithoutIntegrationRevisions(t *testing.T) {
	w := newItemWorld(t, false)
	c := repo.Config{
		Key:           "m1-local",
		Class:         repo.Local,
		PackageType:   repo.Maven,
		RepoLayoutRef: repo.LayoutMaven1,
	}
	if err := w.db.Repos().Create(context.Background(), *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	base := "/artifactory/m1-local/acme/jars/"
	wantStatus(t, w.do("PUT", base+"app-2.0.jar", "admin", "jar 2.0"), http.StatusCreated)
	wantStatus(t, w.do("GET", base+"app-[RELEASE].jar", "reader", ""), http.StatusNotFound)
	wantStatus(t, w.do("GET", base+"app-2.0.jar", "reader", ""), http.StatusOK)
}

// An ISO-8859-1 POM is deployed and copied with the POM checks on.
func TestAccMavenLatin1POM(t *testing.T) {
	w := newItemWorld(t, false)
	for _, key := range []string{"latin-local", "latin-copy"} {
		c := repo.Config{Key: key, Class: repo.Local, PackageType: repo.Maven}
		if err := w.db.Repos().Create(context.Background(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	pom := `<?xml version="1.0" encoding="ISO-8859-1"?>` +
		"<project><groupId>com.acme</groupId><artifactId>app</artifactId><version>2.0</version>" +
		"<name>Caf\xe9</name></project>"
	path := "com/acme/app/2.0/app-2.0.pom"
	wantStatus(t, w.do("PUT", "/artifactory/latin-local/"+path, "admin", pom), http.StatusCreated)
	wantStatus(t, w.do("POST", "/artifactory/api/copy/latin-local/"+path+"?to=/latin-copy/"+path,
		"admin", ""), http.StatusOK)
}

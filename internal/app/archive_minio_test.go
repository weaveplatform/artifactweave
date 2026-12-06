package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	blobs3 "github.com/weaveplatform/artifactweave/internal/platform/blob/s3"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/session"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
)

const (
	minioLegacyPolicies = "/artifactory/api/retention/archive/policies/"
	minioLegacyHistory  = "/artifactory/api/retention/archive/executions"
	minioArchiveSearch  = "/artifactory/api/retention/search"
	minioRestore        = "/artifactory/api/retention/restore"
	minioSmartPolicies  = "/artifactory/api/archive/v2/packages/policies"
	minioSmartRuns      = minioSmartPolicies + "/runs"
	minioArchivePass    = "archive-lifecycle-admin"
	minioLifecyclePkg   = "com.example:demo"
)

func TestAccArchiveLifecycleOnMinIO(t *testing.T) {
	endpoint := containertest.MinIO(t)
	isolateAWS(t)
	t.Setenv("AWS_ACCESS_KEY_ID", endpoint.User)
	t.Setenv("AWS_SECRET_ACCESS_KEY", endpoint.Password)
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			t.Run("legacy_lifecycle", func(t *testing.T) {
				testMinIOArchiveLifecycle(newMinIOArchiveFixture(t, endpoint, backend))
			})
			t.Run("smart_retry", func(t *testing.T) {
				newMinIOArchiveFixture(t, endpoint, backend).smartArchiveWithRetry()
			})
		})
	}
}

type minioArchiveFixture struct {
	t      *testing.T
	rt     *Runtime
	server *httptest.Server
	client *awss3.Client
	cold   *blobs3.Store
	bucket string
}

func newMinIOArchiveFixture(t *testing.T, ep containertest.MinIOEndpoint, backend string) minioArchiveFixture {
	t.Helper()
	ctx := t.Context()
	client, signer, err := blobs3.NewClient(ctx, blobs3.ClientConfig{
		Endpoint: ep.URL, Region: "us-east-1", PathStyle: true, AccessKey: ep.User, SecretKey: ep.Password,
	})
	storekit.Must(t, err)
	bucket := "cold-" + backend + "-" + strings.ToLower(rand.Text())
	_, err = client.CreateBucket(ctx, &awss3.CreateBucketInput{Bucket: &bucket})
	storekit.Must(t, err)
	cold := storekit.Get[*blobs3.Store](t)(blobs3.New(client, blobs3.Options{
		Bucket: bucket, Sessions: session.NewMemory(), Presign: signer,
	}))
	cfg := testConfig(t)
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	cfg.Bootstrap.AdminPassword = minioArchivePass
	cfg.ColdBlob = config.Blob{BlobBackend: config.BlobBackend{
		Backend: "s3", S3: config.BlobS3{Bucket: bucket, Endpoint: ep.URL, Region: "us-east-1", PathStyle: true},
	}}
	rt := storekit.Get[*Runtime](t)(OpenRuntime(ctx, cfg, slog.New(slog.DiscardHandler), RuntimeOptions{}))
	t.Cleanup(func() { storekit.Must(t, rt.Close(context.Background())) })
	server := httptest.NewServer(NewRouter(RouterConfig{
		Store: rt.Store, Auth: rt.Auth, Tokens: rt.Tokens, Blobs: rt.Blobs, ColdBlobs: rt.coldBlobs,
		Access: rt.modules.access.API(), Retention: rt.modules.retention, Work: rt.Work, Logging: rt.Logging,
		FormatSettings: rt.Artifacts.FormatSettings(),
	}))
	t.Cleanup(server.Close)
	return minioArchiveFixture{t: t, rt: rt, server: server, client: client, cold: cold, bucket: bucket}
}

func (f minioArchiveFixture) call(method, route, media, body string, want int) []byte {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), 15*time.Second)
	defer cancel()
	req := storekit.Get[*http.Request](f.t)(http.NewRequestWithContext(ctx, method, f.server.URL+route, strings.NewReader(body)))
	req.SetBasicAuth("admin", minioArchivePass)
	if media != "" {
		req.Header.Set("Content-Type", media)
	}
	res := storekit.Get[*http.Response](f.t)(f.server.Client().Do(req))
	data, err := io.ReadAll(res.Body)
	storekit.Must(f.t, res.Body.Close())
	storekit.Must(f.t, err)
	if res.StatusCode != want {
		f.t.Fatalf("%s %s gave %d, want %d: %s", method, route, res.StatusCode, want, data)
	}
	return data
}

func archiveResponse[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var out T
	storekit.Must(t, json.Unmarshal(raw, &out))
	return out
}

type minioArchiveFile struct {
	name, content string
}

func minioMavenFiles(t *testing.T, version, content string) []minioArchiveFile {
	t.Helper()
	stem := "com/example/demo/" + version + "/demo-" + version
	pom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>demo</artifactId><version>` + version + `</version></project>`
	var jar bytes.Buffer
	zw := zip.NewWriter(&jar)
	entry := storekit.Get[io.Writer](t)(zw.Create("fixture.txt"))
	_, err := io.WriteString(entry, content)
	storekit.Must(t, err)
	storekit.Must(t, zw.Close())
	return []minioArchiveFile{{stem + ".pom", pom}, {stem + ".jar", jar.String()}}
}

func (f minioArchiveFixture) deploy(repo string, files []minioArchiveFile) {
	f.t.Helper()
	for _, file := range files {
		uri := "/artifactory/" + repo + "/" + file.name
		f.call(http.MethodPut, uri+";cohort=fixture", "application/octet-stream", file.content, http.StatusCreated)
	}
}

func (f minioArchiveFixture) version(repo, version string, wantFiles int) {
	f.t.Helper()
	ctx := f.t.Context()
	pkg := storekit.Get[artmodel.Package](f.t)(f.rt.Store.Packages().Find(ctx, repo, minioLifecyclePkg))
	indexed, err := f.rt.Store.Packages().Version(ctx, pkg.ID, version)
	if wantFiles == 0 {
		storekit.WantErr(f.t, err, kernel.ErrNotFound)
		return
	}
	storekit.Must(f.t, err)
	files := storekit.Get[[]int64](f.t)(f.rt.Store.Packages().Files(ctx, indexed.ID))
	storekit.Same(f.t, "indexed package file count", wantFiles, len(files))
}

func (f minioArchiveFixture) hot(repo string, file minioArchiveFile) {
	f.t.Helper()
	storekit.Same(f.t, "hot bytes", file.content, string(f.call(http.MethodGet, "/artifactory/"+repo+"/"+file.name, "", "", http.StatusOK)))
	item := storekit.Get[artmodel.Item](f.t)(f.rt.Store.Items().Get(f.t.Context(), repo, false, file.name))
	storekit.Same(f.t, "hot SHA256", blobtest.Digest([]byte(file.content)).SHA256, item.Actual.SHA256)
	props := storekit.Get[artmodel.Properties](f.t)(f.rt.Store.Items().Properties(f.t.Context(), item.ID))
	storekit.Same(f.t, "cohort property", []string{"fixture"}, props["cohort"])
	f.t.Logf("confirmed hot %s/%s sha256=%s", repo, file.name, item.Actual.SHA256)
}

func (f minioArchiveFixture) bucketContents(files ...minioArchiveFile) {
	f.t.Helper()
	ctx := f.t.Context()
	objects := storekit.Get[*awss3.ListObjectsV2Output](f.t)(f.client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{Bucket: &f.bucket}))
	want := make(map[string]string, len(files))
	for _, file := range files {
		key := f.cold.ObjectKey(blobtest.Digest([]byte(file.content)).SHA256)
		want[key] = file.content
	}
	storekit.Same(f.t, "independently listed MinIO object count", len(want), len(objects.Contents))
	f.t.Logf("MinIO lists %d cold objects", len(objects.Contents))
	for _, object := range objects.Contents {
		key := aws.ToString(object.Key)
		value, ok := want[key]
		if !ok {
			f.t.Fatalf("unexpected cold object %s", key)
		}
		body := storekit.Get[*awss3.GetObjectOutput](f.t)(f.client.GetObject(ctx, &awss3.GetObjectInput{Bucket: &f.bucket, Key: &key}))
		bytes, err := io.ReadAll(body.Body)
		storekit.Must(f.t, body.Body.Close())
		storekit.Must(f.t, err)
		storekit.Same(f.t, "independent MinIO bytes "+key, value, string(bytes))
		f.t.Logf("cold object %s (%d bytes)", key, len(bytes))
	}
}

func (f minioArchiveFixture) wait(read func() model.ArchiveExecution) model.ArchiveExecution {
	f.t.Helper()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(45 * time.Second)
	defer timeout.Stop()
	for {
		run := read()
		if run.ID > 0 && !run.State.Active() {
			f.t.Logf("%s execution %d policy=%s: %s (%d completed, %d failed)", run.Kind, run.ID, run.PolicyKey, run.State, run.Completed, run.Failed)
			return run
		}
		select {
		case <-f.t.Context().Done():
			f.t.Fatal(f.t.Context().Err())
		case <-timeout.C:
			f.t.Fatalf("archive execution did not settle: %+v", run)
		case <-tick.C:
		}
	}
}

func (f minioArchiveFixture) legacyArchive(key, criteria string, months int, previewCount int64) model.ArchiveExecution {
	f.t.Helper()
	policy := minioLegacyPolicies + key
	body := fmt.Sprintf(`{"key":%q,"cronExp":"0 0 0 1 1 ? 2099","enabled":true,"skipTrashcan":true,"expirationTimeInMonths":%d,%s}`, key, months, criteria)
	f.call(http.MethodPost, policy, "application/json", body, http.StatusCreated)
	preview := archiveResponse[artgen.ArchivePreview](f.t, f.call(http.MethodPost, policy+"/preview", "", "", http.StatusOK))
	storekit.Same(f.t, "saved policy preview", &previewCount, preview.Count)
	f.call(http.MethodPost, policy+"/trigger", "", "", http.StatusAccepted)
	ctx := f.t.Context()
	run := f.wait(func() model.ArchiveExecution {
		rows, _, err := f.rt.Store.Archive().Executions(ctx, port.ExecutionFilter{PolicyKey: key, Kind: model.ExecutionArchive}, kernel.Page{})
		storekit.Must(f.t, err)
		storekit.Same(f.t, "one legacy execution", 1, len(rows))
		return rows[0]
	})
	storekit.Same(f.t, "legacy completion", model.ExecutionComplete, run.State)
	f.call(http.MethodPost, policy+"/stop", "", "", http.StatusAccepted)
	history := archiveResponse[[]artgen.ArchiveExecutionStatus](f.t, f.call(http.MethodGet, minioLegacyHistory, "", "", http.StatusOK))
	for _, row := range history {
		if row.PolicyKey != nil && *row.PolicyKey == key {
			storekit.Same(f.t, "legacy history status", new(artgen.ArchiveExecutionStatusStateCOMPLETE), row.State)
			storekit.Same(f.t, "legacy history completed count", &run.Completed, row.CompletedNumberOfArtifacts)
			return run
		}
	}
	f.t.Fatalf("legacy execution %d missing from public history", run.ID)
	return model.ArchiveExecution{}
}

func (f minioArchiveFixture) archivePaths(repository string) []string {
	f.t.Helper()
	query := fmt.Sprintf(`items.find({"repo":%q,"@cohort":"fixture"}).include("repo","path","name")`, repository)
	type itemPage struct {
		Results []struct{ Repo, Path, Name string } `json:"results"`
	}
	rows := archiveResponse[itemPage](f.t, f.call(http.MethodPost, minioArchiveSearch, "text/plain", query, http.StatusOK))
	paths := make([]string, 0, len(rows.Results))
	for _, row := range rows.Results {
		paths = append(paths, path.Join(row.Repo, row.Path, row.Name))
	}
	return paths
}

func (f minioArchiveFixture) restore(source string) {
	f.t.Helper()
	body := fmt.Sprintf(`{"restoreType":"PACKAGE_RESTORE","restoreToOriginal":true,"addNamespace":false,"itemsToRestore":[%q]}`, source)
	accepted := archiveResponse[artgen.ColdStorageRestoreAccepted](f.t, f.call(http.MethodPost, minioRestore, "application/json", body, http.StatusAccepted))
	if accepted.RestoreOperationId == nil {
		f.t.Fatal("restore acceptance omitted the execution ID")
	}
	id := storekit.Get[int64](f.t)(strconv.ParseInt(*accepted.RestoreOperationId, 10, 64))
	run := f.wait(func() model.ArchiveExecution {
		return storekit.Get[model.ArchiveExecution](f.t)(f.rt.Store.Archive().Execution(f.t.Context(), id))
	})
	storekit.Same(f.t, "package restore completed", model.ExecutionComplete, run.State)
	storekit.Same(f.t, "both package files restored", int64(2), run.Completed)
	history := archiveResponse[[]artgen.ColdStorageRestoreExecutionStatus](f.t, f.call(http.MethodGet, minioRestore+"/executions", "", "", http.StatusOK))
	storekit.Same(f.t, "one public restore", 1, len(history))
	storekit.Same(f.t, "restore history ID", accepted.RestoreOperationId, history[0].RestoreOperationId)
	storekit.Same(f.t, "restore history state", new(artgen.ColdStorageRestoreExecutionStatusStateCOMPLETE), history[0].State)
}

func testMinIOArchiveLifecycle(f minioArchiveFixture) {
	t := f.t
	f.bucketContents()
	f.createMavenRepo("legacy-maven")
	f.createMavenRepo("retained-maven")

	archived := minioMavenFiles(t, "1.0", "JAR bytes shared across two archived items")
	ineligible := minioMavenFiles(t, "2.0", "current version stays hot")
	shared := archived[1]
	f.deploy("legacy-maven", archived)
	f.deploy("legacy-maven", ineligible)
	f.deploy("retained-maven", []minioArchiveFile{shared})
	f.version("legacy-maven", "1.0", 2)
	f.version("legacy-maven", "2.0", 2)
	for _, file := range archived {
		f.hot("legacy-maven", file)
	}

	first := f.legacyArchive("expiring", `"packageRetention":true,"packageSearchCriteriaForm":{"packageType":"maven","packageRepos":["legacy-maven"],"version":"1.0"}`, 1, 2)
	f.version("legacy-maven", "1.0", 0)
	f.version("legacy-maven", "2.0", 2)
	for _, file := range archived {
		f.call(http.MethodGet, "/artifactory/legacy-maven/"+file.name, "", "", http.StatusNotFound)
	}
	for _, file := range ineligible {
		f.hot("legacy-maven", file)
	}
	f.bucketContents(archived...)

	second := f.legacyArchive("shared-survivor", `"aqlQuery":"items.find({\"repo\":\"retained-maven\",\"name\":{\"$match\":\"*.jar\"}})"`, 2, 1)
	f.bucketContents(archived...)
	found := f.archivePaths("legacy-maven")
	ns := storekit.Get[string](t)(f.rt.Store.Instance().NamespaceID(t.Context()))
	slices.Sort(found)
	storekit.Same(t, "item AQL found both namespaced archive paths", []string{
		path.Join(ns, "legacy-maven", archived[1].name), path.Join(ns, "legacy-maven", archived[0].name),
	}, found)
	f.restore(found[0])
	f.version("legacy-maven", "1.0", 2)
	for _, file := range archived {
		f.hot("legacy-maven", file)
	}
	f.bucketContents(archived...)

	f.purgeLegacyArchive(first.ID, second.ID, shared)
	for _, file := range append(archived, ineligible...) {
		f.hot("legacy-maven", file)
	}
	f.version("legacy-maven", "1.0", 2)
	f.version("legacy-maven", "2.0", 2)
}

func (f minioArchiveFixture) createMavenRepo(repo string) {
	f.t.Helper()
	f.call(http.MethodPut, "/artifactory/api/repositories/"+repo, "application/json",
		`{"rclass":"local","packageType":"maven","repoLayoutRef":"maven-2-default"}`, http.StatusOK)
}

func (f minioArchiveFixture) smartArchiveWithRetry() {
	f.t.Helper()
	f.createMavenRepo("smart-maven")
	const key = "smart-retry"
	policy := minioSmartPolicies + "/" + key
	smart := minioMavenFiles(f.t, "1.0", "distinct smart archive bytes")
	control := minioMavenFiles(f.t, "2.0", "smart keep-last version")
	f.deploy("smart-maven", smart)
	f.deploy("smart-maven", control)
	body := `{"key":"smart-retry","skipTrashcan":true,"searchCriteria":{"packageTypes":["maven"],"repos":["smart-maven"],"includedPackages":["**"],"keepLastNVersions":1}}`
	f.call(http.MethodPost, policy, "application/json", body, http.StatusCreated)
	f.call(http.MethodPost, policy+"/enablement", "application/json", `{"enabled":true}`, http.StatusOK)
	dry := f.smartArchiveRun(key, "?dryRun=true", model.ExecutionComplete, "dry_run", "")
	storekit.Same(f.t, "dry-run flag", true, dry.DryRun)
	f.version("smart-maven", "1.0", 2)
	storekit.Same(f.t, "dry run published no archive metadata", 0, len(f.archivePaths("smart-maven")))
	f.bucketContents()

	// Remove just the hot object after publishing its item metadata. The
	// first real run must report the unavailable source and keep the version.
	ctx := f.t.Context()
	missing := blobtest.Digest([]byte(smart[0].content)).SHA256
	storekit.Must(f.t, f.rt.Blobs.Delete(ctx, missing))
	failed := f.smartArchiveRun(key, "", model.ExecutionCompleteWithErrors, "failed", "blob_unavailable")
	storekit.Same(f.t, "both files of the failed version counted", int64(len(smart)), failed.Failed)
	f.version("smart-maven", "1.0", 2)
	storekit.Same(f.t, "failed version published no archive metadata", 0, len(f.archivePaths("smart-maven")))
	blobtest.Put(ctx, f.t, f.rt.Blobs, []byte(smart[0].content))
	retry := f.smartArchiveRun(key, "", model.ExecutionComplete, "archived", "")
	storekit.Same(f.t, "both smart files archived on retry", int64(len(smart)), retry.Completed)
	if retry.ID == failed.ID {
		f.t.Fatalf("retry reused failed execution %d", failed.ID)
	}
	f.call(http.MethodPut, minioSmartRuns+"/"+strconv.FormatInt(retry.ID, 10), "application/json", `{"action":"stop"}`, http.StatusAccepted)
	f.version("smart-maven", "1.0", 0)
	f.version("smart-maven", "2.0", 2)
	for _, file := range control {
		f.hot("smart-maven", file)
	}
	f.bucketContents(smart...)
}

func (f minioArchiveFixture) smartArchiveRun(key, query string, state model.ExecutionState, outcome, reason string) model.ArchiveExecution {
	f.t.Helper()
	t := f.t
	trigger := archiveResponse[artgen.ArchiveRunTriggered](t, f.call(http.MethodPut, minioSmartPolicies+"/"+key+"/run"+query, "", "", http.StatusOK))
	if trigger.TriggerId == nil || *trigger.TriggerId <= 0 {
		t.Fatalf("smart archive returned no execution ID: %+v", trigger)
	}
	id := int64(*trigger.TriggerId)
	idParam := strconv.FormatInt(id, 10)
	run := f.wait(func() model.ArchiveExecution {
		return storekit.Get[model.ArchiveExecution](t)(f.rt.Store.Archive().Execution(t.Context(), id))
	})
	storekit.Same(t, "smart terminal result", state, run.State)
	summary := archiveResponse[artgen.ArchiveRunSummaryReport](t, f.call(http.MethodGet, minioSmartRuns+"/summaryReports?triggerId="+idParam, "", "", http.StatusOK))
	if summary.PolicySummary == nil || summary.ProcessedItemsSummary == nil {
		t.Fatalf("smart report omitted run or counters: %+v", summary)
	}
	storekit.Same(t, "smart summary identity", trigger.TriggerId, summary.PolicySummary.RunId)
	storekit.Same(t, "smart summary state", new(string(state)), summary.PolicySummary.Status)
	storekit.Same(t, "smart summary number of selected versions", new(1), summary.ProcessedItemsSummary.TotalItems)
	report := f.call(http.MethodGet, minioSmartRuns+"/downloadReport?"+url.Values{"policyKey": {key}, "runId": {idParam}}.Encode(), "", "", http.StatusOK)
	rows := storekit.Get[[][]string](t)(csv.NewReader(strings.NewReader(string(report))).ReadAll())
	storekit.Same(t, "smart report for the admitted version", [][]string{
		{"repository", "packageType", "packageName", "version", "outcome", "reason"},
		{"smart-maven", "maven", minioLifecyclePkg, "1.0", outcome, reason},
	}, rows)
	t.Logf("smart execution %d report: %s", id, report)
	return run
}

func (f minioArchiveFixture) purgeLegacyArchive(firstID, secondID int64, shared minioArchiveFile) {
	f.t.Helper()
	t := f.t
	ctx := t.Context()
	records := func(id int64) []artmodel.ArchivedItem {
		t.Helper()
		rows, _, err := f.rt.Store.ArchivedItems().Items(ctx, artport.ArchivedFilter{ExecutionID: id}, kernel.Page{})
		storekit.Must(t, err)
		return rows
	}
	first, second := records(firstID), records(secondID)
	storekit.Same(t, "first legacy archive has two records", 2, len(first))
	storekit.Same(t, "second legacy archive has one shared record", 1, len(second))
	if first[0].ExpiresAt.IsZero() || !first[0].ExpiresAt.Before(second[0].ExpiresAt) {
		t.Fatalf("expected distinct policy expiry times: %v / %v", first[0].ExpiresAt, second[0].ExpiresAt)
	}
	clock := first[0].ExpiresAt.Add(time.Second)
	now := func() time.Time { return clock }
	purge := archive.Purger{Store: f.rt.Store, Now: now, Expiry: &gc.Cold{Store: f.rt.Store, Blobs: f.rt.coldBlobs, Now: now}}
	storekit.Must(t, purge.Run(ctx))
	storekit.Same(t, "first archive expired", 0, len(records(firstID)))
	storekit.Same(t, "retained reference remains", 1, len(records(secondID)))
	storekit.Same(t, "expired records absent from item AQL", 0, len(f.archivePaths("legacy-maven")))
	f.bucketContents(shared)
	clock = second[0].ExpiresAt.Add(time.Second)
	storekit.Must(t, purge.Run(ctx))
	storekit.Same(t, "last legacy reference expired", 0, len(records(secondID)))
	f.bucketContents()
	executions, _, err := f.rt.Store.Archive().Executions(ctx, port.ExecutionFilter{Kind: model.ExecutionPurge}, kernel.Page{})
	storekit.Must(t, err)
	storekit.Same(t, "durable purge runs", 2, len(executions))
	for _, e := range executions {
		storekit.Same(t, "purge execution completion", model.ExecutionComplete, e.State)
		t.Logf("purge execution %d: removed %d archived references", e.ID, e.Completed)
	}
}

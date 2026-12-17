package app

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	artifactshttp "github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/usage"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/mirror"
)

func domainRepositories(t *testing.T, art *openapi3.T) {
	world := newItemWorld(t, false)
	const prefix = "application/vnd.org.jfrog.artifactory.repositories."
	const fakeSecret = "fixture-upstream-secret"
	repoInput := []repo.Config{
		{Key: "contract-local", Class: repo.Local, PackageType: repo.Maven, Description: "Local projection", MaxUniqueSnapshots: new(7)},
		{
			Key: "contract-remote", Class: repo.Remote, PackageType: repo.Generic, Description: "Remote projection", Notes: "Administrator note",
			RepoLayoutRef: "maven-2-default", IncludesPattern: new("pkg/**"), ExcludesPattern: new("**/*.tmp"),
			URL: "https://up.example", Username: "fixture", Password: fakeSecret, ShareConfiguration: new(true),
			DownloadRedirect: repo.Flex(true), CustomHTTPHeaders: []repo.CustomHTTPHeader{
				{Name: "X-Public-Fixture", Value: "visible"},
				{Name: "X-Secret-Fixture", Value: fakeSecret, Sensitive: true},
			},
		},
		{
			Key: "contract-virtual", Class: repo.Virtual, PackageType: repo.Generic, Description: "Virtual projection",
			Repositories: []string{"libs-local"}, DefaultDeploymentRepo: "libs-local",
		},
		{Key: "contract-federated", Class: repo.Federated, PackageType: repo.Maven, Description: "Federated projection", MaxUniqueSnapshots: new(9)},
	}
	for _, c := range repoInput {
		if err := world.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, key, want string
	}{
		{
			"LocalRepositoryConfiguration", "contract-local",
			`{"key":"contract-local","rclass":"local","packageType":"maven","description":"Local projection","maxUniqueSnapshots":7}`,
		},
		{
			"VirtualRepositoryConfiguration", "contract-virtual",
			`{"key":"contract-virtual","rclass":"virtual","packageType":"generic","description":"Virtual projection","repositories":["libs-local"],"defaultDeploymentRepo":"libs-local"}`,
		},
		{
			"FederatedRepositoryConfiguration", "contract-federated",
			`{"key":"contract-federated","rclass":"federated","packageType":"maven","description":"Federated projection","maxUniqueSnapshots":9}`,
		},
	} {
		t.Run("Full_"+tc.name, func(t *testing.T) {
			read := domainRead{art, "/api/repositories/{repoKey}", prefix + tc.name + "+json"}
			got := read.json(t, world.h, "/artifactory/api/repositories/"+tc.key, "admin")
			assertDomainFields(t, got, tc.want)
			assertDomainOmissions(t, got, "password")
		})
	}
	const maskedHeaders = `[{"name":"X-Public-Fixture","value":"visible","sensitive":false},{"name":"X-Secret-Fixture","value":"","sensitive":true}]`
	t.Run("RemoteRepositoryReadConfiguration", func(t *testing.T) {
		domainRemoteRepositoryReads(t, art, world, prefix+"RemoteRepositoryConfiguration+json", maskedHeaders)
	})
	t.Run("Descriptor_SharedRemoteRepositoryConfiguration", func(t *testing.T) {
		read := domainRead{art, "/api/repositories/{remoteRepoName}/configuration", prefix + "SharedRemoteRepositoryConfiguration+json"}
		got := read.json(t, world.h, "/artifactory/api/repositories/contract-remote/configuration", "admin")
		assertDomainFields(
			t,
			got,
			`{"@class":"org.artifactory.descriptor.repo.HttpRepoDescriptor","key":"contract-remote","type":"Generic","description":"Remote projection","url":"https://up.example","shareConfiguration":true,"downloadRedirect":{"enabled":true},"customHttpHeader":`+maskedHeaders+`}`,
		)
		assertDomainOmissions(t, got, "password", "username", "proxy", "localAddress", "propertySets")
	})
	t.Run("FlexBool_RemoteRepositoryConfiguration", func(t *testing.T) {
		var config repo.Config
		if err := json.Unmarshal(
			[]byte(`{"key":"boolean-contract","rclass":"remote","url":"https://up.example","downloadRedirect":"true","priorityResolution":"false"}`),
			&config,
		); err != nil {
			t.Fatal(err)
		}
		got := domainJSONBody(t, config)
		assertDomainFields(t, got, `{"downloadRedirect":true,"priorityResolution":false}`)
		schema := art.Components.Schemas["RemoteRepositoryConfiguration"].Value
		assertDomainSchema(t, schema, got)
		sameDomainValue(t, config, reparseDomainWire(t, config))
	})
}

func domainRemoteRepositoryReads(t *testing.T, art *openapi3.T, world *itemWorld, vendor, maskedHeaders string) {
	const common = `{"key":"contract-remote","rclass":"remote","packageType":"generic","description":"Remote projection","repoLayoutRef":"maven-2-default","includesPattern":"pkg/**","excludesPattern":"**/*.tmp"}`
	public := decodeObject(t, common)
	public["notes"] = ""
	admin := `{"url":"https://up.example","notes":"Administrator note","shareConfiguration":true,"downloadRedirect":true,"customHttpHeaders":` + maskedHeaders + `}`
	for _, version := range []struct{ name, path string }{{"v1", "/api/repositories/"}, {"v2", "/api/v2/repositories/"}} {
		for _, media := range []struct{ name, value string }{{"json", domainJSON}, {"vendor", vendor}} {
			read := domainRead{art, version.path + "{repoKey}", media.value}
			url := "/artifactory" + version.path + "contract-remote"
			t.Run(version.name+"/"+media.name+"/admin", func(t *testing.T) {
				got := read.json(t, world.h, url, "admin")
				assertDomainFields(t, got, common)
				assertDomainFields(t, got, admin)
				assertDomainOmissions(t, got, "password")
				if version.name == "v1" {
					assertDomainFields(t, got, `{"username":"fixture"}`)
				} else {
					assertDomainOmissions(t, got, "handleReleases", "dockerApiVersion")
				}
				// A project-scoped remote answers url "" with the key it reads,
				// and matches only its own branch of the oneOf (#487); an
				// ordinary remote's empty url matches none.
				scoped := maps.Clone(got)
				scoped["url"], scoped["projectScopedReadUpstream"], scoped["upstreamRepoKey"] = "", true, "shared"
				if err := read.schema(t).VisitJSON(scoped, openapi3.VisitAsResponse()); err != nil {
					t.Errorf("project-scoped administrator response: %v", err)
				}
				got["url"] = ""
				if err := read.schema(t).VisitJSON(got, openapi3.VisitAsResponse()); err == nil {
					t.Error("an ordinary remote's administrator response must not have an empty upstream URL")
				}
				delete(got, "url")
				if err := read.schema(t).VisitJSON(got, openapi3.VisitAsResponse()); err == nil {
					t.Error("the administrator response must require the upstream URL")
				}
			})
			t.Run(version.name+"/"+media.name+"/reader", func(t *testing.T) {
				got := read.json(t, world.h, url, "reader")
				sameDomainValue(t, public, got)
			})
		}
	}
}

func domainStorage(t *testing.T, art *openapi3.T) {
	const storagePath = "/api/storage/{repoKey}/{itemPath}"
	const media = "application/vnd.org.jfrog.artifactory.storage."
	const cachePath = "/artifactory/api/storage/up-cache/pkg/sample.txt"
	const stamp = "2026-01-02T03:04:05.456Z"
	const lastDownload = "1767323045456"
	const sha1 = "1111111111111111111111111111111111111111"
	const sha256 = "2222222222222222222222222222222222222222222222222222222222222222"
	const md5 = "33333333333333333333333333333333"
	storedAt, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	world := newItemWorld(t, false, func(cfg *RouterConfig) {
		cfg.BlobLocation = usage.Location{Type: "file-system", Directory: "/fixture/blobs", Root: root}
	})
	world.put("/artifactory/libs-local/summary.txt", strings.Repeat("x", 2048))
	cache := artmodel.Item{
		RepoKey: "up", Cached: true, Folder: true, Path: ".", Name: "pkg",
		Created: storedAt, Modified: storedAt, Updated: storedAt, CreatedBy: "admin", ModifiedBy: "admin",
	}
	if _, err := world.db.Items().Put(t.Context(), cache); err != nil {
		t.Fatal(err)
	}
	cache.Folder, cache.Path, cache.Name, cache.Size = false, "pkg", "sample.txt", 2048
	cache.Actual = kernel.Checksums{SHA1: sha1, SHA256: sha256, MD5: md5}
	cache.Original = cache.Actual
	cache.RemoteURL, cache.MimeType = "https://up.example/pkg/sample.txt", "text/plain"
	item, err := world.db.Items().Put(t.Context(), cache)
	if err != nil {
		t.Fatal(err)
	}
	if err := world.db.Items().PutStats(t.Context(), item.ID, artmodel.ItemStats{
		DownloadCount: 3, LastDownloaded: storedAt, LastDownloadedBy: "admin",
		RemoteDownloadCount: 4, RemoteLastDownloaded: storedAt, RemoteLastDownloadedBy: "reader",
	}); err != nil {
		t.Fatal(err)
	}
	if err := world.db.Items().SetProperties(t.Context(), item.ID, artmodel.Properties{"fixture": {"populated"}}, storedAt); err != nil {
		t.Fatal(err)
	}

	t.Run("infoBody_FileInfo", func(t *testing.T) {
		read := domainRead{art, storagePath, media + "FileInfo+json"}
		got := read.json(t, world.h, cachePath, "admin")
		sums := `{"sha1":"` + sha1 + `","sha256":"` + sha256 + `","md5":"` + md5 + `"}`
		sameDomainValue(
			t,
			decodeObject(
				t,
				`{"uri":"https://reg.example`+cachePath+`","repo":"up-cache","path":"/pkg/sample.txt","created":"`+stamp+`","lastModified":"`+stamp+`","lastUpdated":"`+stamp+`","createdBy":"admin","modifiedBy":"admin","downloadUri":"https://reg.example/artifactory/up-cache/pkg/sample.txt","size":"2048","mimeType":"text/plain","checksums":`+sums+`,"originalChecksums":`+sums+`,"remoteUrl":"https://up.example/pkg/sample.txt"}`,
			),
			got,
		)
	})
	t.Run("folderInfo_FolderInfo", func(t *testing.T) {
		read := domainRead{art, storagePath, media + "FolderInfo+json"}
		got := read.json(t, world.h, "/artifactory/api/storage/up-cache/pkg", "admin")
		sameDomainValue(
			t,
			decodeObject(
				t,
				`{"uri":"https://reg.example/artifactory/api/storage/up-cache/pkg","repo":"up-cache","path":"/pkg","created":"`+stamp+`","lastModified":"`+stamp+`","lastUpdated":"`+stamp+`","createdBy":"admin","modifiedBy":"admin","children":[{"uri":"/sample.txt","folder":false}]}`,
			),
			got,
		)
	})
	t.Run("listEntry_FileList", func(t *testing.T) {
		read := domainRead{art, storagePath, media + "FileList+json"}
		got := read.json(t, world.h, "/artifactory/api/storage/up-cache/pkg?list&mdTimestamps=1", "admin")
		assertDomainFields(
			t,
			got,
			`{"uri":"https://reg.example/artifactory/api/storage/up-cache/pkg","files":[{"uri":"/sample.txt","folder":false,"size":2048,"sha1":"`+sha1+`","sha2":"`+sha256+`","lastModified":"`+stamp+`","mdTimestamps":{"properties":"`+stamp+`"}}]}`,
		)
		if _, ok := got["created"].(string); !ok {
			t.Errorf("list created timestamp absent: %v", got)
		}
	})
	t.Run("statsBody_FileStatistics", func(t *testing.T) {
		read := domainRead{art, storagePath, media + "StatsInfo+json"}
		got := read.json(t, world.h, cachePath+"?stats", "admin")
		sameDomainValue(
			t,
			decodeObject(
				t,
				`{"uri":"https://reg.example/artifactory/up-cache/pkg/sample.txt","downloadCount":3,"lastDownloaded":`+lastDownload+`,"lastDownloadedBy":"admin","remoteDownloadCount":4,"remoteLastDownloaded":`+lastDownload+`,"remoteLastDownloadedBy":"reader"}`,
			),
			got,
		)
	})
	t.Run("dateEntry_SearchDates", func(t *testing.T) {
		read := domainRead{art, "/api/search/dates", "application/vnd.org.jfrog.artifactory.search.ArtifactResult+json"}
		from := strconv.FormatInt(storedAt.Add(-time.Hour).UnixMilli(), 10)
		to := strconv.FormatInt(storedAt.Add(time.Hour).UnixMilli(), 10)
		got := read.json(t, world.h, "/artifactory/api/search/dates?dateFields=created,lastModified,lastDownloaded&from="+from+"&to="+to+"&repos=up-cache", "admin")
		sameDomainValue(
			t,
			decodeObject(
				t,
				`{"results":[{"uri":"https://reg.example/artifactory/api/storage/up-cache/pkg/sample.txt","created":"`+stamp+`","lastModified":"`+stamp+`","lastDownloaded":"`+stamp+`"}]}`,
			),
			got,
		)
	})
	t.Run("storageSummary_StorageSummaryInfo", func(t *testing.T) {
		read := domainRead{art, "/api/storageinfo", domainJSON}
		got := read.json(t, world.h, "/artifactory/api/storageinfo", "admin")
		assertDomainFields(
			t,
			got,
			`{"binariesSummary":{"binariesCount":"1","binariesSize":"2.00 KB","artifactsCount":"2","artifactsSize":"4.00 KB","itemsCount":"3","optimization":"50%"}}`,
		)
		fs, _ := got["fileStoreSummary"].(map[string]any)
		assertDomainFields(t, fs, `{"storageDirectory":"/fixture/blobs","storageType":"file-system"}`)
		for _, field := range []string{"freeSpace", "usedSpace", "totalSpace"} {
			if value, ok := fs[field].(string); !ok || value == "" {
				t.Errorf("missing populated %s: %v", field, fs)
			}
		}
		rows, _ := got["repositoriesSummaryList"].([]any)
		for _, want := range []string{
			`{"repoKey":"up-cache","repoType":"CACHE","packageType":"Generic","projectKey":"default","filesCount":1,"foldersCount":1,"itemsCount":2,"usedSpace":"2.00 KB","usedSpaceInBytes":2048,"percentage":"50%"}`,
			`{"repoKey":"TOTAL","repoType":"NA","filesCount":2,"foldersCount":1,"itemsCount":3,"usedSpace":"4.00 KB","usedSpaceInBytes":4096}`,
		} {
			fields := decodeObject(t, want)
			var row map[string]any
			for _, raw := range rows {
				value := raw.(map[string]any)
				if value["repoKey"] == fields["repoKey"] {
					row = value
					break
				}
			}
			if row == nil {
				t.Errorf("missing repository summary for %s", fields["repoKey"])
			} else {
				sameDomainValue(t, fields, row)
			}
		}
	})
	t.Run("mirrorSummaries_StorageSummaryInfo", func(t *testing.T) {
		world := newItemWorld(t, false, func(cfg *RouterConfig) { cfg.Mirrors = domainMirror{} })
		read := domainRead{art, "/api/storageinfo", domainJSON}
		got := read.json(t, world.h, "/artifactory/api/storageinfo", "admin")
		const replicas = `{"present":{"count":1,"bytes":2048,"size":"2.00 KB"},"pending":{"count":0,"bytes":0,"size":"0 bytes"},"deleting":{"count":0,"bytes":0,"size":"0 bytes"},"failed":{"count":0,"bytes":0,"size":"0 bytes"}}`
		assertDomainFields(
			t,
			got,
			`{"blobMirrors":[{"tier":"blob","zone":"zone-a","redundancy":2,"writeQuorum":1,"underReplicatedBlobs":1,"members":[{"name":"live","zone":"zone-b","backend":"fs","writeEnabled":true,"available":true,"averageLatencyMs":2,"replicas":`+replicas+`,"soleCopies":1}],"removedMembers":[{"name":"older","replicas":`+replicas+`,"soleCopies":1}]}]}`,
		)
	})
}

type domainMirror struct{}

func (domainMirror) Optimize() {}

func (domainMirror) Status(context.Context) ([]artifactshttp.MirrorStatus, error) {
	replicas := []mirror.ReplicaCount{{State: mirror.ReplicaPresent, Count: 1, Bytes: 2048}}
	return []artifactshttp.MirrorStatus{{
		Tier: "blob",
		Status: mirror.Status{
			Zone: "zone-a", Redundancy: 2, WriteQuorum: 1, UnderReplicated: 1,
			Members: []mirror.MemberStatus{{
				Name: "live", Zone: "zone-b", Kind: "fs", WriteEnabled: true, Available: true,
				Latency: 2 * time.Millisecond, Replicas: replicas, SoleCopies: 1,
			}},
			Removed: []mirror.RemovedMember{{Name: "older", Replicas: replicas, SoleCopies: 1}},
		},
	}}, nil
}

func assertDomainFields(t *testing.T, got map[string]any, expected string) {
	t.Helper()
	for key, value := range decodeObject(t, expected) {
		if actual, ok := got[key]; !ok {
			t.Errorf("expected populated field %q", key)
		} else {
			sameDomainValue(t, value, actual)
		}
	}
}

func assertDomainOmissions(t *testing.T, got map[string]any, names ...string) {
	t.Helper()
	for _, key := range names {
		if _, ok := got[key]; ok {
			t.Errorf("unexpected %q", key)
		}
	}
}

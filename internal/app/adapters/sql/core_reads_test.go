package sql_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/smart"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/search"
	"github.com/weaveplatform/artifactweave/internal/configuration/core/quota"
	"github.com/weaveplatform/artifactweave/internal/configuration/core/system"
	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/cleanup"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	fedmodel "github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	fedport "github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/federation/core/replication"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/mail"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	relmodel "github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/retention"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	retmodel "github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// A read's call and the change to what it returns (sqltest.Read.Prepare).
type (
	readFunc   = func(context.Context) (any, error)
	changeFunc = func(context.Context) error
)

func openComposite(base *dialect.Store) *appsql.Store {
	return appsql.New(base.DB(), base.Dialect(), nil)
}

const (
	selfID = "instance-self"
	peerID = "instance-peer"
)

var errStop = errors.New("the test stops here")

// TestAccCoreReadsBesideTheWriter: what the modules' services read outside a
// caller's transaction needs no writer and is one state (issue 2913). Access's
// own services have the same test in internal/access/adapters/sql. A revision
// that each write draws anew is left out of what a read returns here, because
// RunReads compares a change rolled back with the same change committed.
func TestAccCoreReadsBesideTheWriter(t *testing.T) {
	var reads []sqltest.Read[*appsql.Store]
	reads = append(reads, packageReads()...)
	reads = append(reads, federationReads()...)
	reads = append(reads, otherReads()...)
	sqltest.RunReads(t, appsql.Modules(), openComposite, reads)
}

// indexed is version 1.0.0 of package widget in repository libs, with one file.
type indexed struct {
	s       *appsql.Store
	pkg     artmodel.Package
	version artmodel.PackageVersion
	file    artmodel.Item
	ref     artifactsapi.IndexVersion
}

func newIndexed(t *testing.T, s *appsql.Store, class repo.Class) indexed {
	t.Helper()
	ctx := t.Context()
	cfg := &repo.Config{Key: "libs", Class: class, PackageType: repo.NPM}
	if class == repo.Federated {
		cfg.Members = []repo.Member{{URL: repo.SelfMemberURL("libs"), Enabled: repo.Flex(true)}}
	}
	storekit.Must(t, s.Repos().Create(ctx, *repo.Defaults(cfg)))
	x := indexed{s: s}
	x.pkg = storekit.Get[artmodel.Package](t)(s.Packages().Ensure(ctx, artmodel.Package{RepoKey: "libs", Type: repo.NPM, Name: "widget"}))
	x.version = storekit.Get[artmodel.PackageVersion](t)(s.Packages().PutVersion(ctx, artmodel.PackageVersion{
		PackageID: x.pkg.ID, Version: "1.0.0", Created: storekit.At(1),
	}))
	x.file = storekit.Get[artmodel.Item](t)(x.addFile(ctx, "1.0.0.tgz"))
	pages, ok := s.Repos().(artport.RepositoryIndexPages)
	if !ok {
		t.Fatal("the store reads no repository index")
	}
	x.ref = artifactsapi.IndexVersion{ID: x.version.ID, Version: "1.0.0", Package: artifactsapi.IndexPackage{
		ID: x.pkg.ID, Name: "widget", Repository: storekit.Get[artifactsapi.IndexRepository](t)(pages.IndexRepository(ctx, "libs")),
	}}
	return x
}

// addFile stores a file of the version.
func (x indexed) addFile(ctx context.Context, name string) (artmodel.Item, error) {
	it, err := x.s.Items().Put(ctx, artmodel.Item{
		RepoKey: "libs", Path: "widget", Name: name, Depth: 2, Size: 1,
		Created: storekit.At(1), Modified: storekit.At(1), Updated: storekit.At(1),
		Actual: kernel.Checksums{SHA256: "fixture-content"},
	})
	if err != nil {
		return artmodel.Item{}, err
	}
	return it, x.s.Packages().LinkFile(ctx, artmodel.VersionFile{VersionID: x.version.ID, ItemID: it.ID})
}

// addVersion stores version 2.0.0 with the file of 1.0.0.
func (x indexed) addVersion(ctx context.Context) error {
	v, err := x.s.Packages().PutVersion(ctx, artmodel.PackageVersion{PackageID: x.pkg.ID, Version: "2.0.0", Created: storekit.At(2)})
	if err != nil {
		return err
	}
	return x.s.Packages().LinkFile(ctx, artmodel.VersionFile{VersionID: v.ID, ItemID: x.file.ID})
}

// each maps what a read listed to the part a test compares.
func each[V any](in []V, err error, part func(V) any) (any, error) {
	out := make([]any, 0, len(in))
	for _, v := range in {
		out = append(out, part(v))
	}
	return out, err
}

// packageReads are the reads of the package index, which cleanup, archiving
// and federation select by.
func packageReads() []sqltest.Read[*appsql.Store] {
	version := func(v artifactsapi.IndexVersion) any { return v.Version }
	index := func(name string, call func(context.Context, artifactsapi.PackageIndex, indexed) (any, error), change func(context.Context, indexed) error) sqltest.Read[*appsql.Store] {
		return sqltest.Read[*appsql.Store]{Name: "index " + name, Prepare: func(t *testing.T, s *appsql.Store) (readFunc, changeFunc) {
			x := newIndexed(t, s, repo.Local)
			reader := pkgindex.NewReader(s, nil)
			return func(ctx context.Context) (any, error) { return call(ctx, reader, x) },
				func(ctx context.Context) error { return change(ctx, x) }
		}}
	}
	download := func(ctx context.Context, x indexed) error {
		return x.s.Packages().RecordVersionDownload(ctx, x.version.ID, storekit.At(3))
	}
	selector := func(s *appsql.Store) archive.Selector {
		return archive.Selector{Tx: s, Items: search.ArchiveItemReader(s), PackageIndex: pkgindex.NewReader(s, nil)}
	}
	preview := func(name string, policy retmodel.ArchivePolicy) sqltest.Read[*appsql.Store] {
		return sqltest.Read[*appsql.Store]{Name: "archive " + name, Prepare: func(t *testing.T, s *appsql.Store) (readFunc, changeFunc) {
			x := newIndexed(t, s, repo.Local)
			// A package policy never selects a package's newest version, so
			// 1.0.0 needs a later one beside it.
			storekit.Get[artmodel.PackageVersion](t)(s.Packages().PutVersion(t.Context(), artmodel.PackageVersion{
				PackageID: x.pkg.ID, Version: "2.0.0", Created: storekit.At(2),
			}))
			return func(ctx context.Context) (any, error) {
					got, err := selector(s).Preview(ctx, policy, storekit.At(1).AddDate(0, 0, 30))
					if err == nil && got.Count == 0 {
						err = errors.New("the policy selects nothing")
					}
					return got, err
				},
				func(ctx context.Context) error {
					_, err := x.addFile(ctx, "second.tgz")
					return err
				}
		}}
	}
	return []sqltest.Read[*appsql.Store]{
		index("Packages", func(ctx context.Context, r artifactsapi.PackageIndex, x indexed) (any, error) {
			got, _, err := r.Packages(ctx, x.ref.Package.Repository, kernel.Page{})
			return each(got, err, func(p artifactsapi.IndexPackage) any { return p.Name })
		}, func(ctx context.Context, x indexed) error {
			_, err := x.s.Packages().Ensure(ctx, artmodel.Package{RepoKey: "libs", Type: repo.NPM, Name: "another"})
			return err
		}),
		index("Versions", func(ctx context.Context, r artifactsapi.PackageIndex, x indexed) (any, error) {
			got, _, err := r.Versions(ctx, x.ref.Package, 0, kernel.Page{})
			return each(got, err, version)
		}, func(ctx context.Context, x indexed) error { return x.addVersion(ctx) }),
		index("Version", func(ctx context.Context, r artifactsapi.PackageIndex, x indexed) (any, error) {
			got, err := r.Version(ctx, x.ref, 0)
			return got.LastDownloaded, err
		}, download),
		index("Files", func(ctx context.Context, r artifactsapi.PackageIndex, x indexed) (any, error) {
			got, _, err := r.Files(ctx, x.ref, nil, kernel.Page{})
			return each(got, err, func(f artifactsapi.IndexFile) any { return f.Path })
		}, func(ctx context.Context, x indexed) error {
			_, err := x.addFile(ctx, "second.tgz")
			return err
		}),
		index("VersionsOfFile", func(ctx context.Context, r artifactsapi.PackageIndex, x indexed) (any, error) {
			got, err := r.VersionsOfFile(ctx, "libs", "widget/1.0.0.tgz")
			return each(got, err, version)
		}, func(ctx context.Context, x indexed) error { return x.addVersion(ctx) }),
		{Name: "cleanup Repository", Prepare: func(t *testing.T, s *appsql.Store) (readFunc, changeFunc) {
			newIndexed(t, s, repo.Federated)
			reader := pkgindex.NewCleanupMetadata(s)
			return func(ctx context.Context) (any, error) {
					got, err := reader.Repository(ctx, "libs")
					return each(got.Members, err, func(m repo.Member) any { return m.URL })
				},
				func(ctx context.Context) error {
					cfg, err := s.Repos().Get(ctx, "libs")
					if err != nil {
						return err
					}
					cfg.Members = append(cfg.Members, repo.Member{URL: "https://peer.example/artifactory/libs", Enabled: repo.Flex(true)})
					return s.Repos().Update(ctx, cfg)
				}
		}},
		{Name: "cleanup Downloads", Prepare: func(t *testing.T, s *appsql.Store) (readFunc, changeFunc) {
			x := newIndexed(t, s, repo.Federated)
			reader := pkgindex.NewCleanupMetadata(s)
			repository := storekit.Get[artifactsapi.CleanupRepository](t)(reader.Repository(t.Context(), "libs"))
			return func(ctx context.Context) (any, error) {
					got, err := reader.Downloads(ctx, repository, []artifactsapi.DownloadVersion{{Package: "widget", Version: "1.0.0"}})
					return each(got, err, func(d artifactsapi.VersionDownload) any { return d.LastDownloaded })
				},
				func(ctx context.Context) error { return download(ctx, x) }
		}},
		preview("items", retmodel.ArchivePolicy{
			Family: retmodel.ArchiveRetentionV1, Criteria: []byte(`{"aqlQuery":"items.find({\"repo\":\"libs\"})"}`),
		}),
		preview("packages", retmodel.ArchivePolicy{
			Family:   retmodel.ArchiveSmartV2,
			Criteria: []byte(`{"packageTypes":["npm"],"repos":["libs"],"includedPackages":["widget"],"createdBeforeInDays":3}`),
		}),
	}
}

// storedRepositories is the artifacts contract's read of one repository.
type storedRepositories struct {
	artifactsapi.Repositories
	s *appsql.Store
}

func (r storedRepositories) Get(ctx context.Context, key string) (repo.Config, error) {
	return r.s.Repos().Get(ctx, key)
}

// oneChange is an access stream that holds one user's change.
type oneChange struct{}

func (oneChange) Tracked(context.Context, string) ([]accessfed.Tracked, error) {
	return []accessfed.Tracked{{Entity: accessapi.IdentityUsers, Key: "ana", Seq: 1, Modified: storekit.At(1)}}, nil
}

func fixturePeer(name string) fedmodel.Peer {
	return fedmodel.Peer{
		InstanceID: peerID, BaseURL: "https://peer.example", PublicKey: bytes.Repeat([]byte{1}, 32),
		ProtocolVersion: instance.ProtocolVersion, DisplayName: name, LastSeen: storekit.At(1),
		UseCases: []fedmodel.UseCase{fedmodel.UseAccessFederation, fedmodel.UseFederatedRepo},
	}
}

// paired gives s its identity and one peer.
func paired(t *testing.T, s *appsql.Store) {
	t.Helper()
	storekit.Must(t, s.Instance().Init(t.Context(), instance.InstanceIdentity{
		InstanceID: selfID, PublicKey: bytes.Repeat([]byte{2}, 32), PrivateKey: bytes.Repeat([]byte{3}, 64),
		NamespaceID: "namespace", ProtocolVersion: instance.ProtocolVersion,
	}))
	storekit.Must(t, s.Peers().Put(t.Context(), fixturePeer("before")))
}

func accessTarget(entity fedmodel.FederatedEntity) fedmodel.AccessFederationTarget {
	return fedmodel.AccessFederationTarget{
		Name: "peer", PeerInstanceID: peerID, Active: true, Entities: []fedmodel.FederatedEntity{entity}, Created: storekit.At(1),
	}
}

func setBaseURL(ctx context.Context, s *appsql.Store, base string) error {
	doc, err := json.Marshal(map[string]string{configdoc.URLBaseField: base})
	if err != nil {
		return err
	}
	return s.Configs().Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigURLBase, Key: configdoc.BaseURLKey, Enabled: true, Document: doc, Updated: storekit.At(1),
	})
}

// federationReads are the reads of peers, of the repositories and entities
// federated with them, and of the grid's topology.
func federationReads() []sqltest.Read[*appsql.Store] {
	targets := func(name string, call func(context.Context, accessfed.Targets) (any, error), change func(context.Context, *appsql.Store) error) sqltest.Read[*appsql.Store] {
		return sqltest.Read[*appsql.Store]{Name: "access targets " + name, Single: true, Prepare: func(t *testing.T, s *appsql.Store) (readFunc, changeFunc) {
			paired(t, s)
			storekit.Must(t, s.Platform().PutAccessTarget(t.Context(), accessTarget(fedmodel.EntityUsers)))
			return func(ctx context.Context) (any, error) { return call(ctx, accessfed.Targets{Store: s}) },
				func(ctx context.Context) error { return change(ctx, s) }
		}}
	}
	selectGroups := func(ctx context.Context, s *appsql.Store) error {
		return s.Platform().PutAccessTarget(ctx, accessTarget(fedmodel.EntityGroups))
	}
	return []sqltest.Read[*appsql.Store]{
		targets("List", func(ctx context.Context, a accessfed.Targets) (any, error) { return a.List(ctx) }, selectGroups),
		targets("Get", func(ctx context.Context, a accessfed.Targets) (any, error) { return a.Get(ctx, "peer") }, selectGroups),
		targets("Peer", func(ctx context.Context, a accessfed.Targets) (any, error) {
			return a.Peer(ctx, accessfed.AccessURL("https://peer.example"))
		}, func(ctx context.Context, s *appsql.Store) error { return s.Peers().Put(ctx, fixturePeer("after")) }),
		targets("URLs", func(ctx context.Context, a accessfed.Targets) (any, error) { return a.URLs(ctx) },
			func(ctx context.Context, s *appsql.Store) error {
				moved := fixturePeer("before")
				moved.BaseURL = "https://moved.example"
				return s.Peers().Put(ctx, moved)
			}),
		{Name: "grid monitoring", Prepare: func(t *testing.T, s *appsql.Store) (readFunc, changeFunc) {
			paired(t, s)
			storekit.Must(t, s.Platform().PutTopology(t.Context(), fedmodel.Topology{
				Key: "sites", Name: "sites", Created: storekit.At(1), Modified: storekit.At(1),
				Sites: []fedmodel.TopologySite{{PeerInstanceID: selfID, SiteName: "here"}, {PeerInstanceID: peerID, SiteName: "there"}},
			}))
			storekit.Must(t, s.Platform().PutAccessTarget(t.Context(), accessTarget(fedmodel.EntityUsers)))
			monitor := topology.Monitor{Store: s, Access: oneChange{}, Grid: topology.Service{
				Store: s, Authorize: func(context.Context) error { return nil }, Now: func() time.Time { return storekit.At(2) },
			}}
			return func(ctx context.Context) (any, error) { return monitor.Summary(ctx, "sites", topology.Window{}, false) },
				func(ctx context.Context) error { return selectGroups(ctx, s) }
		}},
		{Name: "member configuration", Prepare: func(t *testing.T, s *appsql.Store) (readFunc, changeFunc) {
			paired(t, s)
			newIndexed(t, s, repo.Federated)
			storekit.Must(t, setBaseURL(t.Context(), s, "https://self.example"))
			storekit.Must(t, s.Federation().SetMembers(t.Context(), "libs", []fedmodel.FederationMember{{
				RepoKey: "libs", PeerInstanceID: peerID, BaseURL: "https://peer.example", RemoteRepoKey: "libs",
				Mode: repo.ModeBidirectional, Enabled: true,
			}}))
			receiver := federated.Receiver{Membership: federated.Membership{Store: s}, Repositories: storedRepositories{s: s}}
			return func(ctx context.Context) (any, error) {
					got, err := receiver.Configuration(ctx, fixturePeer("before"), "libs")
					return got["description"], err
				},
				func(ctx context.Context) error {
					cfg, err := s.Repos().Get(ctx, "libs")
					if err != nil {
						return err
					}
					cfg.Description = "after"
					return s.Repos().Update(ctx, cfg)
				}
		}},
		{Name: "cleanup Scope", Prepare: func(t *testing.T, s *appsql.Store) (readFunc, changeFunc) {
			paired(t, s)
			newIndexed(t, s, repo.Federated)
			storekit.Must(t, setBaseURL(t.Context(), s, "https://self.example"))
			svc := &cleanup.Service{Store: s, Metadata: pkgindex.NewCleanupMetadata(s)}
			return func(ctx context.Context) (any, error) { return svc.Scope(ctx, "libs") },
				func(ctx context.Context) error { return setBaseURL(ctx, s, "https://moved.example") }
		}},
	}
}

func bundle(version, description string) relmodel.ReleaseBundle {
	return relmodel.ReleaseBundle{
		Name: "app", Version: version, Description: description, State: relmodel.BundleSigned,
		Origin: relmodel.BundleSource, Created: storekit.At(1), SignedAt: storekit.At(1),
	}
}

// otherReads are the reads of the mail server, of release bundles and of a
// remote repository's layouts.
func otherReads() []sqltest.Read[*appsql.Store] {
	mailServer := func(ctx context.Context, s *appsql.Store, host string) error {
		return s.Configs().Put(ctx, configdoc.ConfigDocument{
			Kind: configdoc.ConfigMailServer, Key: system.MailServerKey, Enabled: true, Updated: storekit.At(1),
			Document: []byte(`{"host":"` + host + `"}`),
		})
	}
	layout := func(ctx context.Context, s *appsql.Store, pattern string) error {
		return s.Configs().Put(ctx, configdoc.ConfigDocument{
			Kind: configdoc.ConfigLayout, Key: "custom", Updated: storekit.At(1),
			Document: []byte(`{"artifactPathPattern":"` + pattern + `"}`),
		})
	}
	bundles := func(name string, call func(context.Context, *appsql.Store) (any, error)) sqltest.Read[*appsql.Store] {
		return sqltest.Read[*appsql.Store]{Name: "release bundles " + name, Prepare: func(t *testing.T, s *appsql.Store) (readFunc, changeFunc) {
			storekit.Must(t, s.Bundles().Create(t.Context(), bundle("1", "before"), []relmodel.BundleArtifact{
				{SourcePath: "libs/a", TargetPath: "libs/a", Size: 1, Checksums: kernel.Checksums{SHA256: "fixture-content"}},
			}))
			return func(ctx context.Context) (any, error) { return call(ctx, s) },
				func(ctx context.Context) error { return s.Bundles().Update(ctx, bundle("1", "after")) }
		}}
	}
	return []sqltest.Read[*appsql.Store]{
		{Name: "mail Server", Prepare: func(t *testing.T, s *appsql.Store) (readFunc, changeFunc) {
			storekit.Must(t, mailServer(t.Context(), s, "before.example.invalid"))
			reader := system.Mail{Configs: s.Configs(), Tx: s, Guard: s.Projects().Guard}
			return func(ctx context.Context) (any, error) { return reader.Server(ctx) },
				func(ctx context.Context) error { return mailServer(ctx, s, "after.example.invalid") }
		}},
		bundles("Get", func(ctx context.Context, s *appsql.Store) (any, error) {
			return bundlev1.Service{Store: s}.Get(ctx, "app", "1")
		}),
		bundles("Latest", func(ctx context.Context, s *appsql.Store) (any, error) {
			return bundlev1.Service{Store: s}.Latest(ctx, "app")
		}),
		bundles("List", func(ctx context.Context, s *appsql.Store) (any, error) {
			return bundlev1.View{Store: s, Work: s.WorkQueue()}.List(ctx, relmodel.BundleSource)
		}),
		{Name: "remote discovery", Prepare: func(t *testing.T, s *appsql.Store) (readFunc, changeFunc) {
			storekit.Must(t, layout(t.Context(), s, "[org]/[module]-[baseRev].[ext]"))
			storekit.Must(t, s.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{
				Key: "remote", Class: repo.Remote, PackageType: repo.Maven, URL: "https://upstream.example", RepoLayoutRef: "custom",
			})))
			cfg := storekit.Get[repo.Config](t)(s.Repos().Get(t.Context(), "remote"))
			return func(ctx context.Context) (any, error) {
					d, err := remote.NewDiscovery(ctx, &item.Service{Store: s}, cfg)
					if err != nil {
						return nil, err
					}
					return d.Canonical().Definition().ArtifactPathPattern, nil
				},
				func(ctx context.Context) error {
					return layout(ctx, s, "[org]/[module]/[baseRev]/[module]-[baseRev].[ext]")
				}
		}},
	}
}

// besideWriter makes change in a transaction, which holds SQLite's writer, and
// calls read and added beside it: read answers, and added, which reads what
// change adds, answers only inside the transaction. A nil added is for a
// function that refuses a caller's transaction.
func besideWriter(t *testing.T, s *appsql.Store, change, read, added func(context.Context) error) {
	t.Helper()
	storekit.Must(t, s.Tx(t.Context(), func(tx context.Context) error {
		if err := change(tx); err != nil {
			return err
		}
		if err := read(t.Context()); err != nil {
			t.Errorf("beside the writer: %v", err)
		}
		if added == nil {
			return nil
		}
		if err := added(t.Context()); err == nil || errors.Is(err, kernel.ErrStoreBusy) {
			t.Errorf("reading an uncommitted change beside the writer: %v, want it not found", err)
		}
		return added(tx)
	}))
}

// TestAccChecksBesideTheWriter: the reads whose answer is only that the caller
// may go on need no writer either, and see their own transaction's changes.
func TestAccChecksBesideTheWriter(t *testing.T) {
	t.Run("release bundle dry run", func(t *testing.T) {
		s := sqltest.OpenImpatient(t, appsql.Modules(), openComposite)
		storekit.Must(t, s.Bundles().PutRetentionConfig(t.Context(), relmodel.BundleRetentionConfig{Enabled: true}))
		storekit.Must(t, s.Bundles().Create(t.Context(), bundle("1", ""), nil))
		dryRun := func(version string) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := retention.Service{Store: s}.Delete(ctx, []retention.Ref{{Name: "app", Version: version}}, true)
				return err
			}
		}
		besideWriter(t, s, func(ctx context.Context) error { return s.Bundles().Create(ctx, bundle("2", ""), nil) }, dryRun("1"), dryRun("2"))
	})
	t.Run("smart remote status", func(t *testing.T) {
		s := sqltest.OpenImpatient(t, appsql.Modules(), openComposite)
		create := func(ctx context.Context, key string) error {
			return s.Repos().Create(ctx, *repo.Defaults(&repo.Config{
				Key: key, Class: repo.Remote, PackageType: repo.Generic, URL: "https://upstream.example",
			}))
		}
		storekit.Must(t, create(t.Context(), "first"))
		svc := storekit.Get[*smart.Smart](t)(smart.NewSmart(t.Context(), &remote.Policy{
			Store: s, Options: func(context.Context, repo.Config) (remote.Options, error) { return remote.Options{}, nil },
		}, nil, nil, nil, "remote.smart", nil, slog.New(slog.DiscardHandler)))
		// The workers would only compete for the writer here.
		svc.Close()
		status := func(key string) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := svc.Status(ctx, key, "file.bin")
				return err
			}
		}
		besideWriter(t, s, func(ctx context.Context) error { return create(ctx, "second") }, status("first"), status("second"))
	})
}

// quotaSender takes the message once its recheck before the message passes.
type quotaSender struct{ sent int }

func (q *quotaSender) Send(ctx context.Context, _ mail.Server, _ mail.Message, before func(context.Context) error) error {
	if err := before(ctx); err != nil {
		return err
	}
	q.sent++
	return nil
}

// stoppedPeer ends, with errStop, what a service asks of a peer once it has
// read the peer's record.
type stoppedPeer struct{ cleanup.Remote }

func (stoppedPeer) Coordinate(context.Context, fedmodel.Peer, string, cleanup.CoordinationRequest) (cleanup.CoordinationAnswer, error) {
	return cleanup.CoordinationAnswer{}, errStop
}

func (stoppedPeer) Status(context.Context, fedmodel.Peer, *fedmodel.DistributionSite) (pairing.PeerStatus, error) {
	return pairing.PeerStatus{}, errStop
}

// preparing is the store with one cleanup that has the peer as its only
// other participant.
type preparing struct{ *appsql.Store }

func (p preparing) CleanupIntents() fedport.CleanupIntentStore { return preparingIntents{} }

type preparingIntents struct{ fedport.CleanupIntentStore }

func (preparingIntents) Read(context.Context, string) (fedmodel.CleanupIntent, error) {
	return fedmodel.CleanupIntent{ID: "cleanup-operation-1", State: fedmodel.CleanupPreparing, Selected: fedapi.CleanupEvidence{
		Scope: fedapi.CleanupScope{Self: selfID, Repository: "libs", Members: []fedapi.CleanupMember{{Instance: peerID, Repository: "libs"}}},
	}}, nil
}

// noExclusions accepts every local exclusion.
type noExclusions struct{ artifactsapi.CleanupExclusions }

func (noExclusions) Prepare(context.Context, artifactsapi.CleanupExclusion) error { return nil }

// TestAccDispatchesBesideTheWriter: what a service reads before it asks a mail
// server or a peer, or restores a schedule's author, needs no writer. These
// services refuse a caller's transaction, which would stay open over the
// network, or read again before they write.
func TestAccDispatchesBesideTheWriter(t *testing.T) {
	// other holds the writer with a change that none of the services reads.
	other := func(s *appsql.Store) func(context.Context) error {
		return func(ctx context.Context) error {
			return s.WorkQueue().Enqueue(ctx, "maven", "other", nil, storekit.At(1))
		}
	}
	want := func(target error, call func(context.Context) error) func(context.Context) error {
		return func(ctx context.Context) error {
			if err := call(ctx); !errors.Is(err, target) {
				return errors.Join(errors.New("the service did not get past its read"), err)
			}
			return nil
		}
	}
	t.Run("storage quota warning", func(t *testing.T) {
		s, ctx := sqltest.OpenImpatient(t, appsql.Modules(), openComposite), t.Context()
		now := time.Now().UTC().Truncate(time.Microsecond)
		for kind, doc := range map[configdoc.ConfigKind]configdoc.ConfigDocument{
			quota.ConfigKind: {
				Key: quota.ConfigKey, Document: []byte(`{"enabled":true,"diskSpaceLimitPercentage":95,"diskSpaceWarningPercentage":85}`),
			},
			configdoc.ConfigMailServer: {Key: system.MailServerKey, Document: []byte(`{"host":"smtp.example.invalid"}`)},
		} {
			doc.Kind, doc.Enabled, doc.Updated = kind, true, now
			storekit.Must(t, s.Configs().Put(ctx, doc))
		}
		storekit.Must(t, s.Settings().Put(ctx, settings.SettingStorageQuotaWarning, map[string]string{"warning": "occurrence"}))
		payload := []byte(`{"level":"warning","key":"occurrence","limit_percent":95,"warning_percent":85,"total":1000,"used":900}`)
		storekit.Must(t, s.WorkQueue().Enqueue(ctx, quota.WarningKind, "warning/occurrence", payload, now))
		leased, ok, err := s.WorkQueue().LeaseKey(ctx, quota.WarningKind, "warning/occurrence", work.WorkLease{
			Holder: "worker", Now: now, Until: now.Add(time.Minute),
		})
		if err != nil || !ok {
			t.Fatalf("lease the warning: %t %v", ok, err)
		}
		sender := &quotaSender{}
		delivery := quota.Delivery{
			Store: s, Configs: s.Configs(), Settings: s.Settings(), Queue: s.WorkQueue(), Guard: s.Projects().Guard,
			Identity: &accessapitest.Identity{Users: map[string]accessapi.UserInfo{
				"ops": {Name: "ops", Email: "ops@example.invalid", Admin: true, Status: "enabled"},
			}},
			Mail:   system.Mail{Configs: s.Configs(), Tx: s, Guard: s.Projects().Guard},
			Sender: sender, Now: func() time.Time { return now },
		}
		besideWriter(t, s, other(s), func(ctx context.Context) error { return delivery.Handle(ctx, leased) }, nil)
		if sender.sent != 1 {
			t.Fatalf("%d messages were sent, want 1", sender.sent)
		}
	})
	t.Run("scheduled replication", func(t *testing.T) {
		s, ctx := sqltest.OpenImpatient(t, appsql.Modules(), openComposite), t.Context()
		storekit.Must(t, s.Replications().Put(ctx, fedmodel.Replication{
			Key: "target", RepoKey: "libs", Revision: "revision", URL: "https://peer.example/artifactory/libs", Enabled: true,
			CronExp: "0 0 * * * ?", ScheduleAuthor: kernel.CredentialReference{Name: "author", TokenID: "token"},
		}))
		coordinator := replication.Coordinator{
			Store: s, Configurations: replication.Service{Guard: s.Projects().Guard},
			Restore: func(context.Context, kernel.CredentialReference) (context.Context, error) { return nil, errStop },
		}
		besideWriter(t, s, other(s), want(errStop, func(ctx context.Context) error {
			_, err := coordinator.Scheduled(ctx, schedule.Trigger{
				Reference: schedule.Reference{Kind: replication.ScheduleKind, Key: "target"}, Revision: "revision", ID: "occurrence",
				Fire: storekit.At(1), Fence: func(context.Context) error { return nil },
			})
			return err
		}), nil)
	})
	t.Run("access federation target", func(t *testing.T) {
		s := sqltest.OpenImpatient(t, appsql.Modules(), openComposite)
		paired(t, s)
		targets := accessfed.Targets{Store: s, Status: stoppedPeer{}}
		besideWriter(t, s, other(s), want(errStop, func(ctx context.Context) error { return targets.Validate(ctx, peerID) }), nil)
	})
	t.Run("cleanup participant", func(t *testing.T) {
		s := sqltest.OpenImpatient(t, appsql.Modules(), openComposite)
		paired(t, s)
		svc := &cleanup.Service{Store: preparing{s}, Remote: stoppedPeer{}, Exclusions: noExclusions{}}
		besideWriter(t, s, other(s), want(errStop, func(ctx context.Context) error {
			_, err := svc.Prepare(ctx, "cleanup-operation-1")
			return err
		}), nil)
	})
	t.Run("cleanup signer", func(t *testing.T) {
		s := sqltest.OpenImpatient(t, appsql.Modules(), openComposite)
		paired(t, s)
		svc := &cleanup.Service{Store: s, Exclusions: noExclusions{}}
		// The stored key is another one, so the answer is the read's own.
		caller := fixturePeer("before")
		caller.PublicKey = bytes.Repeat([]byte{9}, 32)
		besideWriter(t, s, other(s), want(kernel.ErrForbidden, func(ctx context.Context) error {
			_, err := svc.Coordinate(ctx, caller, "libs", cleanup.CoordinationRequest{
				Action: "prepare", SourceRepository: "libs", PackageType: "npm",
				Exclusion: artifactsapi.CleanupExclusion{
					ID: "cleanup-operation-1", Owner: peerID, Repository: "libs", Incarnation: "incarnation", Generation: "generation",
					Versions: []artifactsapi.CleanupVersionIdentity{{
						DownloadVersion: artifactsapi.DownloadVersion{Package: "widget", Version: "1.0.0"}, ID: 1,
					}},
				},
			})
			return err
		}), nil)
	})
}

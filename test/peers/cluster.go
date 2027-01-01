package peers

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/weaveplatform/artifactweave/internal/app"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/postgres"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
	"github.com/weaveplatform/artifactweave/test/peertls"
)

// Driver is the metadata database every instance of a cluster opens.
type Driver string

// The two drivers artifactweave serves; a scenario runs on both.
const (
	SQLite   Driver = "sqlite"
	Postgres Driver = "postgres"
)

// AdminUser is the administrator every instance seeds on its first start.
const AdminUser = "admin"

// EgressProxy is the key of the proxy configuration that makes each
// instance's egress its platform default proxy.
const EgressProxy = "peers-egress"

// ProcessLogDirEnv names a directory that keeps each instance's server log
// after the run, as P11's two-process suites use it; CI uploads it when the
// job fails. Without it the logs live in the test's temporary directory.
const ProcessLogDirEnv = "ARTIFACTWEAVE_TEST_PROCESS_LOG_DIR"

const (
	// readyTimeout covers a first start under the race detector: migrations,
	// the production Argon2id hash of the seeded administrator and the
	// production RSA signing key, on three instances at once.
	readyTimeout = 3 * time.Minute
	// stopTimeout is longer than app.Run's two ten-second drains, so an
	// instance that shuts down as serve does is never killed.
	stopTimeout = 30 * time.Second
	// startAttempts bounds the retries of an instance whose reserved port
	// another process took between the reservation and the instance's bind.
	startAttempts = 3
	// logTail bounds each server log a failing scenario prints.
	logTail = 256 << 10
)

// Options says what Start builds.
type Options struct {
	// InstanceTest defaults to the production RunInstance child. A test stream
	// supplies its own entry point, retaining the same process supervision.
	InstanceTest string

	// Instances is how many instances start, at least one; P13's scenarios
	// use two or three.
	Instances int
	// Driver is SQLite (the default) or Postgres.
	Driver Driver
	// Retention is each instance's federation.outbox_retention; zero
	// keeps the default of seven days. A scenario that partitions a member
	// past the window sets the minimum, a minute, and the instance then
	// prunes every ten seconds.
	Retention time.Duration
	// FutureEventAllowance sets federation.future_event_allowance on every member.
	FutureEventAllowance time.Duration
	// GCGrace is each instance's gc.grace_period; zero keeps the default
	// of an hour. A scenario that checks garbage collection takes content
	// sets it short.
	GCGrace time.Duration
	// ColdStorage enables a separate filesystem archive tier on each instance.
	ColdStorage bool
	// PeerProbeInterval is each instance's federation.peer_probe_interval,
	// how often it reads its peers' status; zero keeps the default.
	// SetPeerProbeInterval changes it for a restart.
	PeerProbeInterval time.Duration
	// Distribution gives instance i, from 0 in start order, its
	// configuration's distribution section: the keys edge_role, site_name,
	// city_name and country_code, edge_role a bool and the others strings. Nil,
	// or a nil or empty map for i, leaves the section out, so the instance
	// runs with the defaults. SetDistribution changes it for a restart.
	Distribution func(i int) map[string]any
	// Webhooks is every instance's webhooks section, such as
	// allow_private_targets for a receiver on loopback; nil leaves it out.
	Webhooks map[string]any
}

// Cluster is a set of artifactweave instances, each in its own OS process
// with its own loopback port, data directory, database, instance identity,
// ingress address and egress proxy.
type Cluster struct {
	// Instances are in start order; Cut, Partition, DoFrom and their kin
	// take their indexes.
	Instances []*Instance
	// PeerCertificate is the public PEM certificate for this cluster's HTTPS ingresses.
	PeerCertificate []byte

	t           *testing.T
	ingressCert tls.Certificate
	// ingresses maps each instance's ingress address to its index: the
	// only destinations the egress proxies carry connections to.
	ingresses map[string]int
	// routeMu guards ingresses, which RestoreClone extends while the
	// egresses read it.
	routeMu   sync.RWMutex
	client    *http.Client
	postgres  containertest.PostgresEndpoint
	stopPG    func()
	closeOnce sync.Once
}

// Start builds a cluster for t and starts every instance, returning once
// each child owns its listener and answers the router readiness probe. When t ends, the cluster
// stops as Close does and, if t failed, t's output gets each instance's
// server log. With Postgres it skips t where Docker cannot run Linux
// containers.
func Start(t *testing.T, opts Options) *Cluster {
	t.Helper()
	if opts.Instances < 1 {
		t.Fatalf("peers: %d instances; a cluster needs at least one", opts.Instances)
	}
	if opts.InstanceTest == "" {
		opts.InstanceTest = InstanceTest
	}
	if opts.Driver == "" {
		opts.Driver = SQLite
	}
	if opts.Driver != SQLite && opts.Driver != Postgres {
		t.Fatalf("peers: unknown driver %q", opts.Driver)
	}
	// TempDir registers its removal now, so it runs after the log dump
	// registered next: cleanups run last-registered first.
	work := t.TempDir()
	cert, certPEM, err := peertls.Certificate()
	if err != nil {
		t.Fatal(err)
	}
	if err := peertls.WritePublic(filepath.Join(work, "peer.pem"), certPEM); err != nil {
		t.Fatal(err)
	}
	roots, err := peertls.Roots(certPEM)
	if err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	c := &Cluster{
		t:               t,
		PeerCertificate: certPEM,
		ingressCert:     cert,
		ingresses:       map[string]int{},
		client:          &http.Client{Transport: transport, Timeout: time.Minute},
	}
	t.Cleanup(c.dumpLogsOnFailure)
	t.Cleanup(c.Close)
	if opts.Driver == Postgres {
		containertest.RequireLinux(t)
		ep, stop, err := containertest.RunPostgres(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		c.postgres, c.stopPG = ep, stop
	}
	for i := range opts.Instances {
		name := fmt.Sprintf("peer%d", i+1)
		in := &Instance{
			Name:          name,
			instanceTest:  opts.InstanceTest,
			DataDir:       filepath.Join(work, name, "data"),
			AdminPassword: "peer-admin-" + strings.ToLower(rand.Text()),
			masterKey:     "peer-master-key-" + strings.ToLower(rand.Text()),
			cluster:       c,
			probe:         opts.PeerProbeInterval,
			retention:     opts.Retention,
			allowance:     opts.FutureEventAllowance,
			gcGrace:       opts.GCGrace,
			coldStorage:   opts.ColdStorage,
			distribution:  distributionOf(opts, i),
			webhooks:      opts.Webhooks,
			work:          filepath.Join(work, name),
			done:          make(chan struct{}),
			// Allocate relay addresses before startup so every instance can
			// load its private-origin policy before opening its own listener.
			ingress: listenRelay(t),
			egress:  listenRelay(t),
		}
		in.serveHTTPS(t)
		c.ingresses[in.secure.Listener.Addr().String()] = i
		c.ingresses[in.ingress.addr] = i
		proxied := transport.Clone()
		proxied.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: in.egress.addr})
		// Use a fresh tunnel per probe so cuts are observed immediately.
		proxied.DisableKeepAlives = true
		in.via = &http.Client{Transport: proxied, Timeout: time.Minute}
		if err := os.MkdirAll(in.DataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if opts.Driver == Postgres {
			in.dsn = c.createDatabase(t, name, "")
		}
		c.Instances = append(c.Instances, in)
	}
	var wg sync.WaitGroup
	errs := make([]error, len(c.Instances))
	for i, in := range c.Instances {
		wg.Go(func() { errs[i] = in.start(c.originsFrom(i)) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	for _, in := range c.Instances {
		in.ingress.serveIngress(in.addr)
		in.egress.serveEgress(c.route)
	}
	for _, in := range c.Instances {
		in.proxyThroughEgress(t)
		in.holdBundleEvents(t)
	}
	return c
}

func (in *Instance) serveHTTPS(t *testing.T) {
	in.HTTPURL = "http://" + in.ingress.addr
	target := &url.URL{Scheme: "http", Host: in.ingress.addr}
	proxyTransport := http.DefaultTransport.(*http.Transport).Clone()
	proxyTransport.Proxy = nil
	proxy := &httputil.ReverseProxy{Transport: proxyTransport, Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(target)
		p.Out.Host = p.In.Host
		p.SetXForwarded()
	}}
	in.secure = httptest.NewUnstartedServer(proxy)
	in.peerListener = &ownedListener{Listener: in.secure.Listener}
	in.secure.Listener = in.peerListener
	in.secure.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{in.cluster.ingressCert}}
	in.secure.StartTLS()
	t.Cleanup(in.secure.Close)
	t.Cleanup(proxyTransport.CloseIdleConnections)
	in.URL = in.secure.URL
}

// Cut stops instance from's server reaching instance to: its egress resets
// every connection it carries to to's ingress and refuses new ones until
// Restore. The cut is by source, so nothing else reaches to any less: the
// other instances, the scenario, and to's own calls to from all still pass.
func (c *Cluster) Cut(from, to int) {
	c.t.Helper()
	c.instance(from).egress.setCut(c.index(to), true)
}

// Restore lets instance from's server reach instance to again.
func (c *Cluster) Restore(from, to int) {
	c.t.Helper()
	c.instance(from).egress.setCut(c.index(to), false)
}

// Partition cuts instances a and b from each other, both ways; every other
// pair still reaches each other.
func (c *Cluster) Partition(a, b int) {
	c.t.Helper()
	c.Cut(a, b)
	c.Cut(b, a)
}

// Heal restores both ways between instances a and b.
func (c *Cluster) Heal(a, b int) {
	c.t.Helper()
	c.Restore(a, b)
	c.Restore(b, a)
}

// Stop stops instance i as serve stops on a signal, as Close does, and
// leaves the rest of the cluster running. Its ingress stays, so the others
// still reach its base URL and find nothing listening there.
func (c *Cluster) Stop(i int) {
	c.t.Helper()
	c.instance(i).stop()
}

// Backup is a stopped instance's data directory and, for PostgreSQL, a
// separate template database on the cluster's disposable server.
type Backup struct {
	source   *Instance
	data     string
	template string
}

// Backup stops instance i and copies its committed state. Restart(i)
// continues the source. The same backup can then be restored repeatedly.
func (c *Cluster) Backup(i int) Backup {
	c.t.Helper()
	in := c.instance(i)
	c.Stop(i)
	in.closeStore()
	b := Backup{source: in, data: c.copyData(in, in.DataDir)}
	if in.dsn != "" {
		src, err := url.Parse(in.dsn)
		if err != nil {
			c.t.Fatal(err)
		}
		b.template = "backup_" + strings.ToLower(rand.Text())
		c.createDatabase(c.t, b.template, strings.TrimPrefix(src.Path, "/"))
	}
	return b
}

// Rewind stops instance i and prepares a fresh working copy of its backup.
// Restart(i) starts it at the same address. Both the backup and the previous
// working copy survive until the disposable cluster closes.
func (c *Cluster) Rewind(i int, b Backup) {
	c.t.Helper()
	in := c.instance(i)
	if b.source != in && (b.source == nil || b.source.original != in) {
		c.t.Fatalf("peers: backup does not belong to %s", in.Name)
	}
	c.Stop(i)
	in.closeStore()
	c.restoreData(in, b)
	if err := in.writeConfig(); err != nil {
		c.t.Fatal(err)
	}
}

func (c *Cluster) restoreData(in *Instance, b Backup) {
	c.t.Helper()
	in.DataDir = c.copyData(in, b.data)
	if b.template != "" {
		in.dsn = c.createDatabase(c.t, "rewind_"+strings.ToLower(rand.Text()), b.template)
	}
}

// StartCopy starts another process from i's stopped backup. It gets a
// separate HTTPS listener for the scenario, but no new pairing. Peers still
// reach the original, and both processes use the egress saved in the backup.
// After stopping both, Rewind can restore the copy at the paired address.
func (c *Cluster) StartCopy(i int, b Backup) *Instance {
	c.t.Helper()
	src := c.instance(i)
	if b.source != src {
		c.t.Fatalf("peers: backup does not belong to %s", src.Name)
	}
	work, err := os.MkdirTemp(filepath.Dir(src.work), src.Name+"-copy-")
	if err != nil {
		c.t.Fatal(err)
	}
	in := &Instance{
		Name: filepath.Base(work), work: work, cluster: c, original: src,
		instanceTest: src.instanceTest, AdminPassword: src.AdminPassword, masterKey: src.masterKey,
		probe: src.probe, retention: src.retention, allowance: src.allowance, gcGrace: src.gcGrace,
		coldStorage: src.coldStorage, distribution: src.distribution, webhooks: src.webhooks,
		ingress: listenRelay(c.t), egress: src.egress, via: src.via,
	}
	in.serveHTTPS(c.t)
	c.restoreData(in, b)
	c.Instances = append(c.Instances, in)
	if err := in.start(src.origins); err != nil {
		c.t.Fatal(err)
	}
	in.ingress.serveIngress(in.addr)
	return in
}

func (c *Cluster) copyData(in *Instance, source string) string {
	c.t.Helper()
	dir, err := os.MkdirTemp(in.work, "data-copy-")
	if err != nil {
		c.t.Fatal(err)
	}
	if err := os.CopyFS(dir, os.DirFS(source)); err != nil {
		c.t.Fatalf("peers: copy %s's stopped data directory: %v", in.Name, err)
	}
	return dir
}

// Restart starts a stopped instance with its original base URL, identity and
// data. It reports the previous exit before another child can overwrite it.
func (c *Cluster) Restart(i int) {
	c.t.Helper()
	in := c.instance(i)
	select {
	case <-in.done:
	default:
		c.t.Fatalf("peers: %s is still running", in.Name)
	}
	if in.exit != nil {
		c.t.Fatalf("peers: %s exited unsuccessfully: %v", in.Name, in.exit)
	}
	err := in.launch()
	if errors.Is(err, errPortTaken) {
		// Another process bound the port while the instance was stopped, and
		// may keep it for the rest of its scenario. Only the ingress knows
		// the port, so the instance can take another one.
		if err = in.start(in.origins); err == nil {
			in.ingress.lead(in.addr)
		}
	}
	if err != nil {
		c.t.Fatal(err)
	}
}

// HTTPClient returns a client trusting this fixture's HTTPS ingress.
func (in *Instance) HTTPClient() *http.Client { return in.cluster.client }

// DoFrom sends a request to instance to's base URL as to's administrator,
// the way from's server reaches it: through from's egress. It returns a
// transport error, not a failed t, so a scenario can see a cut.
func (c *Cluster) DoFrom(from, to int, method, path, body string) (int, string, error) {
	c.t.Helper()
	target := c.instance(to)
	return c.send(c.instance(from).via, target.URL, AdminUser, target.AdminPassword, "", method, path, body)
}

func (c *Cluster) instance(i int) *Instance {
	c.t.Helper()
	return c.Instances[c.index(i)]
}

func (c *Cluster) index(i int) int {
	c.t.Helper()
	if i < 0 || i >= len(c.Instances) {
		c.t.Fatalf("peers: no instance %d in a cluster of %d", i, len(c.Instances))
	}
	return i
}

// Close stops every instance as serve stops on a signal, closes the
// ingresses and egresses and removes the PostgreSQL container. An instance that does not
// stop in time is killed, and an instance that exits unsuccessfully fails t.
// It runs once; Start registers it as a cleanup, and a scenario that checks
// Leftovers calls it first.
func (c *Cluster) Close() {
	c.closeOnce.Do(func() {
		var wg sync.WaitGroup
		for _, in := range c.Instances {
			wg.Go(in.stop)
		}
		wg.Wait()
		for _, in := range c.Instances {
			in.closeStore()
			in.secure.Close()
			in.ingress.close()
			if in.original == nil {
				in.egress.close()
				in.via.CloseIdleConnections()
			}
		}
		c.client.CloseIdleConnections()
		if c.stopPG != nil {
			c.stopPG()
		}
		for _, in := range c.Instances {
			if in.exit != nil {
				c.t.Errorf("peers: %s exited unsuccessfully: %v", in.Name, in.exit)
			}
		}
	})
}

// Leftovers names what a closed cluster still holds: a running instance
// process, an ingress or egress that still listens, or a PostgreSQL container
// the engine still has. It is empty after Close.
//
// It asks each owner rather than dialling the addresses: a port is free for
// anyone the moment its owner closes it, and on Linux the ports Docker
// publishes and the ones parallel scenarios listen on come from the same
// ephemeral range, so a dial that connects can reach another scenario's
// instance or container. An exited process holds no socket, and a relay's
// listener is closed before close returns.
func (c *Cluster) Leftovers(ctx context.Context) []string {
	var left []string
	for _, in := range c.Instances {
		select {
		case <-in.done:
		default:
			left = append(left, in.Name+" process is still running")
		}
		if !in.peerListener.closed.Load() {
			left = append(left, in.URL+" still accepts connections")
		}
		if in.ingress.listening() {
			left = append(left, in.ingress.addr+" still accepts connections")
		}
		if in.original == nil && in.egress.listening() {
			left = append(left, in.egress.addr+" still accepts connections")
		}
	}
	if c.postgres.ContainerID != "" {
		if err := containertest.Removed(ctx, c.postgres.ContainerID); err != nil {
			left = append(left, err.Error())
		}
	}
	return left
}

// originsFrom lists what instance i's server may reach on the loopback
// interface, the remote.allowed_private_origins of its configuration: the
// other instances' base URLs, and its own egress, which the peer client
// checks as it checks a destination. The egress carries connections only
// to the ingresses, so with it as the platform default proxy an instance
// reaches no other at its listening address, around a cut.
func (c *Cluster) originsFrom(i int) []string {
	origins := []string{"http://" + c.Instances[i].egress.addr}
	for j, in := range c.Instances {
		if j != i {
			origins = append(origins, in.URL, in.HTTPURL)
		}
	}
	slices.Sort(origins)
	return origins
}

// createDatabase gives one instance a database of its own on the cluster's
// server and returns its DSN. The container's removal drops it.
func (c *Cluster) createDatabase(t *testing.T, name, template string) string {
	t.Helper()
	admin, err := postgres.OpenDB(c.postgres.DSN, postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	query := "CREATE DATABASE " + name
	if template != "" {
		query += " TEMPLATE " + template
	}
	if _, err := admin.ExecContext(t.Context(), query); err != nil {
		t.Fatalf("peers: create database %s: %v", name, err)
	}
	u, err := url.Parse(c.postgres.DSN)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func (c *Cluster) dumpLogsOnFailure() {
	if !c.t.Failed() {
		return
	}
	for _, in := range c.Instances {
		for _, path := range in.logPaths {
			data, err := readTail(path, logTail)
			if err != nil {
				c.t.Logf("peers: %s server log %s: %v", in.Name, path, err)
				continue
			}
			c.t.Logf("peers: %s server log (%s):\n%s", in.Name, path, data)
		}
	}
}

func readTail(path string, limit int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	prefix := ""
	if info.Size() > limit {
		if _, err := f.Seek(info.Size()-limit, io.SeekStart); err != nil {
			return "", err
		}
		prefix = fmt.Sprintf("[first %d bytes omitted]\n", info.Size()-limit)
	}
	data, err := io.ReadAll(f)
	return prefix + string(data), err
}

// logName keeps a log file name to characters every file system accepts.
var logName = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// Instance is one artifactweave process of a cluster.
type Instance struct {
	// Name is peer1, peer2 and so on, in start order.
	Name string
	// URL is the verified HTTPS base URL recorded by peer pairing.
	URL string
	// HTTPURL is the existing loopback ingress for independent remote protocols and native clients.
	HTTPURL      string
	secure       *httptest.Server
	peerListener *ownedListener
	// DataDir is the instance's data directory; with SQLite it holds the
	// database too.
	DataDir string
	// AdminPassword is AdminUser's password, preserved across restores.
	AdminPassword string

	original     *Instance
	cluster      *Cluster
	instanceTest string
	// Zero values leave the corresponding federation keys out of the YAML.
	probe     time.Duration
	retention time.Duration
	allowance time.Duration
	// gcGrace is the configuration's gc.grace_period, left out when zero.
	gcGrace     time.Duration
	coldStorage bool
	// distribution is the configuration's distribution section, left out
	// when empty (Options.Distribution, SetDistribution).
	distribution map[string]any
	// webhooks is the configuration's webhooks section (Options.Webhooks).
	webhooks map[string]any
	// origins are the private origins the configuration allows, kept so
	// SetDistribution and SetPeerProbeInterval can write the same
	// configuration again.
	origins []string
	work    string
	dsn     string
	// config is the configuration file the instance process loads.
	config string
	// ingress forwards URL to addr; egress is the instance's platform
	// default proxy, which Cut refuses destinations at; via is a client
	// that sends through egress, as the instance's own server does.
	ingress, egress *relay
	via             *http.Client
	// masterKey survives a retried start, which reopens the same database.
	masterKey string
	addr      string
	logPath   string
	logPaths  []string
	stdin     io.WriteCloser
	done      chan struct{}
	exit      error
	kill      func()
	// store is the scenario's own handle on the instance's metadata store,
	// opened at the first Identity, Peer or SetPeerKey and closed by Close. A
	// scenario polls Peer every few hundred milliseconds; opening the store
	// for each read loaded the configuration and keyring and opened a pool
	// every time, taking CPU from the instances of the scenarios running
	// beside it. On SQLite that load was enough, while admission still
	// charged its budgets through the writer (issue 2045), to hold a
	// request's admission past its 500ms budget, and it answered 503.
	storeMu sync.Mutex
	store   *appsql.Store
	// bearer is adminBearer's token.
	bearerMu sync.Mutex
	bearer   string
}

// Do sends a request to the instance as its administrator and returns the
// status and body; a transport error fails t.
func (in *Instance) Do(t testing.TB, method, path, body string) (int, string) {
	t.Helper()
	return in.DoAs(t, AdminUser, in.AdminPassword, method, path, body)
}

// DoAs is Do as user with password, or anonymously when user is empty.
func (in *Instance) DoAs(t testing.TB, user, password, method, path, body string) (int, string) {
	t.Helper()
	status, _, data := in.sendAs(t, user, password, http.Header{}, method, path, body)
	return status, data
}

// sendAs sends the request as user with password, or anonymously when user
// is empty. The Access API takes no password, so the administrator reaches it
// with adminBearer's token, unless header carries a credential.
func (in *Instance) sendAs(
	t testing.TB, user, password string, header http.Header, method, path, body string,
) (int, http.Header, string) {
	t.Helper()
	send := func(header http.Header) (int, http.Header, string) {
		status, got, data, err := in.cluster.sendHeader(in.cluster.client, in.URL, user, password, header, method, path, body)
		if err != nil {
			t.Fatalf("%s %s on %s: %v", method, path, in.Name, err)
		}
		return status, got, data
	}
	if user != AdminUser || !strings.HasPrefix(path, "/access/") || header.Get("Authorization") != "" {
		return send(header)
	}
	signed := header.Clone()
	signed.Set("Authorization", "Bearer "+in.adminBearer(t, false))
	status, got, data := send(signed)
	if status == http.StatusUnauthorized {
		// A restore can take the database back to before the token.
		signed.Set("Authorization", "Bearer "+in.adminBearer(t, true))
		return send(signed)
	}
	return status, got, data
}

// Identity reads the instance's identity, its private key included, from
// its database, as its own server does: a scenario can then require that no
// answer disclosed the key. The instance must be running; a PostgreSQL
// cluster's database goes with its container.
func (in *Instance) Identity(t testing.TB) instance.InstanceIdentity {
	t.Helper()
	id, err := in.openStore(t).Instance().Get(t.Context())
	if err != nil {
		t.Fatalf("peers: read %s's identity: %v", in.Name, err)
	}
	return id
}

// Peer reads the instance's record of the peer instanceID from its
// database, as its own server does: what its status reads last recorded
// (status, last-seen time and clock skew) included. ok is false while it
// has no such record. The instance must be running, as for Identity.
func (in *Instance) Peer(t testing.TB, instanceID string) (model.Peer, bool) {
	t.Helper()
	p, err := in.openStore(t).Peers().Get(t.Context(), instanceID)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.Peer{}, false
	}
	if err != nil {
		t.Fatalf("peers: read %s's record of %s: %v", in.Name, instanceID, err)
	}
	return p, true
}

// HoldPeerProbe waits for the current scheduled probe to settle and leases
// its queue item until release or the shared cut deadline. The probe handler
// returns only after its peer status writes finish.
func (in *Instance) HoldPeerProbe(t testing.TB, deadline time.Time) func() {
	t.Helper()
	const key = "probe"
	const kind = federation.PeerProbeKind
	st := in.openStore(t)
	queue := st.WorkQueue()
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	var lease work.WorkItem
	var held bool
	for {
		// The app store's transaction guard also serializes the scheduler's
		// lease acquisition. LeaseKey alone could reclaim an expired item
		// while its old handler was still writing.
		err := st.Tx(ctx, func(ctx context.Context) error {
			item, err := queue.Get(ctx, kind, key)
			if err != nil || item.State != work.WorkPending {
				return err
			}
			lease, held, err = queue.LeaseKey(ctx, kind, key, work.WorkLease{
				Holder: "peer partition fixture", Now: time.Now(), Until: deadline,
			})
			return err
		})
		if err != nil {
			t.Fatalf("peers: hold %s's scheduled probe: %v", in.Name, err)
		}
		if held {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("peers: waiting for %s's scheduled probe to settle: %v", in.Name, ctx.Err())
		case <-tick.C:
		}
	}
	release := func() {
		t.Helper()
		if !held {
			return
		}
		// Testing cancels t.Context before running its cleanups.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		if err := queue.Release(ctx, kind, key, lease.Generation, time.Now()); err != nil {
			t.Errorf("peers: release %s's scheduled probe: %v", in.Name, err)
			return
		}
		held = false
	}
	t.Cleanup(release)
	return release
}

// SetPeerKey replaces the public key in the instance's record of the peer
// instanceID, as if the peer now signed with key: the instance then
// refuses the peer's requests and its answers. Restoring the peer's own
// key ends that. Only the key changes; status reads write the liveness
// columns alone, so they never write an old key back.
func (in *Instance) SetPeerKey(t testing.TB, instanceID string, key ed25519.PublicKey) {
	t.Helper()
	st := in.openStore(t)
	p, err := st.Peers().Get(t.Context(), instanceID)
	if err != nil {
		t.Fatalf("peers: read %s's record of %s: %v", in.Name, instanceID, err)
	}
	p.PublicKey = key
	if err := st.Peers().Put(t.Context(), p); err != nil {
		t.Fatalf("peers: write %s's record of %s: %v", in.Name, instanceID, err)
	}
}

// SetPeerDelivery configures the stored delivery topology without changing
// the production default. Pair a pull with pulled on the other instance.
func (in *Instance) SetPeerDelivery(t testing.TB, instanceID string, delivery model.Delivery) {
	t.Helper()
	if !model.KnownDelivery(delivery) {
		t.Fatalf("peers: unknown delivery %q", delivery)
	}
	st := in.openStore(t)
	p, err := st.Peers().Get(t.Context(), instanceID)
	if err != nil {
		t.Fatalf("peers: read %s's record of %s: %v", in.Name, instanceID, err)
	}
	p.Delivery = delivery
	if err := st.Peers().Put(t.Context(), p); err != nil {
		t.Fatalf("peers: write %s's delivery to %s: %v", in.Name, instanceID, err)
	}
}

// openStore returns the instance's metadata store, opened once with the
// configuration it runs with, its master key included, without migrating
// it.
func (in *Instance) openStore(t testing.TB) *appsql.Store {
	t.Helper()
	in.storeMu.Lock()
	defer in.storeMu.Unlock()
	if in.store != nil {
		return in.store
	}
	cfg, err := config.Load(config.LoadOptions{File: in.config})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := app.Keyring(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Not t's context: the handle outlives the call that opens it, until
	// Close.
	st, err := app.OpenStore(context.Background(), cfg, appsql.Options{SkipMigrate: true, Keyring: keys})
	if err != nil {
		t.Fatalf("peers: open %s's store: %v", in.Name, err)
	}
	in.store = st
	return st
}

func (in *Instance) closeStore() {
	in.storeMu.Lock()
	defer in.storeMu.Unlock()
	if in.store != nil {
		_ = in.store.Close()
		in.store = nil
	}
}

// LogPath is the file that receives the instance's standard output and
// error.
func (in *Instance) LogPath() string { return in.logPath }

// DoHeader is Do with request headers, such as a manifest's Content-Type
// or a registry client's Accept, returning the answer's headers too.
func (in *Instance) DoHeader(t testing.TB, method, path, body string, header http.Header) (int, http.Header, string) {
	t.Helper()
	return in.sendAs(t, AdminUser, in.AdminPassword, header, method, path, body)
}

// send sends a request through client to base, as user unless user is
// empty. A body without contentType is JSON under the REST APIs' prefixes
// and has no type elsewhere, where it is an artifact's content.
func (c *Cluster) send(client *http.Client, base, user, password, contentType, method, path, body string) (int, string, error) {
	header := http.Header{}
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}
	status, _, data, err := c.sendHeader(client, base, user, password, header, method, path, body)
	return status, data, err
}

func (c *Cluster) sendHeader(
	client *http.Client, base, user, password string, header http.Header, method, path, body string,
) (int, http.Header, string, error) {
	req, err := http.NewRequestWithContext(c.t.Context(), method, base+path, strings.NewReader(body))
	if err != nil {
		return 0, nil, "", err
	}
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if req.Header.Get("Content-Type") == "" && body != "" &&
		(strings.HasPrefix(path, "/artifactory/api/") || strings.HasPrefix(path, "/access/api/")) {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(data), err
}

// instanceConfig is the strict YAML the instance process loads with
// config.Load, as serve loads --config; only the keys a cluster sets.
type instanceConfig struct {
	Listen       string            `yaml:"listen"`
	BaseURL      string            `yaml:"base_url"`
	DataDir      string            `yaml:"data_dir"`
	MasterKey    string            `yaml:"master_key"`
	Database     map[string]string `yaml:"database"`
	Bootstrap    map[string]string `yaml:"bootstrap"`
	Log          map[string]string `yaml:"log"`
	Remote       map[string]any    `yaml:"remote"`
	Federation   map[string]string `yaml:"federation,omitempty"`
	GC           map[string]string `yaml:"gc,omitempty"`
	ColdBlob     map[string]string `yaml:"cold_blob,omitempty"`
	Distribution map[string]any    `yaml:"distribution,omitempty"`
	Webhooks     map[string]any    `yaml:"webhooks,omitempty"`
}

func (in *Instance) start(origins []string) error {
	var err error
	for range startAttempts {
		if err = in.startOnce(origins); !errors.Is(err, errPortTaken) {
			return err
		}
	}
	return err
}

var errPortTaken = errors.New("reserved port taken")

func (in *Instance) startOnce(origins []string) error {
	addr, err := reservePort()
	if err != nil {
		return err
	}
	in.addr, in.origins = addr, origins
	if err := in.writeConfig(); err != nil {
		return err
	}
	return in.launch()
}

// launch starts the instance's process over its current configuration and
// waits until it is ready. It reports errPortTaken when another process holds
// the port the configuration names.
func (in *Instance) launch() error {
	log, err := in.openLog()
	if err != nil {
		return err
	}
	done := make(chan struct{})
	stdin, kill, err := startProcess(log, in.instanceTest, in.config, done, &in.exit)
	if err != nil {
		return fmt.Errorf("%s: %w", in.Name, err)
	}
	in.stdin, in.done, in.kill = stdin, done, kill
	if err := in.awaitReady(); err != nil {
		in.stop()
		if strings.Contains(readLog(in.logPath), "address already in use") {
			in.exit = nil
			return errPortTaken
		}
		return fmt.Errorf("%s: %w; its log is %s", in.Name, err, in.logPath)
	}
	return nil
}

// writeConfig writes the configuration file the instance process loads
// and records its path in in.config.
func (in *Instance) writeConfig() error {
	database := map[string]string{"driver": string(SQLite)}
	if in.dsn != "" {
		database = map[string]string{"driver": string(Postgres), "dsn": in.dsn}
	}
	federation := map[string]string{}
	if in.probe > 0 {
		federation["peer_probe_interval"] = in.probe.String()
	}
	if in.retention > 0 {
		federation["outbox_retention"] = in.retention.String()
	}
	if in.allowance > 0 {
		federation["future_event_allowance"] = in.allowance.String()
	}
	gc := map[string]string{}
	if in.gcGrace > 0 {
		gc["grace_period"] = in.gcGrace.String()
	}
	var coldBlob map[string]string
	if in.coldStorage {
		coldBlob = map[string]string{"backend": "fs"}
	}
	data, err := yaml.Marshal(instanceConfig{
		Listen: in.addr, BaseURL: in.URL, DataDir: in.DataDir,
		MasterKey:    in.masterKey,
		Database:     database,
		Bootstrap:    map[string]string{"admin_password": in.AdminPassword},
		Log:          map[string]string{"level": "debug", "format": "text"},
		Remote:       map[string]any{"allowed_private_origins": in.origins},
		Federation:   federation,
		GC:           gc,
		ColdBlob:     coldBlob,
		Distribution: in.distribution,
		Webhooks:     in.webhooks,
	})
	if err != nil {
		return err
	}
	path := filepath.Join(in.work, "artifactweave.yaml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	in.config = path
	return nil
}

// distributionOf is instance i's distribution section from opts.
func distributionOf(opts Options, i int) map[string]any {
	if opts.Distribution == nil {
		return nil
	}
	return opts.Distribution(i)
}

// SetDistribution replaces the stopped instance's distribution section,
// which takes effect when Restart starts it again; nil leaves the section
// out. A running instance fails t, as it would not see the change.
func (in *Instance) SetDistribution(t testing.TB, settings map[string]any) {
	t.Helper()
	in.reconfigure(t, func() { in.distribution = settings })
}

// SetPeerProbeInterval replaces the stopped instance's
// federation.peer_probe_interval, which takes effect when Restart starts it
// again; zero leaves the key out, so the default applies. A running
// instance fails t, as it would not see the change.
func (in *Instance) SetPeerProbeInterval(t testing.TB, interval time.Duration) {
	t.Helper()
	in.reconfigure(t, func() { in.probe = interval })
}

// reconfigure applies change to the stopped instance's settings and writes
// its configuration again.
func (in *Instance) reconfigure(t testing.TB, change func()) {
	t.Helper()
	select {
	case <-in.done:
	default:
		t.Fatalf("peers: %s is still running; stop it before changing its configuration", in.Name)
	}
	change()
	if err := in.writeConfig(); err != nil {
		t.Fatalf("peers: write %s's configuration: %v", in.Name, err)
	}
}

func (in *Instance) openLog() (*os.File, error) {
	dir := os.Getenv(ProcessLogDirEnv)
	if dir == "" {
		dir = in.work
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	pattern := logName.ReplaceAllString(in.cluster.t.Name(), "_") + "-" + in.Name + "-*.log"
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	in.logPath = f.Name()
	in.logPaths = append(in.logPaths, f.Name())
	return f, nil
}

func readLog(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}

// proxyThroughEgress makes the instance's egress its platform default
// proxy, which its remote, push and peer clients all take. Cut relies on
// it: an instance that reached the others directly would cross every cut.
// A scenario that adds a proxy must not make it a platform default too, nor
// set a remote's disableProxy, or that traffic would bypass the egress.
func (in *Instance) proxyThroughEgress(t *testing.T) {
	t.Helper()
	host, port, err := net.SplitHostPort(in.egress.addr)
	if err != nil {
		t.Fatal(err)
	}
	descriptor := fmt.Sprintf("proxies:\n  %s:\n    host: %s\n    port: %s\n    platformDefault: true\n", EgressProxy, host, port)
	status, body, err := retryAdmission(t.Logf, time.Second, func() (int, string, error) {
		return in.cluster.send(in.cluster.client, in.URL, AdminUser, in.AdminPassword, "application/yaml",
			http.MethodPatch, "/artifactory/api/system/configuration", descriptor)
	})
	if err != nil || status != http.StatusOK {
		t.Fatalf("peers: make %s's egress its platform default proxy: %d %s (%v)", in.Name, status, body, err)
	}
}

// admissionAttempts bounds retryAdmission. A server that keeps refusing is
// a failure of admission, not a slow moment, and must still fail the test.
const admissionAttempts = 3

// retryAdmission sends a cluster's own setup request again, after pause,
// while the server answers that it could not admit it: the 503 with
// Retry-After: 1 of a request budget charge that missed api.budget_timeout,
// which a loaded host causes on PostgreSQL (#2744). That refusal comes
// before the handler, so nothing ran and sending again is safe; any other
// answer, another 503 included, is returned at once.
//
// Only setup uses it. A scenario's request must see the refusal, and each
// retry is logged, so that admission getting slower stays visible.
func retryAdmission(
	logf func(string, ...any), pause time.Duration, send func() (int, string, error),
) (status int, body string, err error) {
	for attempt := 1; ; attempt++ {
		status, body, err = send()
		refused := err == nil && status == http.StatusServiceUnavailable &&
			strings.Contains(body, "API admission is temporarily unavailable")
		if !refused || attempt == admissionAttempts {
			return status, body, err
		}
		logf("peers: admission refused a setup request, attempt %d of %d", attempt, admissionAttempts)
		time.Sleep(pause)
	}
}

func (in *Instance) awaitReady() error {
	deadline := time.Now().Add(readyTimeout)
	for time.Now().Before(deadline) {
		select {
		case <-in.done:
			return fmt.Errorf("exited before it was ready: %v", in.exit)
		default:
		}
		if in.ready() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("not ready after %s", readyTimeout)
}

func (in *Instance) ready() bool {
	// The port reservation is released before the child binds. Another
	// scenario can claim that port while the child starts. Wait for this
	// child's listener before sending any request and use the public probe
	// so readiness never contributes to the admin login failure counter.
	if !strings.Contains(readLog(in.logPath), `msg="artifactweave listening" logger=artifactweave addr=`+in.addr+" ") {
		return false
	}
	// Probe the listener directly. The ingress starts after the whole
	// cluster is ready.
	status, body, err := in.cluster.send(in.cluster.client, "http://"+in.addr, "", "", "",
		http.MethodGet, "/router/api/v1/system/readiness", "")
	return err == nil && status == http.StatusOK && strings.TrimSpace(body) == `{"code":"OK"}`
}

// stop closes the instance's standard input, which ends its serve as a
// signal would, and waits for it to exit.
func (in *Instance) stop() {
	if in.stdin == nil {
		return
	}
	_ = in.stdin.Close()
	select {
	case <-in.done:
	case <-time.After(stopTimeout):
		in.kill()
		<-in.done
	}
}

// reservePort returns a loopback address that was free a moment ago. The
// instance binds it itself, as serve binds its listen address, so another
// process can take it in between; start then retries with another port.
func reservePort() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := ln.Addr().String()
	return addr, ln.Close()
}

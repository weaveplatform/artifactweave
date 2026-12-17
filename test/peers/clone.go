package peers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// CloneTest is the test an `instance clone` process runs: the test binary
// that calls Clone must declare it, calling RunClone.
//
//	func TestAccPeerClone(t *testing.T) { peers.RunClone(t) }
const CloneTest = "TestAccPeerClone"

// cloneConfigEnv hands a clone process the copy's configuration file and
// cloneOptionsEnv the command's flags, as JSON app.CloneOptions.
const (
	cloneConfigEnv  = "ARTIFACTWEAVE_PEER_CLONE_CONFIG"
	cloneOptionsEnv = "ARTIFACTWEAVE_PEER_CLONE_OPTIONS"
)

// cloneTimeout bounds one clone run: a migration check, the token
// signing key's generation and one transaction.
const cloneTimeout = 2 * time.Minute

// RunClone is the body of CloneTest. In the scenario's own process it
// returns at once. In a clone process it loads the copy's configuration as
// RunInstance does and runs what `artifactweave instance clone` runs, with
// its report on standard output; a refusal fails the test, so the process
// exits 1 with the message in its output, as the command does.
func RunClone(t *testing.T) {
	path := os.Getenv(cloneConfigEnv)
	if path == "" {
		return
	}
	cfg, err := config.Load(config.LoadOptions{File: path})
	if err != nil {
		t.Fatal(err)
	}
	var o app.CloneOptions
	if err := json.Unmarshal([]byte(os.Getenv(cloneOptionsEnv)), &o); err != nil {
		t.Fatal(err)
	}
	if err := app.CloneInstance(context.Background(), cfg, o, os.Stdout); err != nil {
		t.Fatal(err)
	}
}

// RestoreClone restores b, instance i's backup, as a new stopped instance
// with an ingress, base URL and egress of its own, which the others' egresses
// route to; nothing pairs it. Run Clone on it, then StartRestored.
func (c *Cluster) RestoreClone(i int, b Backup) *Instance {
	c.t.Helper()
	src := c.instance(i)
	if b.source != src {
		c.t.Fatalf("peers: backup does not belong to %s", src.Name)
	}
	work, err := os.MkdirTemp(filepath.Dir(src.work), src.Name+"-clone-")
	if err != nil {
		c.t.Fatal(err)
	}
	done := make(chan struct{})
	close(done)
	in := &Instance{
		Name: filepath.Base(work), work: work, cluster: c, original: src,
		instanceTest: src.instanceTest, AdminPassword: src.AdminPassword, masterKey: src.masterKey,
		probe: src.probe, retention: src.retention, allowance: src.allowance, gcGrace: src.gcGrace,
		coldStorage: src.coldStorage, distribution: src.distribution,
		ingress: listenRelay(c.t), egress: listenRelay(c.t), done: done,
	}
	in.serveHTTPS(c.t)
	index := len(c.Instances)
	c.routeMu.Lock()
	c.ingresses[in.secure.Listener.Addr().String()] = index
	c.ingresses[in.ingress.addr] = index
	c.routeMu.Unlock()
	proxied := c.client.Transport.(*http.Transport).Clone() //nolint:forcetypeassert // Start built it
	proxied.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: in.egress.addr})
	proxied.DisableKeepAlives = true
	in.via = &http.Client{Transport: proxied, Timeout: time.Minute}
	c.restoreData(in, b)
	c.Instances = append(c.Instances, in)
	if in.addr, err = reservePort(); err != nil {
		c.t.Fatal(err)
	}
	in.origins = c.originsFrom(index)
	if err := in.writeConfig(); err != nil {
		c.t.Fatal(err)
	}
	return in
}

// Clone runs `artifactweave instance clone` with o over the stopped copy's
// configuration, in a process of its own, and returns its output; a
// refusal is an error.
func (in *Instance) Clone(t testing.TB, o app.CloneOptions) (string, error) {
	t.Helper()
	opts, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), cloneTimeout)
	defer cancel()
	cmd, collect, err := TestCommand(ctx, CloneTest, cloneConfigEnv+"="+in.config, cloneOptionsEnv+"="+string(opts))
	if err != nil {
		t.Fatal(err)
	}
	out, runErr := cmd.CombinedOutput()
	if err := collect(); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) {
		t.Fatalf("peers: run instance clone on %s: %v", in.Name, runErr)
	}
	return string(out), runErr
}

// StartClone restores b, instance i's backup, as RestoreClone does, runs
// `artifactweave instance clone --from <i's id> --base-url <its own URL>`
// and starts it.
func (c *Cluster) StartClone(i int, b Backup) *Instance {
	c.t.Helper()
	from := c.instance(i).Identity(c.t).InstanceID
	in := c.RestoreClone(i, b)
	if out, err := in.Clone(c.t, app.CloneOptions{From: from, BaseURL: in.URL}); err != nil {
		c.t.Fatalf("peers: instance clone on %s: %v\n%s", in.Name, err, out)
	}
	c.StartRestored(in)
	return in
}

// StartRestored starts a copy RestoreClone made, with its own egress as
// its platform default proxy in place of the original's that the backup
// holds.
func (c *Cluster) StartRestored(in *Instance) {
	c.t.Helper()
	if err := in.start(in.origins); err != nil {
		c.t.Fatal(err)
	}
	in.ingress.serveIngress(in.addr)
	in.egress.serveEgress(c.route)
	in.proxyThroughEgress(c.t)
	in.holdBundleEvents(c.t)
}

// Reach lets stopped instance i's server reach every instance the cluster
// now has, the copies RestoreClone added included: they are not among the
// private origins its configuration allowed when it started. Restart(i)
// starts it with them.
func (c *Cluster) Reach(i int) {
	c.t.Helper()
	in := c.instance(i)
	in.reconfigure(c.t, func() { in.origins = c.originsFrom(i) })
}

// HoldLease takes the lease name on the stopped instance's database for a
// holder that is not the instance, as a process still running on it would,
// and returns its release.
func (in *Instance) HoldLease(t testing.TB, name string) func() {
	t.Helper()
	st := in.openStore(t)
	defer in.closeStore()
	now := time.Now()
	if ok, err := st.Leases().Acquire(t.Context(), work.Lease{Name: name, Holder: "another-process", Expires: now.Add(time.Hour)}, now); err != nil || !ok {
		t.Fatalf("peers: hold lease %s on %s: %v %v", name, in.Name, ok, err)
	}
	return func() {
		t.Helper()
		st := in.openStore(t)
		defer in.closeStore()
		if err := st.Leases().Release(t.Context(), name, "another-process"); err != nil {
			t.Fatalf("peers: release lease %s on %s: %v", name, in.Name, err)
		}
	}
}

// CloseStore closes the scenario's handle on the instance's database, so a
// check of the database's bytes sees only what the instance wrote.
func (in *Instance) CloseStore() { in.closeStore() }

// route is the instance index an egress carries a connection for addr to.
func (c *Cluster) route(addr string) (int, bool) {
	c.routeMu.RLock()
	defer c.routeMu.RUnlock()
	i, ok := c.ingresses[addr]
	return i, ok
}

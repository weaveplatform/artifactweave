package peers

import (
	"net"
	"net/http"
	"testing"
)

// An instance that restarts after another process took its port must come
// back at its own base URL, with its data, and not lead callers to that
// process.
func TestAccPeerRestartSurvivesATakenPort(t *testing.T) {
	t.Parallel()
	c := Start(t, Options{Instances: 1})
	in := c.Instances[0]
	id, old := in.Identity(t).InstanceID, in.addr
	c.Stop(0)
	// A bind that fails means that another scenario already holds the port,
	// which is the same case.
	if taken, err := net.Listen("tcp", old); err == nil {
		t.Cleanup(func() { _ = taken.Close() })
	}
	c.Restart(0)
	if in.addr == old {
		t.Fatalf("the instance says it listens on %s, which another listener holds", old)
	}
	if got := in.Identity(t).InstanceID; got != id {
		t.Fatalf("instance id %s after the restart, want %s", got, id)
	}
	status, body, err := c.send(c.client, in.URL, AdminUser, in.AdminPassword, "", http.MethodGet, "/artifactory/api/system/ping", "")
	if err != nil || status != http.StatusOK || body != "OK" {
		t.Fatalf("ping through the base URL: status %d, body %q, error %v", status, body, err)
	}
}

package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// A live application listener can belong to a different PID. A connection
// without matching established endpoints and PID must carry no request bytes.
func TestAccFederationHTTPSBackendOwnership(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer server.Close()
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := verifiedConnection(t.Context(), os.Getpid(), u.Host)
	if err != nil {
		t.Fatal(err)
	}
	if conn.RemoteAddr().String() != u.Host {
		t.Fatal("wrong backend")
	}
	conn.Close()
	if conn, err := verifiedConnection(context.Background(), os.Getppid(), u.Host); err == nil {
		conn.Close()
		t.Fatal("accepted a different PID " + strconv.Itoa(os.Getppid()))
	}
	if hits.Load() != 0 {
		t.Fatal("ownership probe sent a request")
	}
}

func TestUnitFederationHTTPSReadback(t *testing.T) {
	t.Setenv("TF_VAR_name_prefix", "tf-fed")
	f := federationRun{members: []member{{"https://127.0.0.1:1", "fixture-token-1"}, {"https://127.0.0.1:2", "fixture-token-2"}, {"https://127.0.0.1:3", "fixture-token-3"}}}
	const good = `{"rclass":"federated","packageType":"terraform","terraformType":"MODULE","description":"Three-member federation revision 1","members":[{"url":"https://127.0.0.1:1/artifactory/tf-fed-terraform-module","enabled":true},{"url":"https://127.0.0.1:2/artifactory/tf-fed-terraform-module","enabled":true},{"url":"https://127.0.0.1:3/artifactory/tf-fed-terraform-module","enabled":"true"}]}`
	if matched, err := f.matches([]byte(good), "terraform_module", 1); !matched || err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		from, to string
		secret   bool
	}{{"https://", "http://", false}, {":2/", ":3/", false}, {"MODULE", "PROVIDER", false}, {"revision 1", "revision 2", false}, {`"enabled":true`, `"enabled":false`, false}, {`"enabled":true`, `"access_token":"x","enabled":true`, true}, {"revision 1", "fixture-token-1", true}} {
		matched, err := f.matches([]byte(strings.Replace(good, c.from, c.to, 1)), "terraform_module", 1)
		if matched || (err != nil) != c.secret {
			t.Fatalf("readback accepted an invalid member or mishandled a disclosure: %v", err)
		}
	}
}

func TestUnitFederationHTTPSFrontRequiresOwnedInputs(t *testing.T) {
	work := t.TempDir()
	marker := filepath.Join(work, "https.ready")
	owner := strconv.Itoa(os.Getpid())
	if err := httpsForward(work, "0", "127.0.0.1:1", "1", marker); err == nil {
		t.Fatal("accepted missing owner PID")
	}
	if err := httpsForward(work, owner, "::1", "1", marker); err == nil {
		t.Fatal("accepted non-fixture backend")
	}
	if err := httpsForward(work, owner, "127.0.0.1:1", "1", marker); err == nil {
		t.Fatal("started without a server certificate")
	}
	if err := fixtureCertificate(work); err != nil {
		t.Fatal(err)
	}
	if err := httpsForward(work, owner, "127.0.0.1:1", "0", marker); err == nil {
		t.Fatal("accepted an invalid published port")
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	if err := httpsForward(work, owner, l.Addr().String(), port, marker); err == nil {
		t.Fatal("silently changed an occupied advertised port")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("published readiness without a listener")
	}
	saveProofFixture(t, marker, "active frontend")
	if err := httpsForward(work, owner, "127.0.0.1:1", port, marker); err == nil {
		t.Fatal("replaced an existing frontend marker")
	}
}

package main

import (
	"bytes"
	"context"
	"errors"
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

func TestUnitFixturePortRange(t *testing.T) {
	// Linux reports one tab-separated line, macOS one value per line.
	for _, text := range []string{"32768\t60999\n", "49152\n65535\n"} {
		if _, _, err := parsePortRange(text); err != nil {
			t.Fatalf("%q: %v", text, err)
		}
	}
	for _, text := range []string{"", "32768", "1 2 3", "low 60999", "32768 high", "0 60999", "60999 32768", "32768 65536"} {
		if _, _, err := parsePortRange(text); err == nil {
			t.Fatalf("accepted range %q", text)
		}
	}
	for _, c := range []struct{ first, last, low, high int }{
		{32768, 60999, 10000, 32767},
		{49152, 65535, 10000, 49151},
		// Too little room below the range: publish above it.
		{10500, 40000, 40001, 65535},
		{1024, 65535, 0, 0},
	} {
		low, high, err := fixtureWindow(c.first, c.last)
		if low != c.low || high != c.high || (err != nil) != (c.low == 0) {
			t.Fatalf("window outside %d-%d = %d-%d, %v", c.first, c.last, low, high, err)
		}
	}
}

func TestUnitFixturePortsRefuseUnusableRequests(t *testing.T) {
	var out bytes.Buffer
	for _, count := range []string{"", "0", "-1", "two"} {
		if err := run([]string{"ports", count}, &out, nil); err == nil || out.Len() != 0 {
			t.Fatalf("accepted port count %q: %q", count, &out)
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	// A window whose only port is bound, or reserved by the caller, must end
	// in an error and never in that port.
	if ports, err := pickPorts(port, port, 1, map[string]bool{}); err == nil {
		t.Fatalf("selected a bound port: %v", ports)
	}
	if ports, err := pickPorts(port+1, port+1, 1, map[string]bool{strconv.Itoa(port + 1): true}); err == nil {
		t.Fatalf("selected a reserved port: %v", ports)
	}
	unreadable := errors.New("range unreadable")
	// fixtureWindow never returns fewer than fixturePortWindow ports, so the
	// only way to exhaust one in a test is to reserve every port in it.
	reserved := make([]string, 0, fixturePortWindow)
	for p := fixturePortFloor; p < fixturePortFloor+fixturePortWindow; p++ {
		reserved = append(reserved, strconv.Itoa(p))
	}
	for name, c := range map[string]struct {
		ephemeral func() (int, int, error)
		reserved  []string
	}{
		"unreadable range":  {func() (int, int, error) { return 0, 0, unreadable }, nil},
		"no window":         {func() (int, int, error) { return 1024, 65535, nil }, nil},
		"window all in use": {func() (int, int, error) { return fixturePortFloor + fixturePortWindow, 65535, nil }, reserved},
	} {
		out.Reset()
		if err := fixturePorts(&out, "1", c.reserved, c.ephemeral); err == nil || out.Len() != 0 {
			t.Fatalf("%s: published %q, %v", name, &out, err)
		}
	}
	if err := run([]string{"origins", "18081", "port", "18083"}, &out, nil); err == nil || out.Len() != 0 {
		t.Fatalf("accepted an origin port that is not a number: %q", &out)
	}
}

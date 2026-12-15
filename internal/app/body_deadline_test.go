package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/apilimit"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

const (
	shortBodyTimeout = 200 * time.Millisecond
	bodySink         = "/artifactory/api/system/usage"
	deadlinePassword = "body-deadline-test"
)

type bodySite struct {
	backend string
	addr    string
	cfg     RouterConfig
}

func bodySites(t *testing.T, permits int) []bodySite {
	t.Helper()
	var sites []bodySite
	for _, backend := range []string{"sqlite", "postgres"} {
		cfg := testConfig(t)
		cfg.Bootstrap.AdminPassword = deadlinePassword
		if backend == "postgres" {
			cfg.Database.Driver, cfg.Database.DSN = backend, sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
		}
		rt, _ := cleanupRuntime(t, cfg)
		if permits > 0 {
			cfg.API.MaxConcurrent, cfg.API.ExpensiveConcurrent, cfg.API.ExpensivePrincipalConcurrent = permits, permits, permits
		}
		limits, err := apilimit.New(rt.Store, cfg.API, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []repo.Config{
			{Key: "deadline-files", PackageType: repo.Generic},
			{Key: "deadline-lfs", PackageType: repo.GitLFS},
			{Key: "deadline-go", PackageType: repo.Go},
			{Key: "deadline-docker", PackageType: repo.Docker},
			{Key: "deadline-npm", PackageType: repo.NPM},
		} {
			c.Class = repo.Local
			if err := rt.Store.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
				t.Fatal(err)
			}
		}
		router := RouterConfig{
			BodyTimeout: shortBodyTimeout, Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Access: rt.modules.access.API(),
			Configuration: rt.modules.configuration.API(), Releases: rt.modules.releases, Tokens: rt.Tokens, Work: rt.Work,
			RequestLimits: limits, Logger: slog.New(slog.DiscardHandler),
		}
		sites = append(sites, bodySite{backend, bodyServer(t, router), router})
	}
	return sites
}

func bodyServer(t *testing.T, cfg RouterConfig) string {
	t.Helper()
	s := httptest.NewServer(NewRouter(cfg))
	t.Cleanup(s.Close)
	return s.Listener.Addr().String()
}

type bodyConn struct {
	net.Conn
	reader *bufio.Reader
}

func bodyDial(t *testing.T, addr string) bodyConn {
	t.Helper()
	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return bodyConn{conn, bufio.NewReader(conn)}
}

func (c bodyConn) headers(t *testing.T, method, path, media string, length int, expectContinue bool) {
	t.Helper()
	header := http.Header{}
	header.Set("Content-Type", media)
	header.Set("Content-Length", fmt.Sprint(length))
	if path != bodySink && path != "/artifactory/api/system/ping" {
		header.Set("Authorization", basic("admin", deadlinePassword)["Authorization"])
	}
	if expectContinue {
		header.Set("Expect", "100-continue")
	}
	if _, err := fmt.Fprintf(c, "%s %s HTTP/1.1\r\nHost: localhost\r\n", method, path); err != nil {
		t.Fatal(err)
	}
	if err := header.Write(c); err != nil {
		t.Fatal(err)
	}
	c.write(t, "\r\n")
}

func (c bodyConn) send(t *testing.T, method, path, media, data string, partial bool) {
	t.Helper()
	c.headers(t, method, path, media, len(data), partial)
	if partial {
		// Go sends Continue on the first read. The permit has been taken
		// and the handler has reached its body before we withhold the rest.
		c.expect(t, http.StatusContinue)
		data = data[:len(data)/2]
	}
	c.write(t, data)
}

func (c bodyConn) write(t *testing.T, data string) {
	t.Helper()
	if _, err := io.WriteString(c, data); err != nil {
		t.Fatal(err)
	}
}

func (c bodyConn) expect(t *testing.T, status int) string {
	t.Helper()
	_, body := c.response(t, status)
	return body
}

func (c bodyConn) response(t *testing.T, status int) (http.Header, string) {
	t.Helper()
	res, err := http.ReadResponse(c.reader, nil)
	if err != nil {
		t.Fatalf("reading response, want %d: %v", status, err)
	}
	data, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != status {
		t.Fatalf("status %d, want %d: %s", res.StatusCode, status, data)
	}
	if status == http.StatusRequestTimeout && !res.Close {
		t.Fatal("timeout response left connection reusable")
	}
	return res.Header, string(data)
}

func (c bodyConn) timeout(t *testing.T, after time.Duration) {
	t.Helper()
	raw := c.expect(t, http.StatusRequestTimeout)
	var reply struct{ Errors []struct{ Message string } }
	if err := json.Unmarshal([]byte(raw), &reply); err != nil || len(reply.Errors) != 1 || reply.Errors[0].Message != "request body was not received within "+after.String() {
		t.Fatalf("unexpected timeout response: %s", raw)
	}
	if _, err := c.reader.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("connection did not close after 408: %v", err)
	}
}

func sinkTimeout(t *testing.T, addr string) {
	t.Helper()
	c := bodyDial(t, addr)
	c.send(t, "POST", bodySink, "application/json", "{}", true)
	c.timeout(t, shortBodyTimeout)
}

func TestAccStalledBodyIsEnded(t *testing.T) {
	t.Parallel()
	sites := bodySites(t, 0)
	for _, tc := range []struct {
		name, method, path, media, body string
		status                          int
	}{
		{"generated", "PUT", "/artifactory/api/repositories/test", "application/json", `{"rclass":"local"}`, 408},
		{"descriptor", "PATCH", "/artifactory/api/system/configuration", "application/yaml", "key: value", 408},
		{"sink", "POST", bodySink, "application/json", "{}", 408},
		{"aql", "POST", "/artifactory/api/search/aql", "text/plain", "items.find({})", 400},
		{"gitlfs_batch", "POST", "/artifactory/api/lfs/deadline-lfs/objects/batch", "application/vnd.git-lfs+json", `{"operation":"upload"}`, 400},
		{"import", "POST", artImportRoute, "application/octet-stream", "archive content", 408},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, site := range sites {
				t.Run(site.backend, func(t *testing.T) {
					c := bodyDial(t, site.addr)
					// No Expect handshake here. Go handles unread data differently
					// when a client asks for 100 Continue.
					c.headers(t, tc.method, tc.path, tc.media, len(tc.body), false)
					c.write(t, tc.body[:len(tc.body)/2])
					if tc.status == 408 {
						c.timeout(t, shortBodyTimeout)
					} else {
						c.expect(t, tc.status)
					}
				})
			}
		})
	}
}

func TestAccSinkAndDescriptorKeepTheirOtherAnswers(t *testing.T) {
	for _, site := range bodySites(t, 0) {
		t.Run(site.backend, func(t *testing.T) {
			addr := site.addr
			c := bodyDial(t, addr)
			c.send(t, "POST", bodySink, "application/json", "{}", false)
			c.expect(t, 200)
			// Oversized declared bodies are refused before Continue, so no
			// client should need to finish writing into a closed connection.
			c.write(t, "POST "+bodySink+" HTTP/1.1\r\nHost: localhost\r\nContent-Length: 1048577\r\nExpect: 100-continue\r\n\r\n")
			c.expect(t, 413)
			c = bodyDial(t, addr)
			c.send(t, "PATCH", "/artifactory/api/system/configuration", "application/yaml", "key: value", true)
			if err := c.Conn.(*net.TCPConn).CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if got := c.expect(t, 400); !strings.Contains(got, "Cannot read the request body") {
				t.Fatal(got)
			}
		})
	}
}

func TestAccStalledBodyFreesItsPermit(t *testing.T) {
	t.Parallel()
	sites := bodySites(t, 1)
	for _, tc := range []struct {
		name   string
		d      time.Duration
		status int
	}{{"held", 0, 429}, {"freed", shortBodyTimeout, 200}} {
		t.Run(tc.name, func(t *testing.T) {
			for _, site := range sites {
				t.Run(site.backend, func(t *testing.T) {
					cfg := site.cfg
					cfg.BodyTimeout = tc.d
					addr := site.addr
					if tc.d == 0 {
						addr = bodyServer(t, cfg)
					}
					one := bodyDial(t, addr)
					one.send(t, "POST", bodySink, "application/json", "{}", true)
					if tc.d > 0 {
						one.timeout(t, tc.d)
					}
					two := bodyDial(t, addr)
					two.send(t, "GET", "/artifactory/api/repositories", "application/json", "", false)
					if got := two.expect(t, tc.status); tc.d == 0 {
						if !strings.Contains(got, "API concurrent work limit exceeded") {
							t.Fatal(got)
						}
						one.write(t, "}")
						one.expect(t, 200)
						two.send(t, "GET", "/artifactory/api/repositories", "application/json", "", false)
						two.expect(t, 200)
					}
				})
			}
		})
	}
}

type bodyRepoGate struct {
	RouterStore
	entered chan struct{}
	release chan struct{}
}

func (g *bodyRepoGate) Repos() artport.RepoStore {
	return bodyRepoPage{g.RouterStore.Repos(), g}
}

type bodyRepoPage struct {
	artport.RepoStore
	gate *bodyRepoGate
}

func (r bodyRepoPage) Page(ctx context.Context, listing artport.RepoListing) (artport.RepoPage, error) {
	select {
	case r.gate.entered <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return artport.RepoPage{}, ctx.Err()
	case <-r.gate.release:
		return r.RepoStore.Page(ctx, listing)
	}
}

func TestAccBodyDeadlineLeavesTheConnectionUsable(t *testing.T) {
	t.Parallel()
	for _, site := range bodySites(t, 0) {
		t.Run(site.backend, func(t *testing.T) {
			gate := &bodyRepoGate{site.cfg.Store, make(chan struct{}, 1), make(chan struct{})}
			cfg := site.cfg
			cfg.Store = gate
			addr := bodyServer(t, cfg)
			release := sync.OnceFunc(func() { close(gate.release) })
			defer release()
			c := bodyDial(t, addr)
			c.send(t, "POST", bodySink, "application/json", "{}", false)
			c.expect(t, 200)
			c.send(t, "GET", "/artifactory/api/repositories", "application/json", "", false)
			select {
			case <-gate.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("repository listing did not reach the store")
			}
			sinkTimeout(t, addr)
			release()
			c.expect(t, 200)
			c.send(t, "GET", "/artifactory/api/system/ping", "text/plain", "", false)
			c.expect(t, 200)
		})
	}
}

func TestAccBodyDeadlineOff(t *testing.T) {
	t.Parallel()
	for _, site := range bodySites(t, 0) {
		t.Run(site.backend, func(t *testing.T) {
			cfg := site.cfg
			cfg.BodyTimeout = 0
			off := bodyDial(t, bodyServer(t, cfg))
			off.send(t, "POST", bodySink, "application/json", "{}", true)
			sinkTimeout(t, site.addr)
			off.write(t, "}")
			off.expect(t, 200)
		})
	}
}

func TestAccStreamingUploadOutlivesTheBodyDeadline(t *testing.T) {
	t.Parallel()
	sites := bodySites(t, 0)
	const content = "complete binary payload"
	const binary = "application/octet-stream"
	const files = "/artifactory/deadline-files/release.bin"
	const modPath = "/artifactory/api/go/deadline-go/example.org/demo/@v/v1.0.0.mod"
	const mod = "module example.org/demo\n"
	const docker = "/v2/deadline-docker/app/blobs/"
	const npm = "/artifactory/api/npm/deadline-npm/example"
	oid := sha256Hex(content)
	lfs := "/artifactory/api/lfs/deadline-lfs/objects/" + oid
	for _, tc := range []struct {
		name, upload, media, body, download, stored string
		status                                      int
	}{
		{"deploy", files, binary, content, files, content, 201},
		// A lone .mod is stored immediately. Use the item endpoint because
		// the Go proxy serves only complete module versions.
		{"package_deploy", modPath, binary, mod, "/artifactory/deadline-go/example.org/demo/@v/v1.0.0.mod", mod, 201},
		{"docker_chunk", docker + "uploads/", binary, content, docker + "sha256:" + oid, content, 201},
		{"gitlfs_upload", fmt.Sprintf("%s?size=%d", lfs, len(content)), binary, content, lfs, content, 200},
		{"npm_publish", npm, "application/json", support.NPMPublishBody("example", "1.0.0"), npm + "/-/example-1.0.0.tgz", string(support.NPMTarballOf("example", "1.0.0")), 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, site := range sites {
				t.Run(site.backend, func(t *testing.T) {
					c := bodyDial(t, site.addr)
					path := tc.upload
					if tc.name == "docker_chunk" {
						c.send(t, "POST", path, binary, "", false)
						headers, _ := c.response(t, 202)
						id := headers.Get("Docker-Upload-UUID")
						if id == "" {
							t.Fatal("missing Docker upload session")
						}
						path += id + "?digest=sha256:" + oid
					}
					c.send(t, "PUT", path, tc.media, tc.body, true)
					// The upload handler started reading first. Synchronize
					// on an actual timeout without asserting elapsed time.
					sinkTimeout(t, site.addr)
					c.write(t, tc.body[len(tc.body)/2:])
					c.expect(t, tc.status)
					c.send(t, "GET", tc.download, binary, "", false)
					if got := c.expect(t, 200); got != tc.stored {
						t.Fatalf("readback: got %d bytes, want all %d original bytes", len(got), len(tc.stored))
					}
				})
			}
		})
	}
}

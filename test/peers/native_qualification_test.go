package peers_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	"github.com/weaveplatform/artifactweave/test/clienttest"
	"github.com/weaveplatform/artifactweave/test/peers"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

func TestAccPeerClientsSQLite(t *testing.T)   { t.Parallel(); testPeerClients(t, peers.SQLite) }
func TestAccPeerClientsPostgres(t *testing.T) { t.Parallel(); testPeerClients(t, peers.Postgres) }

func testPeerClients(t *testing.T, driver peers.Driver) {
	if runtime.GOOS != "linux" {
		t.Skip("pinned client containers require Linux host networking")
	}
	for _, key := range []string{"ARTIFACTWEAVE_NODE_IMAGE", "ARTIFACTWEAVE_MAVEN_IMAGE", "ARTIFACTWEAVE_MAVEN_TOOLS", "ARTIFACTWEAVE_JF_BIN", "ARTIFACTWEAVE_CRANE_BIN"} {
		if os.Getenv(key) == "" {
			if os.Getenv("CI") != "" || os.Getenv("ARTIFACTWEAVE_REQUIRE_DOCKER") == "1" {
				t.Fatalf("required peer client prerequisite missing: %s", key)
			}
			t.Skip("configure pinned native clients to run this scenario")
		}
	}
	cluster, all := federation(t, driver)
	for _, format := range []string{"generic", "npm", "maven", "docker"} {
		federate(t, all, "native-"+format, format)
	}
	root := repopath.Root(t)
	for i, origin := range all {
		t.Run(origin.Name, func(t *testing.T) {
			// Output may mention configured credentials. Redact before publishing any
			// diagnostic; exit codes still distinguish launch failures from refusals.
			run := func(cmd *exec.Cmd, wantSuccess bool) string {
				t.Helper()
				out, err := cmd.CombinedOutput()
				text := string(out)
				for _, in := range all {
					text = strings.ReplaceAll(text, in.AdminPassword, "[redacted]")
					text = strings.ReplaceAll(text, base64.StdEncoding.EncodeToString([]byte("admin:"+in.AdminPassword)), "[redacted]")
				}
				if wantSuccess && err != nil {
					t.Fatalf("native client failed: %v\n%s", err, text)
				}
				if !wantSuccess {
					if _, ok := err.(*exec.ExitError); !ok {
						t.Fatalf("expected client refusal, got %v\n%s", err, text)
					}
				}
				return text
			}
			write := func(dir, name, body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// JFrog CLI writes and reads a generic artifact from every origin.
			dir := t.TempDir()
			home := t.TempDir()
			if err := os.Mkdir(filepath.Join(home, "tmp"), 0o700); err != nil {
				t.Fatal(err)
			}
			write(dir, "payload.txt", "native payload "+origin.Name)
			jf := func(in *peers.Instance, args ...string) *exec.Cmd {
				return clienttest.JF(t.Context(), dir, home, "", nil, append(args, "--url="+in.HTTPURL+"/artifactory", "--user=admin", "--password="+in.AdminPassword))
			}
			path := fmt.Sprintf("native-generic/origin%d/payload.txt", i)
			run(jf(origin, "rt", "upload", "payload.txt", path, "--flat=true"), true)
			awaitFile(t, all, path, "native payload "+origin.Name)
			for j, in := range all {
				name := fmt.Sprintf("download%d.txt", j)
				run(jf(in, "rt", "download", path, name, "--flat=true"), true)
				data, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil || string(data) != "native payload "+origin.Name {
					t.Fatal("JF download content differs")
				}
			}
			run(jf(origin, "rt", "set-props", path, "qualified="+origin.Name), true)
			for _, in := range all {
				eventually(t, in, "native property", func() (bool, string) {
					got := properties(t, in, path)["qualified"]
					return slices.Equal(got, []string{origin.Name}), fmt.Sprint(got)
				})
			}
			run(jf(origin, "rt", "delete", path, "--quiet=true"), true)
			awaitFile(t, all, path, "")

			// npm publishes from each origin; each consumer starts without a
			// cache and verifies the downloaded tarball's exact bytes.
			name := fmt.Sprintf("peer-origin-%d", i)
			tarball := support.NPMTarballOf(name, "1.0.0")
			if err := os.WriteFile(filepath.Join(dir, "package.tgz"), tarball, 0o600); err != nil {
				t.Fatal(err)
			}
			configureNPM := func(dir string, in *peers.Instance) {
				t.Helper()
				// The packument advertises an absolute HTTPS tarball URL. Use the
				// same origin for npm credentials and trust only this cluster's certificate.
				registry := in.URL + "/artifactory/api/npm/native-npm/"
				write(dir, "peer.pem", string(cluster.PeerCertificate))
				write(dir, ".npmrc", "registry="+registry+"\ncafile=/work/peer.pem\n"+
					strings.TrimPrefix(registry, "https:")+":_auth="+base64.StdEncoding.EncodeToString([]byte("admin:"+in.AdminPassword))+"\n")
			}
			configureNPM(dir, origin)
			run(clienttest.NPM(t.Context(), dir, os.Getenv("ARTIFACTWEAVE_NODE_IMAGE"), nil, []string{"publish", "package.tgz", "--ignore-scripts"}), true)
			for _, in := range all {
				consumer := t.TempDir()
				configureNPM(consumer, in)
				eventually(t, in, "npm version", func() (bool, string) {
					status, body := in.Do(t, http.MethodGet, "/artifactory/api/npm/native-npm/"+name, "")
					return status == 200 && strings.Contains(body, `"1.0.0"`), fmt.Sprint(status)
				})
				run(clienttest.NPM(t.Context(), consumer, os.Getenv("ARTIFACTWEAVE_NODE_IMAGE"), nil, []string{"pack", name + "@1.0.0", "--ignore-scripts"}), true)
				data, err := os.ReadFile(filepath.Join(consumer, name+"-1.0.0.tgz"))
				if err != nil || !bytes.Equal(data, tarball) {
					t.Fatal("npm tarball content differs")
				}
			}

			// Maven uses the existing tool manifest and blocked external
			// repositories. Product heads are fresh for every consumer.
			tools := filepath.Join(dir, "maven-tools")
			if err := clienttest.SeedMavenTools(root, "--repository", tools); err != nil {
				t.Fatal(err)
			}
			write(dir, "maven-tools-settings.xml", string(repopath.Read(t, "test/acceptance/clients/maven-tools-settings.xml")))
			mvn := func(args ...string) *exec.Cmd {
				if err := clienttest.CheckMavenToolRepository(tools, clienttest.MavenToolLock(root)); err != nil {
					t.Fatal(err)
				}
				return clienttest.Maven(t.Context(), dir, os.Getenv("ARTIFACTWEAVE_MAVEN_IMAGE"), tools, args)
			}
			for j, in := range all {
				write(
					dir,
					fmt.Sprintf("settings%d.xml", j),
					"<settings><servers><server><id>aw</id><username>admin</username><password>"+in.AdminPassword+"</password></server></servers><mirrors><mirror><id>aw</id><mirrorOf>central</mirrorOf><url>"+in.HTTPURL+"/artifactory/native-maven</url></mirror></mirrors></settings>",
				)
			}
			artifact := fmt.Sprintf("origin%d", i)
			run(
				mvn(
					"-s",
					fmt.Sprintf("settings%d.xml", i),
					"org.apache.maven.plugins:maven-deploy-plugin:3.1.3:deploy-file",
					"-Dfile=payload.txt",
					"-DgroupId=org.artifactweave.qualification",
					"-DartifactId="+artifact,
					"-Dversion=1.0.0",
					"-Dpackaging=jar",
					"-DrepositoryId=aw",
					"-Durl="+origin.HTTPURL+"/artifactory/native-maven",
				),
				true,
			)
			jar := "native-maven/org/artifactweave/qualification/" + artifact + "/1.0.0/" + artifact + "-1.0.0.jar"
			awaitFile(t, all, jar, "native payload "+origin.Name)
			for j, in := range all {
				head := fmt.Sprintf("consumer%d", j)
				run(
					mvn(
						"-s",
						fmt.Sprintf("settings%d.xml", j),
						"-Dmaven.repo.local=/work/"+head,
						"org.apache.maven.plugins:maven-dependency-plugin:3.8.1:get",
						"-Dtransitive=false",
						"-Dartifact=org.artifactweave.qualification:"+artifact+":1.0.0",
						"-DremoteRepositories=aw::default::"+in.HTTPURL+"/artifactory/native-maven",
					),
					true,
				)
				data, err := os.ReadFile(filepath.Join(dir, head, "org/artifactweave/qualification", artifact, "1.0.0", artifact+"-1.0.0.jar"))
				if err != nil || string(data) != "native payload "+origin.Name {
					t.Fatal("Maven resolution content differs")
				}
			}
			// A new head must fail after the repository artifact is deleted.
			do(t, origin, http.MethodDelete, "/artifactory/"+jar, "", http.StatusNoContent)
			awaitFile(t, all, jar, "")
			out := run(
				mvn(
					"-s",
					fmt.Sprintf("settings%d.xml", i),
					"-Dmaven.repo.local=/work/deleted",
					"org.apache.maven.plugins:maven-dependency-plugin:3.8.1:get",
					"-Dtransitive=false",
					"-Dartifact=org.artifactweave.qualification:"+artifact+":1.0.0",
					"-DremoteRepositories=aw::default::"+origin.HTTPURL+"/artifactory/native-maven",
				),
				false,
			)
			coordinate := "org.artifactweave.qualification:" + artifact + ":jar:1.0.0"
			// Resolver may report the first 404 or the same-session cached miss
			// after consulting both the mirror and explicit repository.
			if !strings.Contains(out, "Could not find artifact "+coordinate) && !strings.Contains(out, coordinate+" was not found in ") {
				t.Fatalf("Maven failed without proving the deleted coordinate was unavailable:\n%s", out)
			}
			t.Logf("Maven refused the deleted coordinate %s:\n%s", coordinate, out)

			qualifyDockerClients(t, all, origin, i, run)
		})
	}
}

func qualifyDockerClients(t *testing.T, all []*peers.Instance, origin *peers.Instance, index int, run func(*exec.Cmd, bool) string) {
	t.Helper()
	config := t.TempDir()
	dir := t.TempDir()
	var layer bytes.Buffer
	tw := tar.NewWriter(&layer)
	content := "peer " + origin.Name + " " + origin.HTTPURL
	if err := tw.WriteHeader(&tar.Header{Name: "qualification.txt", Mode: 0o644, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	docker := func(args ...string) *exec.Cmd { return clienttest.Docker(t.Context(), dir, config, args) }
	importCmd := docker("import", "-")
	importCmd.Stdin = bytes.NewReader(layer.Bytes())
	image := strings.TrimSpace(run(importCmd, true))
	cleanup := func(ref string) {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := clienttest.Docker(ctx, dir, config, []string{"image", "rm", ref})
			if out, err := cmd.CombinedOutput(); err != nil && !bytes.Contains(out, []byte("No such image")) {
				t.Errorf("remove owned Docker fixture: %v", err)
			}
		})
	}
	cleanup(image)
	// Keep the registry's Bearer challenge and upload locations on the same
	// loopback origin that Docker and crane authenticate to. Peer traffic and
	// the npm tarball URLs continue to use the instance's advertised HTTPS URL.
	registryHosts := make(map[*peers.Instance]string, len(all))
	for _, in := range all {
		backend, err := url.Parse(in.HTTPURL)
		if err != nil {
			t.Fatal(err)
		}
		registry := httptest.NewUnstartedServer(nil)
		host := registry.Listener.Addr().String()
		registry.Config.Handler = &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(backend)
			r.Out.Header.Set(baseurl.OverrideHeader, "http://"+host)
		}}
		registry.Start()
		t.Cleanup(registry.Close)
		registryHosts[in] = host
	}
	login := func(in *peers.Instance) {
		cmd := docker("login", registryHosts[in], "--username", "admin", "--password-stdin")
		cmd.Stdin = strings.NewReader(in.AdminPassword)
		run(cmd, true)
	}
	ref := func(in *peers.Instance) string {
		return registryHosts[in] + fmt.Sprintf("/native-docker/qualification:origin%d", index)
	}
	login(origin)
	run(docker("tag", image, ref(origin)), true)
	cleanup(ref(origin))
	run(docker("push", ref(origin)), true)
	// Docker's local import ID names a config in the classic store and a
	// manifest in the containerd store. Qualify the published content graph
	// and known rootfs bytes independently of that daemon identifier.
	manifestPath := fmt.Sprintf("/v2/native-docker/qualification/manifests/origin%d", index)
	accept := http.Header{"Accept": []string{"application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.manifest.v1+json"}}
	status, _, published := origin.DoHeader(t, http.MethodGet, manifestPath, "", accept)
	var manifest struct {
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
		Layers []struct {
			Digest string `json:"digest"`
		} `json:"layers"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(published), &manifest) != nil || manifest.Config.Digest == "" || len(manifest.Layers) != 1 {
		t.Fatalf("published Docker manifest invalid: status %d", status)
	}
	digests := []string{manifest.Config.Digest, manifest.Layers[0].Digest}
	rootfs := sha256.Sum256(layer.Bytes())
	diffID := "sha256:" + hex.EncodeToString(rootfs[:])
	for _, in := range all {
		eventually(t, in, "complete Docker image graph", func() (bool, string) {
			status, _, body := in.DoHeader(t, http.MethodGet, manifestPath, "", accept)
			if status == http.StatusNotFound {
				return false, "manifest not delivered"
			}
			if status != http.StatusOK || body != published {
				t.Fatalf("Docker manifest differs or failed: status %d", status)
			}
			for _, digest := range digests {
				status, _, _ = in.DoHeader(t, http.MethodHead, "/v2/native-docker/qualification/blobs/"+digest, "", nil)
				if status == http.StatusNotFound {
					return false, "image blob not delivered"
				}
				if status != http.StatusOK {
					t.Fatalf("Docker blob readiness returned %d", status)
				}
			}
			return true, "all referenced blobs available"
		})
		login(in)
		run(docker("pull", ref(in)), true)
		out := run(docker("image", "inspect", "--format={{json .RootFS.Layers}}", ref(in)), true)
		var layers []string
		if json.Unmarshal([]byte(out), &layers) != nil || !slices.Equal(layers, []string{diffID}) {
			t.Fatal("Docker resolved different rootfs content")
		}
		if in != origin {
			cleanup(ref(in))
		}
		// crane has no daemon image cache. Each fresh OCI layout therefore
		// requires this member's actual config and layer blobs, even when
		// the Docker daemon already holds the image used by the publisher.
		layout := filepath.Join(t.TempDir(), "cold-image")
		run(clienttest.Registry(t.Context(), dir, config, os.Getenv("ARTIFACTWEAVE_CRANE_BIN"),
			[]string{"pull", "--format", "oci", ref(in), layout}), true)
		verifyColdImage(t, layout, manifest.Config.Digest, diffID)
	}
}

func verifyColdImage(t *testing.T, layout, configDigest, diffID string) {
	t.Helper()
	if err := checkColdImageConfig(layout, configDigest, diffID); err != nil {
		t.Fatal(err)
	}
}

func checkColdImageConfig(layout, configDigest, diffID string) error {
	// crane --format=oci writes an OCI layout directory, including every
	// referenced blob. Read the config by its published content address.
	data, err := os.ReadFile(filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(configDigest, "sha256:")))
	if err != nil {
		return fmt.Errorf("read cold image config: %w", err)
	}
	sum := sha256.Sum256(data)
	if "sha256:"+hex.EncodeToString(sum[:]) != configDigest {
		return errors.New("cold image config digest differs")
	}
	var config struct {
		RootFS struct {
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("decode cold image config: %w", err)
	}
	if !slices.Equal(config.RootFS.DiffIDs, []string{diffID}) {
		return errors.New("cold image config describes different rootfs content")
	}
	return nil
}

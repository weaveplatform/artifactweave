package acceptance

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cucumber/godog"
	"github.com/jackc/pgx/v5"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
)

const drillConfig = "artifactweave.yaml"

type restoreDrill struct {
	sourceDir, backup, adminPassword string
	pg                               containertest.PostgresEndpoint
}

func (w *world) registerRestore(sc *godog.ScenarioContext) {
	sc.Step(`^the drill registry is running on "(sqlite|postgres)"$`, w.startDrill)
	sc.Step(`^I record the recovery inputs$`, w.recordDrill)
	sc.Step(`^the registry stops$`, w.stopCleanly)
	sc.Step(`^I back up the database$`, w.backupDrillDB)
	sc.Step(`^I back up the blob stores$`, func() error {
		if w.server != nil {
			return errors.New("registry still running during blob backup")
		}
		return copyDrillRoots(w.drill.sourceDir, w.drill.backup)
	})
	sc.Step(`^the original registry starts again$`, func() error { return w.runDrill(w.drill.sourceDir) })
	sc.Step(`^the original instance is destroyed$`, w.destroyDrill)
	sc.Step(`^a fresh registry starts from the backup$`, w.restoreDrillServer)
	sc.Step(`^a fresh registry started from the backup with another master key exits without serving$`, w.restoreWrongKey)
	sc.Step(`^a fresh registry starts from the backup as a clone of the kept "([^"]*)"$`, w.restoreDrillClone)
	sc.Step(`^the response body differs from the kept "([^"]*)"$`, func(key string) error {
		if want := w.vars[key]; want == "" || string(w.body) == want {
			return fmt.Errorf("response equals saved %q", key)
		}
		return nil
	})
	sc.Step(`^the generic upstream requires the user "([^"]*)" with password "([^"]*)"$`, w.drillUpstream)
	sc.Step(`^the generic upstream received the user "([^"]*)" with password "([^"]*)" for "([^"]*)"$`, w.drillUpstreamAuth)
	sc.Step(`^I keep the response body as "([^"]*)"$`, func(key string) { w.vars[key] = string(w.body) })
	sc.Step(`^the response body equals the kept "([^"]*)"$`, func(key string) error {
		want, ok := w.vars[key]
		if !ok || len(want) == 0 || string(w.body) != want {
			return fmt.Errorf("response differs from saved %q", key)
		}
		return nil
	})
	sc.Step(`^the response header "([^"]*)" equals the SHA-256 of the downloaded bytes$`, func(key string) error {
		if w.header.Get(key) != fmt.Sprintf("%x", sha256.Sum256(w.body)) {
			return fmt.Errorf("%s does not match downloaded bytes", key)
		}
		return nil
	})
	sc.Step(`^the JSON field "([^"]*)" is true$`, func(key string) error {
		v, err := w.jsonField(key)
		if err != nil {
			return err
		}
		if v != true {
			return fmt.Errorf("field %s is %v, want boolean true", key, v)
		}
		return nil
	})
	sc.Step(`^the (archive|restore) operation completes for one file$`, w.drillOperationComplete)
	sc.Step(`^the server answered no request with 500 after the restore$`, w.answeredNo500)
	sc.Step(`^the original hot blob has (\d+) references? and is (younger|older) than "(1h|1ms)"$`, w.drillBlobAge)
	sc.Step(`^the original hot bytes are (present|absent)$`, w.drillBlobBytes)
}

func (w *world) adminPassword() string {
	if w.drill == nil {
		return testAdminPassword
	}
	return w.drill.adminPassword
}

func (w *world) startDrill(driver string) error {
	w.drill = &restoreDrill{sourceDir: w.t.TempDir(), backup: w.t.TempDir()}
	w.vars = map[string]string{"remote-password": rand.Text(), "worker-secret": rand.Text()}
	w.drill.adminPassword = rand.Text()
	w.env = append(w.env, "ARTIFACTWEAVE_MASTER_KEY=drill-master-key-"+rand.Text(),
		"ARTIFACTWEAVE_DATABASE_DRIVER="+driver, "ARTIFACTWEAVE_DATABASE_DSN=", "ARTIFACTWEAVE_COLD_BLOB_BACKEND=fs")
	if driver == "postgres" {
		ctx := w.t.Context()
		if err := containertest.CheckLinux(ctx); err != nil {
			return err
		}
		ep, stop, err := containertest.RunPostgres(ctx)
		if err != nil {
			return err
		}
		w.closers = append(w.closers, stop)
		w.drill.pg = ep
		if _, err := ep.Exec(ctx, "createdb", "--username=aw", "drill_source"); err != nil {
			return err
		}
		if err := w.drillDatabase("drill_source"); err != nil {
			return err
		}
	}
	// The source and restored host have different absolute paths. The tier
	// roots in the deployed configuration are relative to their data dirs.
	cfg := []byte("blob:\n  backend: fs\ncold_blob:\n  backend: fs\n")
	if err := os.WriteFile(filepath.Join(w.drill.sourceDir, drillConfig), cfg, 0o600); err != nil {
		return err
	}
	return w.runDrill(w.drill.sourceDir)
}

func (w *world) drillDatabase(name string) error {
	u, err := url.Parse(w.drill.pg.DSN)
	if err != nil {
		return err
	}
	u.Path = "/" + name
	w.env = append(w.env, "ARTIFACTWEAVE_DATABASE_DSN="+u.String())
	return nil
}

func (w *world) runDrill(dir string) error {
	if err := w.launchIn(dir); err != nil {
		return err
	}
	return w.waitReady()
}

func (w *world) recordDrill() error {
	out, err := exec.Command(binary, "version").Output()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(w.drill.backup, "release"), out, 0o600); err != nil {
		return err
	}
	// The drill uses an unprefixed key (version 1) kept in its private process
	// environment. The backup itself carries only its version.
	if err := os.WriteFile(filepath.Join(w.drill.backup, "key-versions"), []byte("1\n"), 0o600); err != nil {
		return err
	}
	return copyDrillFile(w.drill.sourceDir, w.drill.backup, drillConfig)
}

func (w *world) backupDrillDB() error {
	if w.server != nil {
		return errors.New("registry still running during database backup")
	}
	if w.drill.pg.ContainerID != "" {
		_, err := w.drill.pg.Exec(w.t.Context(), "pg_dump", "--format=custom", "--file=/tmp/drill.dump", "--username=aw", "drill_source")
		return err
	}
	return copyDrillSQLite(w.drill.sourceDir, w.drill.backup)
}

func copyDrillSQLite(from, to string) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		err := copyDrillFile(from, to, "artifactweave.db"+suffix)
		if suffix != "" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func copyDrillRoots(from, to string) error {
	for _, root := range []string{"blobs", "cold-blobs"} {
		err := fs.WalkDir(os.DirFS(from), root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if info.IsDir() {
				return os.Mkdir(filepath.Join(to, path), info.Mode().Perm())
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("unexpected store entry %s: %s", path, info.Mode())
			}
			return copyDrillFile(from, to, path)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func copyDrillFile(from, to, name string) error {
	src := filepath.Join(from, name)
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(to, name), data, info.Mode().Perm())
}

func (w *world) destroyDrill() error {
	if w.server != nil {
		return errors.New("registry still running during destruction")
	}
	if err := os.RemoveAll(w.drill.sourceDir); err != nil {
		return err
	}
	if w.drill.pg.ContainerID != "" {
		if _, err := w.drill.pg.Exec(w.t.Context(), "dropdb", "--username=aw", "drill_source"); err != nil {
			return err
		}
	}
	return w.drillSourceGone()
}

func (w *world) drillSourceGone() error {
	if _, err := os.Stat(w.drill.sourceDir); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("original directory must be absent, stat returned %v", err)
	}
	if ep := w.drill.pg; ep.ContainerID != "" {
		out, err := ep.Exec(w.t.Context(), "psql", "--username=aw", "--dbname=postgres", "-Atc",
			"SELECT count(*) FROM pg_database WHERE datname = 'drill_source'")
		if err != nil {
			return err
		}
		if strings.TrimSpace(out) != "0" {
			return fmt.Errorf("original database still exists: %q", out)
		}
	}
	return nil
}

func (w *world) prepareDrillRestore() (string, error) {
	if err := w.drillSourceGone(); err != nil {
		return "", err
	}
	return w.prepareDrillCopy()
}

// prepareDrillCopy restores the backup into a new directory and database,
// whether or not the original still exists.
func (w *world) prepareDrillCopy() (string, error) {
	b := w.drill.backup
	version, err := exec.Command(binary, "version").Output()
	if err != nil {
		return "", err
	}
	recorded, err := os.ReadFile(filepath.Join(b, "release"))
	if err != nil {
		return "", err
	}
	if !bytes.Equal(version, recorded) {
		return "", errors.New("restored release differs")
	}
	keyVersions, err := os.ReadFile(filepath.Join(b, "key-versions"))
	if err != nil {
		return "", err
	}
	if string(keyVersions) != "1\n" {
		return "", errors.New("missing fixture escrow key version")
	}
	dir := w.t.TempDir()
	if err := copyDrillRoots(b, dir); err != nil {
		return "", err
	}
	if ep := w.drill.pg; ep.ContainerID != "" {
		if _, err := ep.Exec(w.t.Context(), "createdb", "--username=aw", "drill_restored"); err != nil {
			return "", err
		}
		if _, err := ep.Exec(w.t.Context(), "pg_restore", "--exit-on-error", "--no-owner", "--username=aw", "--dbname=drill_restored", "/tmp/drill.dump"); err != nil {
			return "", err
		}
		if err := w.drillDatabase("drill_restored"); err != nil {
			return "", err
		}
	} else if err := copyDrillSQLite(b, dir); err != nil {
		return "", err
	}
	return dir, copyDrillFile(b, dir, drillConfig)
}

func (w *world) restoreDrillServer() error {
	dir, err := w.prepareDrillRestore()
	if err != nil {
		return err
	}
	w.markCommand()
	return w.runDrill(dir)
}

// restoreDrillClone restores the backup and runs `artifactweave instance
// clone` on it before its first start (CLONE-01): first a dry run, which
// must leave the SQLite file as it was and the identity for the real run to
// find, then the run itself.
func (w *world) restoreDrillClone(key string) error {
	from := strings.TrimSpace(w.vars[key])
	dir, err := w.prepareDrillCopy()
	if err != nil {
		return err
	}
	db := filepath.Join(dir, "artifactweave.db")
	before, _ := os.ReadFile(db)
	out, err := w.instanceClone(dir, "--from", from, "--dry-run")
	if err != nil || !strings.Contains(out, "dry run; nothing was changed") {
		return fmt.Errorf("instance clone --dry-run: %v\n%s", err, out)
	}
	if after, _ := os.ReadFile(db); !bytes.Equal(before, after) {
		return errors.New("the dry run changed the SQLite database")
	}
	out, err = w.instanceClone(dir, "--from", from)
	if err != nil || !strings.Contains(out, " as a clone of "+from+"\n") {
		return fmt.Errorf("instance clone: %v\n%s", err, out)
	}
	w.markCommand()
	return w.runDrill(dir)
}

func (w *world) instanceClone(dir string, args ...string) (string, error) {
	cmd := exec.Command(binary, append([]string{
		"instance", "clone", "--config", filepath.Join(dir, drillConfig), "--data-dir", dir,
	}, args...)...)
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(pair string) bool { return strings.HasPrefix(pair, "ARTIFACTWEAVE_") }), w.env...)
	if coverDir != "" {
		cmd.Env = append(cmd.Env, "GOCOVERDIR="+coverDir)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (w *world) restoreWrongKey() error {
	dir, err := w.prepareDrillRestore()
	if err != nil {
		return err
	}
	w.env = append(w.env, "ARTIFACTWEAVE_MASTER_KEY=drill-wrong-key-"+strings.ToLower(rand.Text()))
	w.markCommand()
	if err := w.launchIn(dir); err != nil {
		return err
	}
	state, err := w.waitForRefusal()
	stderr := w.stderr.String()[w.commandLog:]
	if state == nil || state.ExitCode() <= 0 ||
		!strings.Contains(stderr, "crypt: sealed under a different master key") ||
		strings.Contains(stderr, "crypt: master key must be at least 32 bytes") {
		return fmt.Errorf("unexpected wrong-key exit: %v, stderr %s", err, stderr)
	}
	return nil
}

func (w *world) drillUpstream(user, password string) {
	w.remote = fakeupstream.New(w.t, fakeupstream.Options{Auth: fakeupstream.Auth{Username: user, Password: w.expand(password)}})
	w.closers = append(w.closers, w.remote.Close)
	w.vars["upstream"] = w.remote.URL
}

func (w *world) drillUpstreamAuth(user, password, path string) error {
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+w.expand(password)))
	for _, req := range slices.Backward(w.remote.Requests()) {
		if req.Path == path {
			if req.Authorized && req.HeaderMatches("Authorization", auth) {
				return nil
			}
			break
		}
	}
	return fmt.Errorf("last upstream request for %s did not authenticate with the expected credential", path)
}

func (w *world) drillOperationComplete(kind string) error {
	deadline := time.Now().Add(queuedWait)
	for {
		if err := w.getAsAdmin("/artifactory/api/retention/" + kind + "/executions"); err != nil {
			return err
		}
		if w.status != 200 {
			return fmt.Errorf("%s history returned %d", kind, w.status)
		}
		var rows []struct {
			State, PolicyKey                                                            string
			ID                                                                          string `json:"restore_operation_id"`
			TotalNumberOfArtifacts, CompletedNumberOfArtifacts, FailedNumberOfArtifacts int
		}
		if err := json.Unmarshal(w.body, &rows); err != nil {
			return err
		}
		for _, row := range rows {
			if (kind == "archive" && row.PolicyKey != "drill-policy") || (kind == "restore" && row.ID != w.vars["restore-id"]) {
				continue
			}
			switch row.State {
			case "COMPLETE":
				if row.TotalNumberOfArtifacts == 1 && row.CompletedNumberOfArtifacts == 1 && row.FailedNumberOfArtifacts == 0 {
					return nil
				}
				return fmt.Errorf("%s count mismatch: %+v", kind, row)
			case "PENDING", "IN_PROGRESS":
			default:
				return fmt.Errorf("%s unsuccessful: %+v", kind, row)
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s did not finish: %s", kind, w.body)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

const drillOriginalBytes = "original control bytes"

func (w *world) drillBlobAge(wantRefs int, comparison, period string) error {
	u, err := url.Parse(w.drill.pg.DSN)
	if err != nil {
		return err
	}
	u.Path = "/drill_source"
	ctx := w.t.Context()
	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	var created int64
	var refs int
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(drillOriginalBytes)))
	if err := conn.QueryRow(ctx, "SELECT created_at, ref_count FROM blobs WHERE sha256=$1", hash).Scan(&created, &refs); err != nil {
		return err
	}
	grace, err := time.ParseDuration(period)
	if err != nil {
		return err
	}
	age := time.Since(time.UnixMicro(created))
	if refs != wantRefs || age < 0 || (age < grace) != (comparison == "younger") {
		return fmt.Errorf("blob age %s, refs %d: want %s than %s and %d references", age, refs, comparison, period, wantRefs)
	}
	return nil
}

func (w *world) drillBlobBytes(state string) error {
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(drillOriginalBytes)))
	path := filepath.Join(w.dataDir, "blobs", "sha256", hash[:2], hash[2:4], hash)
	b, err := os.ReadFile(path)
	if state == "absent" && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if state == "absent" || string(b) != drillOriginalBytes {
		return fmt.Errorf("unexpected original bytes at %s", path)
	}
	return nil
}

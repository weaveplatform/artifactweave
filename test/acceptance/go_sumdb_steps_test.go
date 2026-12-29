package acceptance

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/cucumber/godog"
	gomodule "golang.org/x/mod/module"
	"golang.org/x/mod/sumdb"
	"golang.org/x/mod/sumdb/dirhash"
	"golang.org/x/mod/sumdb/note"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
)

// goSumDBFixture is a checksum database named sum.golang.org, signed with a
// key of its own.
type goSumDBFixture struct {
	server *httptest.Server
	// key is the GOSUMDB value that makes the go command trust it.
	key      string
	requests atomic.Int64
}

func (w *world) registerGoSumDB(sc *godog.ScenarioContext) {
	sc.Step(`^a module proxy and a checksum database serve these modules:$`, w.goSumDBServes)
	sc.Step(`^the checksum database stops$`, func() { w.goSumDB.server.Close() })
	sc.Step(`^the checksum database was asked$`, w.goSumDBAsked)
}

// goSumDBServes starts both upstreams. It comes before the registry starts,
// which is told of the database in its environment. A row whose recorded
// column is not "as served" gives the database another hash for the .zip.
func (w *world) goSumDBServes(table *godog.Table) error {
	signer, key, err := note.GenerateKey(rand.Reader, "sum.golang.org")
	if err != nil {
		return fmt.Errorf("checksum database key: %w", err)
	}
	w.remote = fakeupstream.New(w.t, fakeupstream.Options{})
	w.closers = append(w.closers, w.remote.Close)
	records := map[string][]byte{}
	database := sumdb.NewServer(sumdb.NewTestServer(signer, func(path, version string) ([]byte, error) {
		record, ok := records[path+"@"+version]
		if !ok {
			return nil, os.ErrNotExist
		}
		return record, nil
	}))
	for _, row := range table.Rows[1:] {
		name, version := row.Cells[0].Value, row.Cells[1].Value
		record, err := w.serveSummedModule(name, version, row.Cells[2].Value == "as served")
		if err != nil {
			return err
		}
		records[name+"@"+version] = record
	}
	// Every module is looked up now, so that no later lookup grows the tree
	// and the answers kept for one build are the ones the next build needs.
	for id := range records {
		rec := httptest.NewRecorder()
		database.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/lookup/"+id, http.NoBody))
		if rec.Code != http.StatusOK {
			return fmt.Errorf("checksum database lookup of %s: %d %s", id, rec.Code, rec.Body)
		}
	}
	f := &goSumDBFixture{key: key}
	f.server = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)
		// What sum.golang.org sends.
		rw.Header().Set("Cache-Control", "public, max-age=10800")
		if r.URL.Path == "/latest" {
			rw.Header().Set("Cache-Control", "public, max-age=300")
		}
		database.ServeHTTP(rw, r)
	}))
	w.closers = append(w.closers, f.server.Close)
	w.goSumDB = f
	if w.vars == nil {
		w.vars = map[string]string{}
	}
	w.vars["upstream"] = w.remote.URL
	w.env = append(w.env,
		"ARTIFACTWEAVE_GO_SUMDB_URL="+f.server.URL,
		"ARTIFACTWEAVE_REMOTE_ALLOWED_PRIVATE_ORIGINS="+f.server.URL)
	return nil
}

// serveSummedModule puts a module on the module proxy and returns its go.sum
// lines, with a wrong .zip hash unless honest.
func (w *world) serveSummedModule(name, version string, honest bool) ([]byte, error) {
	if err := w.writeGoModule(name, version, "go-upstream"); err != nil {
		return nil, err
	}
	escaped, err := gomodule.EscapePath(name)
	if err != nil {
		return nil, fmt.Errorf("escape module: %w", err)
	}
	dir := filepath.Join(w.dir, "go-upstream", name, "@v")
	for _, file := range []string{"list", version + ".info", version + ".mod", version + ".zip"} {
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			return nil, fmt.Errorf("read upstream module: %w", err)
		}
		w.remote.Set("/"+escaped+"/@v/"+file, fakeupstream.Resource{Body: data})
	}
	mod, err := dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) {
		return os.Open(filepath.Join(dir, version+".mod"))
	})
	if err != nil {
		return nil, fmt.Errorf("hash go.mod: %w", err)
	}
	zip := mod
	if honest {
		if zip, err = dirhash.HashZip(filepath.Join(dir, version+".zip"), dirhash.Hash1); err != nil {
			return nil, fmt.Errorf("hash module: %w", err)
		}
	}
	return fmt.Appendf(nil, "%s %s %s\n%s %s/go.mod %s\n", name, version, zip, name, version, mod), nil
}

func (w *world) goSumDBAsked() error {
	if w.goSumDB.requests.Load() == 0 {
		return errors.New("the checksum database got no request")
	}
	return nil
}

package golang

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/sumdb/tlog"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const (
	sumDBLatest = SumDBRoot + "/latest"
	sumDBLookup = SumDBRoot + "/lookup/" + goEscapedModule + "@v1.2.3"
	// The signature is well formed; the proxy does not check it.
	sumDBSignature = "— sum.golang.org Az3grlLHvkbXmTRfZ1xw\n"
)

func sumDBTree() string {
	return string(tlog.FormatTree(tlog.Tree{N: 3, Hash: tlog.RecordHash([]byte("x"))}))
}

func sumDBRecord(t *testing.T, head string) string {
	t.Helper()
	record, err := tlog.FormatRecord(2, []byte(goModule+" v1.2.3 h1:a=\n"+goModule+" v1.2.3/go.mod h1:b=\n"))
	if err != nil {
		t.Fatal(err)
	}
	return string(record) + head
}

func TestUnitSumDBResource(t *testing.T) {
	head := sumDBTree() + "\n" + sumDBSignature
	record := sumDBRecord(t, head)

	t.Run("paths", func(t *testing.T) {
		for path, kind := range map[string]source.ResourceKind{
			sumDBLatest: source.ResourceKindMetadata,
			sumDBLookup: source.ResourceKindArtifact,
			SumDBRoot + "/lookup/example.com/m@v2.0.0+incompatible":                source.ResourceKindArtifact,
			SumDBRoot + "/lookup/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64": source.ResourceKindArtifact,
			SumDBRoot + "/lookup/example.com/m@v0.0.0-20261016120000-abcdefabcdef": source.ResourceKindArtifact,
			SumDBRoot + "/tile/8/0/000":                                            source.ResourceKindArtifact,
			SumDBRoot + "/tile/8/1/x001/234":                                       source.ResourceKindArtifact,
			SumDBRoot + "/tile/8/0/000.p/17":                                       source.ResourceKindArtifact,
			SumDBRoot + "/tile/8/3/000.p/255":                                      source.ResourceKindArtifact,
		} {
			r, err := SumDB{}.Resource(path, "")
			if err != nil {
				t.Errorf("%s: %v", path, err)
				continue
			}
			if want := "https://sum.golang.org" + strings.TrimPrefix(path, SumDBRoot); r.ExternalURL != want {
				t.Errorf("%s: target %s, want %s", path, r.ExternalURL, want)
			}
			if u, err := url.Parse(r.ExternalURL); err != nil || u.Path != strings.TrimPrefix(path, SumDBRoot) {
				t.Errorf("%s: target parses to %v, %v", path, u, err)
			}
			if r.Kind != kind || r.Path != path || r.Method != http.MethodGet || !r.NoCrossOriginAuth ||
				!r.SeparateHost || !r.BlackoutOnly || !r.NoCacheFile || !r.GoneIsMissing {
				t.Errorf("%s: resource %+v", path, r)
			}
			if !(SumDB{}).Serves(path) || (SumDB{Disabled: true}).Serves(path) {
				t.Errorf("%s: Serves does not follow Disabled", path)
			}
			if _, err := (SumDB{Disabled: true}).Resource(path, ""); !errors.Is(err, ErrSumDBPath) {
				t.Errorf("%s with the proxy off: %v", path, err)
			}
		}
		if !(SumDB{}).Serves(SumDBSupported) || (SumDB{Disabled: true}).Serves(SumDBSupported) {
			t.Error("supported does not follow Disabled")
		}
		for _, path := range []string{
			SumDBSupported, SumDBRoot, SumDBRoot + "/", SumDBRoot + "/latest/", SumDBRoot + "/Latest",
			"sumdb/other.example/latest", "sumdb/sum.golang.org.example/latest", "latest",
			SumDBRoot + "/lookup/", SumDBRoot + "/lookup/example.com/m", SumDBRoot + "/lookup/@v1.0.0",
			SumDBRoot + "/lookup/example.com/M@v1.0.0", SumDBRoot + "/lookup/example.com/m@V1.0.0",
			SumDBRoot + "/lookup/example.com/m@v1", SumDBRoot + "/lookup/example.com/m@main",
			SumDBRoot + "/lookup/example.com/m@v1.0.0+meta", SumDBRoot + "/lookup/example.com/m@v1.0.0/go.mod",
			SumDBRoot + "/lookup/../m@v1.0.0", SumDBRoot + "/lookup/example.com/m@v1.0.0?x=y",
			SumDBRoot + "/tile/7/0/000", SumDBRoot + "/tile/9/0/000", SumDBRoot + "/tile/8/data/000",
			SumDBRoot + "/tile/8/0/0", SumDBRoot + "/tile/8/0/000.p/256", SumDBRoot + "/tile/8/0/000.p/0",
			SumDBRoot + "/tile/8/-1/000", SumDBRoot + "/tile/8/0", SumDBRoot + "/tile/8/0/000/",
		} {
			if _, err := (SumDB{}).Resource(path, http.MethodGet); !errors.Is(err, ErrSumDBPath) {
				t.Errorf("%s: %v, want ErrSumDBPath", path, err)
			}
			if path != SumDBSupported && (SumDB{}).Serves(path) {
				t.Errorf("%s is served", path)
			}
		}
		if _, err := (SumDB{}).Resource(sumDBLatest, http.MethodPut); !errors.Is(err, source.ErrInvalidRequest) {
			t.Errorf("PUT: %v", err)
		}
		r, err := SumDB{URL: "https://db.example/base/"}.Resource(sumDBLatest, http.MethodHead)
		if err != nil || r.ExternalURL != "https://db.example/base/latest" || r.Method != http.MethodHead {
			t.Errorf("another database: %+v, %v", r, err)
		}
	})

	t.Run("bodies", func(t *testing.T) {
		tile := strings.Repeat("x", 256*tlog.HashSize)
		for _, c := range []struct {
			name, path, body string
			ok               bool
		}{
			{"head", sumDBLatest, head, true},
			{"two signatures", sumDBLatest, head + sumDBSignature, true},
			{"unsigned head", sumDBLatest, sumDBTree(), false},
			{"no signature after the blank line", sumDBLatest, sumDBTree() + "\n", false},
			{"no blank line", sumDBLatest, sumDBTree() + sumDBSignature, false},
			{"signature without a dash", sumDBLatest, sumDBTree() + "\nsum.golang.org Az3g\n", false},
			{"signature without a name", sumDBLatest, sumDBTree() + "\n—  Az3g\n", false},
			{"signature without a value", sumDBLatest, sumDBTree() + "\n— sum.golang.org\n", false},
			{"signature that is no base64", sumDBLatest, sumDBTree() + "\n— sum.golang.org !!!\n", false},
			{"no last newline", sumDBLatest, strings.TrimSuffix(head, "\n"), false},
			{"malformed tree", sumDBLatest, "go.sum database tree\nthree\nhash\n\n" + sumDBSignature, false},
			{"HTML page", sumDBLatest, "<html>\n\n" + sumDBSignature, false},
			{"empty head", sumDBLatest, "", false},
			{"oversized head", sumDBLatest, sumDBTree() + strings.Repeat("x\n", maxSumDBTreeHead/2) + "\n" + sumDBSignature, false},
			{"record", sumDBLookup, record, true},
			{"unsigned record", sumDBLookup, sumDBRecord(t, sumDBTree()), false},
			{"record without a head", sumDBLookup, sumDBRecord(t, ""), false},
			{"malformed record", sumDBLookup, "two\n" + strings.TrimPrefix(record, "2\n"), false},
			{"head for a record", sumDBLookup, head, false},
			{"oversized record", sumDBLookup, record + strings.Repeat(sumDBSignature, maxSumDBLookup/len(sumDBSignature)), false},
			{"full tile", SumDBRoot + "/tile/8/0/000", tile, true},
			{"short tile", SumDBRoot + "/tile/8/0/000", tile[1:], false},
			{"long tile", SumDBRoot + "/tile/8/0/000", tile + "x", false},
			{"partial tile", SumDBRoot + "/tile/8/0/000.p/3", tile[:3*tlog.HashSize], true},
			{"full tile for a partial one", SumDBRoot + "/tile/8/0/000.p/3", tile, false},
		} {
			r, err := SumDB{}.Resource(c.path, http.MethodGet)
			if err != nil {
				t.Fatal(c.name, err)
			}
			err = r.Validate(t.Context(), strings.NewReader(c.body), int64(len(c.body)))
			if c.ok && err != nil || !c.ok && !errors.Is(err, ErrGoResponse) {
				t.Errorf("%s: %v, want accepted %v", c.name, err, c.ok)
			}
		}
		r, _ := SumDB{}.Resource(sumDBLatest, http.MethodGet)
		if err := r.Validate(t.Context(), strings.NewReader("short"), 12); !errors.Is(err, ErrGoResponse) {
			t.Errorf("interrupted body: %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := r.Validate(ctx, strings.NewReader(head), int64(len(head))); !errors.Is(err, context.Canceled) {
			t.Errorf("canceled: %v", err)
		}
	})

	t.Run("answers", func(t *testing.T) {
		w, src, q := goSourceFixture(t)
		db := fakeupstream.New(t, fakeupstream.Options{Now: w.clock.Now})
		src.SumDB.URL = db.URL
		w.p.Options = func(context.Context, repo.Config) (remote.Options, error) {
			return remote.Options{
				Revision: "credential-1",
				CheckURL: func(context.Context, *url.URL) error { return nil },
			}, nil
		}
		db.Set("/latest", fakeupstream.Resource{Body: []byte(head)})
		readGo(t, w, src, q, sumDBLatest, []byte(head))
		db.Set("/lookup/"+goEscapedModule+"@v1.2.3", fakeupstream.Resource{Body: []byte(record)})
		readGo(t, w, src, q, sumDBLookup, []byte(record))

		lookup := func(module string) string { return SumDBRoot + "/lookup/example.com/" + module + "@v1.0.0" }
		read := func(q source.Request, path string) error {
			q.Resource = source.Resource{Path: path}
			_, err := src.Read(t.Context(), q)
			return err
		}
		for name, status := range map[string]int{"unknown": http.StatusNotFound, "gone": http.StatusGone} {
			db.Set("/lookup/example.com/"+name+"@v1.0.0", fakeupstream.Resource{Status: status, Body: []byte("database text")})
			if err := read(q, lookup(name)); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("%d: %v, want ErrNotFound", status, err)
			}
			// Not cached for good: the module may be published later.
			db.Set("/lookup/example.com/"+name+"@v1.0.0", fakeupstream.Resource{Body: []byte(record)})
			w.clock.Advance(6 * time.Second)
			if err := read(q, lookup(name)); err != nil {
				t.Errorf("%d, then published: %v", status, err)
			}
		}
		gate := new(fakeupstream.Barrier)
		defer gate.Release()
		slow := q
		slow.Repo.SocketTimeoutMillis = ptr(40)
		for name, c := range map[string]struct {
			q      source.Request
			answer fakeupstream.Resource
		}{
			"failing":     {q, fakeupstream.Resource{Status: http.StatusInternalServerError}},
			"slow":        {slow, fakeupstream.Resource{Fault: fakeupstream.Fault{BeforeHeaders: gate}}},
			"unreachable": {q, fakeupstream.Resource{Fault: fakeupstream.Fault{DropConnection: true}}},
			"malformed":   {q, fakeupstream.Resource{Body: []byte("<html></html>")}},
		} {
			db.Set("/lookup/example.com/"+name+"@v1.0.0", c.answer)
			if err := read(c.q, lookup(name)); err == nil || errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("%s: %v, want an error that is no miss", name, err)
			}
		}
		before := db.Count("", "")
		offline := q
		offline.Repo.Offline = ptr(true)
		if err := read(offline, lookup("offline")); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("offline miss: %v", err)
		}
		// The source refuses what the route would, so no caller of it can
		// make the database see another path.
		for _, path := range []string{SumDBSupported, SumDBRoot + "/tile/8/data/000", "sumdb/other.example/latest"} {
			if err := read(q, path); !errors.Is(err, source.ErrInvalidRequest) {
				t.Errorf("%s: %v, want ErrInvalidRequest", path, err)
			}
		}
		if n := db.Count("", ""); n != before {
			t.Errorf("%d requests for paths that need none", n-before)
		}
		if n := w.up.Count("", ""); n != 0 {
			t.Errorf("%d requests to the module proxy", n)
		}
	})
}

func TestUnitCheckSumDBURL(t *testing.T) {
	for _, raw := range []string{DefaultSumDBURL, "http://db.example:8080/base/"} {
		if err := CheckSumDBURL(raw); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
	for _, raw := range []string{"", "https://", "ftp://db.example", "https://u:p@db.example", "https://db.example?", "https://db.example?a=b", "https://db.example#a", "://"} {
		if CheckSumDBURL(raw) == nil {
			t.Errorf("%q accepted", raw)
		}
	}
}

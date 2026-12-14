package metered_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/metered"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func telemetry(t *testing.T) *observe.Telemetry {
	t.Helper()
	tel := storekit.Get[*observe.Telemetry](t)(observe.New(observe.Options{Enabled: true}))
	t.Cleanup(func() { storekit.Must(t, tel.Shutdown(context.Background())) })
	return tel
}

func TestAccContract(t *testing.T) {
	blobtest.Run(t, func(t *testing.T) blob.Store {
		s := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
		return metered.Wrap(s, telemetry(t).Meters(), "hot")
	}, blobtest.Options{})
}

func TestUnitOperationsAreCounted(t *testing.T) {
	ctx := t.Context()
	tel := telemetry(t)
	s := metered.Wrap(storekit.Get[*fs.Store](t)(fs.New(t.TempDir())), tel.Meters(), "hot")
	scrape := func() observetest.Families {
		t.Helper()
		var text strings.Builder
		storekit.Must(t, tel.WriteText(ctx, &text, nil))
		return observetest.Parse(t, text.String())
	}
	assert := func(f observetest.Families, name string, labels map[string]string, want float64) {
		t.Helper()
		if v, ok := f.Value("artifactweave_blob_"+name, labels); !ok || v != want {
			t.Errorf("%s %v: %v (present %t), want %v", name, labels, v, ok, want)
		}
	}
	const written = "bytes_written_bytes_total"
	tier := map[string]string{"tier": "hot"}
	u := storekit.Get[blob.Upload](t)(s.BeginUpload(ctx))
	n, err := u.Append(ctx, io.MultiReader(strings.NewReader("first"), failedReader{}))
	if n != 5 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short append: %d, %v", n, err)
	}
	assert(scrape(), written, tier, 5)
	u = storekit.Get[blob.Upload](t)(s.ResumeUpload(ctx, u.ID()))
	storekit.Same(t, "appended after resume", int64(4), storekit.Get[int64](t)(u.Append(ctx, strings.NewReader("last"))))
	assert(scrape(), written, tier, 9)
	info := storekit.Get[blob.Info](t)(u.Commit(ctx, blobtest.Digest([]byte("firstlast"))))
	sha := info.Digests.SHA256
	storekit.Same(t, "exists", true, storekit.Get[bool](t)(s.Exists(ctx, sha)))
	storekit.Same(t, "size", int64(9), storekit.Get[blob.Info](t)(s.Stat(ctx, sha)).Size)
	r, _, err := s.Open(ctx, sha)
	if err != nil {
		t.Fatal(err)
	}
	storekit.Same(t, "content", "firstlast", string(storekit.Get[[]byte](t)(io.ReadAll(r))))
	if scrape().Has("artifactweave_blob_bytes_read_bytes_total") {
		t.Fatal("counted read before close")
	}
	storekit.Must(t, r.Close())
	storekit.Must(t, s.Walk(ctx, func(blob.Info) error { return nil }))
	storekit.Must(t, s.Delete(ctx, sha))
	_, _, err = s.Open(ctx, sha)
	storekit.WantErr(t, err, blob.ErrNotFound)
	_, err = s.ResumeUpload(ctx, u.ID())
	storekit.WantErr(t, err, blob.ErrUploadUnknown)
	f := scrape()
	assert(f, written, tier, 9)
	assert(f, "bytes_read_bytes_total", tier, 9)
	for _, op := range []string{"begin_upload", "resume_upload", "commit", "stat", "exists", "open", "delete", "walk"} {
		labels := map[string]string{"tier": "hot", "operation": op}
		count := 1.0
		switch op {
		case "open", "resume_upload":
			count++
		}
		assert(f, "operation_duration_seconds_count", labels, count)
		labels["outcome"] = "ok"
		assert(f, "operations_total", labels, 1)
	}
	assert(f, "operations_total", map[string]string{"tier": "hot", "operation": "open", "outcome": "not_found"}, 1)
	assert(f, "operations_total", map[string]string{"tier": "hot", "operation": "resume_upload", "outcome": "error"}, 1)
	blobtest.Put(ctx, t, s, []byte("ordinary"))
	assert(scrape(), written, tier, 17)
}

type failedReader struct{}

func (failedReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

type (
	collector interface {
		DeleteForCollection(context.Context, string) error
	}
	capabilities struct{}
)

func (capabilities) PartSize() int64       { return 23 }
func (capabilities) Signs(v blob.Via) bool { return v == blob.ViaCDN }
func (capabilities) SignURL(context.Context, string, blob.SignOptions) (string, error) {
	return "signed", nil
}
func (capabilities) DeleteForCollection(context.Context, string) error { return blob.ErrNotFound }

func TestUnitOptionalInterfacesFollowTheStore(t *testing.T) {
	tel := telemetry(t)
	s := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	c := capabilities{}
	stores := []blob.Store{
		s,
		struct {
			blob.Store
			blob.Signer
		}{s, c},
		struct {
			blob.Store
			blob.PartSizer
		}{s, c},
		struct {
			blob.Store
			blob.Signer
			blob.PartSizer
		}{s, c, c},
		struct {
			blob.Store
			collector
		}{s, c},
		struct {
			blob.Store
			blob.Signer
			collector
		}{s, c, c},
		struct {
			blob.Store
			blob.PartSizer
			collector
		}{s, c, c},
		struct {
			blob.Store
			capabilities
		}{s, c},
	}
	for i, raw := range stores {
		t.Run(fmt.Sprintf("capabilities-%03b", i), func(t *testing.T) {
			wrapped := metered.Wrap(raw, tel.Meters(), "cold")
			signer, signs := wrapped.(blob.Signer)
			sizer, sizes := wrapped.(blob.PartSizer)
			remove, collects := wrapped.(collector)
			if signs != (i&1 != 0) || sizes != (i&2 != 0) || collects != (i&4 != 0) {
				t.Fatalf("signer %t, part sizer %t, collector %t", signs, sizes, collects)
			}
			if signs {
				storekit.Same(t, "signs CDN", true, signer.Signs(blob.ViaCDN))
				storekit.Same(t, "refuses storage", false, signer.Signs(blob.ViaStorage))
				storekit.Same(t, "signed URL", "signed", storekit.Get[string](t)(signer.SignURL(t.Context(), "", blob.SignOptions{Via: blob.ViaCDN})))
			}
			if sizes {
				storekit.Same(t, "part size", int64(23), sizer.PartSize())
			}
			if collects {
				storekit.WantErr(t, remove.DeleteForCollection(t.Context(), ""), blob.ErrNotFound)
			}
		})
	}
	var text strings.Builder
	storekit.Must(t, tel.WriteText(t.Context(), &text, nil))
	f := observetest.Parse(t, text.String())
	if v, ok := f.Value("artifactweave_blob_operations_total", map[string]string{"tier": "cold", "operation": "delete", "outcome": "not_found"}); !ok || v != 4 {
		t.Fatal(text.String())
	}
}

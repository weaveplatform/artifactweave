package releaseshttp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// envelopeItems answers Open from files, keyed "<repository>/<path>", and
// records what was asked; err fails every Open.
type envelopeItems struct {
	artifactsapi.BundleItems
	files  map[string]io.ReadCloser
	err    error
	opened []string
}

func (e *envelopeItems) Open(_ context.Context, repository, path string) (io.ReadCloser, error) {
	e.opened = append(e.opened, repository+"/"+path)
	if e.err != nil {
		return nil, e.err
	}
	if rc, ok := e.files[repository+"/"+path]; ok {
		return rc, nil
	}
	return nil, kernel.ErrNotFound
}

// tornReader fails after its first bytes, as a blob store that loses its
// backend mid-read.
type tornReader struct{ err error }

func (r tornReader) Read([]byte) (int, error) { return 0, r.err }

func (tornReader) Close() error { return nil }

// failingWriter is a response writer whose client has gone.
type failingWriter struct{ *httptest.ResponseRecorder }

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("the client has gone") }

func wantAnswer(t *testing.T, err error, status int, text string) {
	t.Helper()
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != status || (text != "" && typed.Message != text) {
		t.Fatalf("error = %v, want %d %q", err, status, text)
	}
}

// TestUnitLifecycleSignature: the signature read answers the stored bytes
// unchanged from the storing repository the query names, asks Read on the
// bundle before it opens anything, answers a version without a stored
// statement with the captured 404 and its path, and answers every other fault
// as a server error that names no cause. Without the artifacts port it is still not implemented.
func TestUnitLifecycleSignature(t *testing.T) {
	// The members are in an order, and with spacing, the generated type
	// would not write: the answer is the file, not a re-encoding of it.
	const stored = `{"signatures": [{"sig":"c2ln","keyid":"k"}],  "payloadType":"application/vnd.in-toto+json","payload":"e30="}`
	admin := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "admin"}, &accessapitest.Decider{Admin: true})
	str := func(s string) *string { return &s }
	request := func(project *string) lifecyclegen.GetBundleVersionSignatureRequestObject {
		return lifecyclegen.GetBundleVersionSignatureRequestObject{
			Name: "app", Version: "1.0.0", Params: lifecyclegen.GetBundleVersionSignatureParams{Project: project},
		}
	}
	items := func() *envelopeItems {
		return &envelopeItems{files: map[string]io.ReadCloser{
			"release-bundles-v2/app/1.0.0/release-bundle.json.evd":       io.NopCloser(strings.NewReader(stored)),
			"alpha-release-bundles-v2/app/1.0.0/release-bundle.json.evd": io.NopCloser(strings.NewReader(`{"payload":"alpha"}`)),
		}}
	}

	t.Run("the stored bytes", func(t *testing.T) {
		got, err := LifecycleAPI{Items: items()}.GetBundleVersionSignature(admin, request(nil))
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		if err := got.VisitGetBundleVersionSignatureResponse(rec); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" || rec.Body.String() != stored {
			t.Fatalf("answer = %d %q %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
		if err := got.VisitGetBundleVersionSignatureResponse(failingWriter{httptest.NewRecorder()}); err == nil {
			t.Fatal("a failed write of the envelope is not reported")
		}
	})
	t.Run("a project's storing repository", func(t *testing.T) {
		it := items()
		got, err := LifecycleAPI{Items: it}.GetBundleVersionSignature(admin, request(str("alpha")))
		if err != nil || string(got.(storedEnvelope)) != `{"payload":"alpha"}` {
			t.Fatalf("answer = %s, %v", got, err)
		}
		if len(it.opened) != 1 || it.opened[0] != "alpha-release-bundles-v2/app/1.0.0/release-bundle.json.evd" {
			t.Fatalf("opened %v", it.opened)
		}
	})
	t.Run("no stored statement", func(t *testing.T) {
		req := request(nil)
		req.Version = "2.0.0"
		_, err := LifecycleAPI{Items: items()}.GetBundleVersionSignature(admin, req)
		wantAnswer(t, err, http.StatusNotFound, "Path not found: release-bundles-v2/app/2.0.0/release-bundle.json.evd")
	})
	t.Run("a caller without Read", func(t *testing.T) {
		it := items()
		reader := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
		for _, version := range []string{"1.0.0", "2.0.0"} {
			req := request(nil)
			req.Version = version
			_, err := LifecycleAPI{Items: it}.GetBundleVersionSignature(reader, req)
			wantAnswer(t, err, http.StatusForbidden, "")
		}
		for name, ctx := range map[string]context.Context{
			"no caller": t.Context(),
			"anonymous": accessapi.WithCaller(t.Context(), kernel.Anonymous, &accessapitest.Decider{}),
		} {
			_, err := LifecycleAPI{Items: it}.GetBundleVersionSignature(ctx, request(nil))
			if !errors.Is(err, kernel.ErrUnauthenticated) {
				t.Fatalf("%s: error = %v, want 401", name, err)
			}
		}
		if len(it.opened) != 0 {
			t.Fatalf("a refused caller's read opened %v", it.opened)
		}
	})
	t.Run("a caller with Read on the bundle alone", func(t *testing.T) {
		holder := &accessapitest.Decider{AllowsFunc: func(
			rt accessapi.ResourceType, repo accessapi.Repo, path string, want accessapi.Actions,
		) bool {
			return rt == accessapi.ResourceReleaseBundle && repo.Key == "release-bundles-v2" &&
				strings.HasPrefix(path, "app/") && want == accessapi.ActionRead
		}}
		ctx := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "carol"}, holder)
		if _, err := (LifecycleAPI{Items: items()}).GetBundleVersionSignature(ctx, request(nil)); err != nil {
			t.Fatalf("a holder of Read is refused: %v", err)
		}
		req := request(nil)
		req.Name = "other"
		_, err := LifecycleAPI{Items: items()}.GetBundleVersionSignature(ctx, req)
		wantAnswer(t, err, http.StatusForbidden, "")
	})
	t.Run("faults", func(t *testing.T) {
		errStore := errors.New("the store is down")
		_, err := LifecycleAPI{Items: &envelopeItems{err: errStore}}.GetBundleVersionSignature(admin, request(nil))
		wantAnswer(t, err, http.StatusInternalServerError, "internal error")
		torn := &envelopeItems{files: map[string]io.ReadCloser{
			"release-bundles-v2/app/1.0.0/release-bundle.json.evd": tornReader{err: errStore},
		}}
		_, err = LifecycleAPI{Items: torn}.GetBundleVersionSignature(admin, request(nil))
		wantAnswer(t, err, http.StatusInternalServerError, "internal error")
	})
	t.Run("without the artifacts port", func(t *testing.T) {
		_, err := LifecycleAPI{}.GetBundleVersionSignature(admin, request(nil))
		if !errors.Is(err, apierror.ErrNotImplemented) {
			t.Fatalf("error = %v, want not implemented", err)
		}
	})
}

package huggingface_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit/kittest"
)

func TestAccXetChunkRangeLastModifiedSurvivesClockTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newXetWorld(t)
		published := time.Now().UTC().Format(http.TimeFormat)
		publishXetFixture(t, w, "hf")
		chunks := xetChunkURL(t, w, xetTokenFor(t, w, "hf", "acme/demo", "read", "reader"))
		head := w.do(http.MethodHead, chunks, "", "")
		wantStatus(t, head, http.StatusOK)
		time.Sleep(time.Second)
		get := w.do(http.MethodGet, chunks, "", "")
		wantStatus(t, get, http.StatusOK)
		if h, g := head.Header().Get("Last-Modified"), get.Header().Get("Last-Modified"); h != published || g != published {
			t.Fatalf("Last-Modified: HEAD %q, GET %q, want %q on both", h, g, published)
		}
	})
}

// TestAccXetChunkRangeAnswersConditionalsAsTheDownload: a Xet chunk range,
// which the CAS route encodes from the stored xorb on each request, answers If-Match and
// If-Unmodified-Since as the plain request, and a GET's Range with the part
// as before (#1438).
func TestAccXetChunkRangeAnswersConditionalsAsTheDownload(t *testing.T) {
	w := newXetWorld(t)
	publishXetFixture(t, w, "hf")
	chunks := xetChunkURL(t, w, xetTokenFor(t, w, "hf", "acme/demo", "read", "reader"))
	kittest.WantDownloadConditionals(t, "Xet chunk range",
		func(method string, headers ...string) *httptest.ResponseRecorder {
			return w.do(method, chunks, "", "", headers...)
		}, false)
}

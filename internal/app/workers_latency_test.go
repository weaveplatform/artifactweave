package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestAccWorkersUnmatchedDownloadLatency measures the EPIC-HOOK criterion
// that an operation no worker selects costs what it costs with Workers out
// of the way (#2268). In the real server, a download from lat-local is
// timed while the BEFORE_DOWNLOAD_REQUEST, BEFORE_DOWNLOAD and
// AFTER_DOWNLOAD workers, all filtered to lat-other, are enabled, and
// while they are disabled, which leaves no enabled worker for any of the
// three actions. The rounds alternate, so drift on a shared runner falls
// on both sides alike. The criterion says "within noise", so the bound is
// the measurement's own noise: the medians may differ by no more than the
// wider interquartile range of the two samples, plus a tenth of the
// baseline median. Nothing here is a fixed wall-clock bound.
func TestAccWorkersUnmatchedDownloadLatency(t *testing.T) {
	const password = "workers-latency-admin"
	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.Bootstrap.AdminPassword = password
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, slog.New(slog.DiscardHandler), ready) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	addr := "http://" + <-ready
	must := func(want int, method, path, body string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("admin", password)
		if strings.HasPrefix(body, "{") {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, resp.StatusCode, b, want)
		}
	}

	for _, key := range []string{"lat-local", "lat-other"} {
		must(200, http.MethodPut, "/artifactory/api/repositories/"+key, `{"rclass":"local","packageType":"generic"}`)
	}
	must(201, http.MethodPut, "/artifactory/lat-local/f.bin", strings.Repeat("x", 1024))
	actions := map[string]string{
		"lat-request": "BEFORE_DOWNLOAD_REQUEST", "lat-before": "BEFORE_DOWNLOAD", "lat-after": "AFTER_DOWNLOAD",
	}
	for key, action := range actions {
		def, _ := json.Marshal(map[string]any{
			"key": key, "action": action, "enabled": true,
			"sourceCode":     `export default async () => ({ status: 1, message: "" });`,
			"filterCriteria": map[string]any{"artifactFilterCriteria": map[string]any{"repoKeys": []string{"lat-other"}}},
		})
		must(201, http.MethodPost, "/worker/api/v1/workers", string(def))
	}
	// Helpers start when the first worker is enabled and stop with the
	// last, which would put process start-up into whichever side follows
	// a toggle. A GENERIC_EVENT worker that no download runs keeps the
	// pool up on both sides, so the sides differ only in the download
	// actions' workers.
	must(201, http.MethodPost, "/worker/api/v1/workers",
		`{"key":"lat-idle","action":"GENERIC_EVENT","enabled":true,"sourceCode":"export default async () => 1;"}`)
	setEnabled := func(on bool) {
		for key := range actions {
			body, _ := json.Marshal(map[string]any{"key": key, "enabled": on})
			must(200, http.MethodPut, "/worker/api/v1/workers", string(body))
		}
	}
	download := func() time.Duration {
		start := time.Now()
		must(200, http.MethodGet, "/artifactory/lat-local/f.bin", "")
		return time.Since(start)
	}

	const rounds, perRound = 12, 25
	for range perRound { // warm the connection, caches and the index
		download()
	}
	var unmatched, without []time.Duration
	for r := range rounds {
		// ABBA order: each condition goes first in half the rounds.
		order := []bool{true, false}
		if r%2 == 1 {
			order = []bool{false, true}
		}
		for _, on := range order {
			setEnabled(on)
			for range perRound {
				if d := download(); on {
					unmatched = append(unmatched, d)
				} else {
					without = append(without, d)
				}
			}
		}
	}

	mU, iqrU := medianIQR(unmatched)
	mW, iqrW := medianIQR(without)
	noise := max(iqrU, iqrW) + mW/10
	t.Logf("download median %v (IQR %v) with unmatched workers, %v (IQR %v) without; noise bound %v",
		mU, iqrU, mW, iqrW, noise)
	if mU-mW > noise {
		t.Fatalf("a download no worker selects took %v at the median, %v more than with no enabled worker, "+
			"past the noise of %v", mU, mU-mW, noise)
	}
}

// medianIQR returns the median and the interquartile range of samples.
func medianIQR(samples []time.Duration) (time.Duration, time.Duration) {
	s := slices.Clone(samples)
	slices.Sort(s)
	at := func(q float64) time.Duration { return s[int(q*float64(len(s)-1))] }
	return at(0.5), at(0.75) - at(0.25)
}

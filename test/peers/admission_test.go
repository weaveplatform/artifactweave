package peers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"
)

// Admission must not wait for SQLite's writer, and neither must the permission
// evaluation that follows it (issue 2893). Behind a held writer a read answers
// 200 before the release. A write is admitted, waits in its own handler, and
// answers 200 once the writer commits, even when the writer is held past the
// default 500ms budget deadline and past the five seconds these fixtures once
// allowed. Before issue 2045 the budget charge itself took the writer, so the
// long hold answered "API admission is temporarily unavailable" with 503.
func TestAccPeerFixtureAdmissionWithMetadataWriter(t *testing.T) {
	cluster := Start(t, Options{Instances: 1, Driver: SQLite})
	instance := cluster.Instances[0]
	store := instance.openStore(t)
	for _, tc := range []struct {
		name, repository string
		hold             time.Duration
	}{
		{"short_writer", "short-writer", time.Second}, {"long_writer", "long-writer", 6 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			locked := make(chan struct{})
			release := make(chan struct{})
			writerDone := make(chan struct{})
			var releaseOnce sync.Once
			unlock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unlock()
			var writerErr error
			go func() {
				writerErr = store.Tx(t.Context(), func(context.Context) error {
					close(locked)
					<-release
					return nil
				})
				close(writerDone)
			}()
			t.Cleanup(func() {
				unlock()
				select {
				case <-writerDone:
					if writerErr != nil && !errors.Is(writerErr, context.Canceled) {
						t.Errorf("writer: %v", writerErr)
					}
				case <-time.After(5 * time.Second):
					t.Error("metadata writer did not finish")
				}
			})
			select {
			case <-locked:
			case <-writerDone:
				t.Fatalf("writer could not acquire metadata: %v", writerErr)
			case <-time.After(5 * time.Second):
				t.Fatal("writer never acquired metadata")
			}
			// Under the SQLite busy timeout of ten seconds, so the handler
			// still gets the writer after the long hold.
			ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
			defer cancel()
			read, err := http.NewRequestWithContext(ctx, http.MethodGet, instance.URL+"/artifactory/api/repositories", nil)
			if err != nil {
				t.Fatal(err)
			}
			read.SetBasicAuth(AdminUser, instance.AdminPassword)
			response, err := cluster.client.Do(read)
			if err != nil {
				t.Fatalf("a read beside the held writer: %v", err)
			}
			body, readErr := io.ReadAll(response.Body)
			if err := errors.Join(readErr, response.Body.Close()); err != nil || response.StatusCode != http.StatusOK {
				t.Fatalf("a read beside the held writer=%d %s (%v), want 200", response.StatusCode, body, err)
			}

			wrote := make(chan struct{})
			var wroteOnce sync.Once
			ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) {
				wroteOnce.Do(func() { close(wrote) })
			}})
			request, err := http.NewRequestWithContext(ctx, http.MethodPut, instance.URL+"/artifactory/api/repositories/"+tc.repository,
				strings.NewReader(`{"rclass":"local","packageType":"generic"}`))
			if err != nil {
				t.Fatal(err)
			}
			request.SetBasicAuth(AdminUser, instance.AdminPassword)
			request.Header.Set("Content-Type", "application/json")
			type result struct {
				status int
				body   string
				err    error
			}
			responses := make(chan result, 1)
			go func() {
				response, err := cluster.client.Do(request)
				if err != nil {
					responses <- result{err: err}
					return
				}
				body, readErr := io.ReadAll(response.Body)
				closeErr := response.Body.Close()
				responses <- result{status: response.StatusCode, body: string(body), err: errors.Join(readErr, closeErr)}
			}()
			select {
			case <-wrote:
			case got := <-responses:
				t.Fatalf("request did not reach fixture: %+v", got)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			select {
			case got := <-responses:
				t.Fatalf("the write returned while metadata work held the writer: %+v", got)
			case <-time.After(tc.hold):
			}
			unlock()
			var got result
			select {
			case got = <-responses:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			unlock()
			select {
			case <-writerDone:
				if writerErr != nil {
					t.Fatal(writerErr)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if got.err != nil || got.status != http.StatusOK {
				t.Fatalf("admission=%d %s (%v), want 200", got.status, got.body, got.err)
			}
		})
	}
}

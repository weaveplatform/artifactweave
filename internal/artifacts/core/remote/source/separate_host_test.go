package source_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
)

// TestUnitSeparateHostContract: only a target outside the upstream, which gets
// no upstream credentials, may leave the upstream's availability alone.
func TestUnitSeparateHostContract(t *testing.T) {
	q := request(t, "")
	q.Resource.SeparateHost = true
	q.Resource.NoCrossOriginAuth = true
	q.Resource.ExternalURL = "https://database.example/latest"
	calls := 0
	s := source.Service{
		Resolve: identity,
		HTTP: backend(func(context.Context, source.Request, source.Permit) (source.Result, error) {
			calls++
			return stream(io.NopCloser(strings.NewReader("body"))), nil
		}),
	}
	result, err := s.Read(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	_ = result.Stream.Body.Close()
	for name, change := range map[string]func(*source.Resource){
		"no target":   func(r *source.Resource) { r.ExternalURL = "" },
		"credentials": func(r *source.Resource) { r.NoCrossOriginAuth = false },
	} {
		bad := q
		change(&bad.Resource)
		if _, err := s.Read(t.Context(), bad); !errors.Is(err, source.ErrInvalidRequest) || calls != 1 {
			t.Errorf("%s: %v after %d backend reads, want ErrInvalidRequest after 1", name, err, calls)
		}
	}
}

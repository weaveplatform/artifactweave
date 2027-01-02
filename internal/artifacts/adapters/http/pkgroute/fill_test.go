package pkgroute

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func answered(t *testing.T, err error) (int, string) {
	t.Helper()
	var answer *apierror.Error
	if !errors.As(err, &answer) {
		t.Fatalf("%v is no HTTP answer", err)
	}
	return answer.Status, answer.Message
}

// A refused cache fill reads as a miss to every lookup, also once it was
// mapped twice, and is answered with the missing right only on a request to
// the remote itself.
func TestUnitRefusedFillAnswers(t *testing.T) {
	denied := &source.CacheFillDenied{User: "reader", Repo: "up", Path: "index"}
	mapped := fmt.Errorf("read: %w", SourceError(SourceError(fmt.Errorf("fetch: %w", denied), false), true))
	if status, _ := answered(t, mapped); status != http.StatusNotFound ||
		errors.Is(mapped, kernel.ErrNotFound) || !IsFillRefusal(mapped) || !PassedOver(mapped) {
		t.Fatalf("a mapped refusal: %v", mapped)
	}
	const reason = "Rejected artifact download request: User reader is not permitted to deploy 'pkg/a.tgz' " +
		"into 'up-cache:pkg/a.tgz'."
	at := FillRefusedAt(mapped, "pkg/a.tgz")
	remote, member := Request{Repo: repo.Config{Class: repo.Remote}}, Request{Repo: repo.Config{Class: repo.Remote}}
	member.virtual = &repo.Config{Class: repo.Virtual}
	for _, c := range []struct {
		name    string
		request Request
		caller  *kernel.Principal
		err     error
		status  int
		message string
	}{
		{"remote", remote, &kernel.Principal{Name: "reader"}, at, 403, reason},
		{"anonymous", remote, &kernel.Principal{Name: "anonymous", Anonymous: true}, at, 401, "Unauthorized"},
		{"no caller", remote, nil, at, 401, "Unauthorized"},
		{"virtual", Request{Repo: repo.Config{Class: repo.Virtual}}, &kernel.Principal{Name: "reader"}, at, 404, "Not Found"},
		{"member", member, &kernel.Principal{Name: "reader"}, at, 404, "Not Found"},
		{"plain miss", remote, &kernel.Principal{Name: "reader"}, SourceError(kernel.ErrNotFound, false), 404, "Not Found"},
		{"document kept as a miss", remote, &kernel.Principal{Name: "reader"}, FillMissed(at), 404, "Not Found"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.WithValue(t.Context(), requestKey{}, c.request)
			if c.caller != nil {
				ctx = kernel.WithPrincipal(ctx, *c.caller)
			}
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
			if status, message := answered(t, FillAnswer(r, c.err)); status != c.status || message != c.message {
				t.Errorf("%d %q, want %d %q", status, message, c.status, c.message)
			}
		})
	}
	other := errors.New("other")
	if got := FillRefusedAt(other, "x"); !errors.Is(got, other) {
		t.Errorf("another failure restated: %v", got)
	}
	if got := FillMissed(other); !errors.Is(got, other) {
		t.Errorf("another failure missed: %v", got)
	}
}

package access_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitTokensRefreshListRevoke: Refresh keeps the description and
// revokes the old token, with the service's refusals as the contract's
// sentinels; List keeps only live tokens with the description, across
// store pages; RevokeID and RevokeRefresh revoke, and an unknown id or
// refresh token is not found.
func TestUnitTokensRefreshListRevoke(t *testing.T) {
	defer access.SetTokenPage(1)()
	w := newWorld(t)
	ctx := t.Context()
	tk := w.api.Tokens
	// The binding lists against the wall clock while the world's clock is
	// fixed, so the listed tokens outlive both.
	long := 10 * 365 * 24 * time.Hour
	issue := func(description string, refreshable bool) accessapi.IssuedToken {
		t.Helper()
		issued, err := tk.Issue(ctx, accessapi.TokenRequest{
			Username: "ann", ExpiresIn: &long, Refreshable: refreshable, ForceRevocable: true,
			Description: description,
		})
		if err != nil {
			t.Fatal(err)
		}
		return issued
	}
	first := issue("distribution", true)
	issue("other", false)
	third := issue("distribution", false)
	minute := time.Minute
	if _, err := tk.Issue(ctx, accessapi.TokenRequest{
		Username: "ann", ExpiresIn: &minute, Description: "distribution",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := tk.Refresh(ctx, accessapi.RefreshRequest{
		RefreshToken: first.RefreshToken, Username: "bob",
	}); !errors.Is(err, accessapi.ErrRefreshOtherUser) {
		t.Errorf("refresh as another user = %v", err)
	}
	if _, err := tk.Refresh(ctx, accessapi.RefreshRequest{
		RefreshToken: first.RefreshToken, TokenID: third.TokenID,
	}); !errors.Is(err, accessapi.ErrInvalidRefresh) {
		t.Errorf("refresh of another token = %v", err)
	}
	refreshed, err := tk.Refresh(ctx, accessapi.RefreshRequest{
		RefreshToken: first.RefreshToken, Username: "ANN", TokenID: first.TokenID,
	})
	if err != nil || refreshed.RefreshToken == "" || refreshed.TokenID == first.TokenID {
		t.Fatalf("Refresh = %+v, %v", refreshed, err)
	}
	if _, err := tk.Refresh(ctx, accessapi.RefreshRequest{
		RefreshToken: first.RefreshToken,
	}); !errors.Is(err, accessapi.ErrInvalidRefresh) {
		t.Errorf("a used refresh token = %v", err)
	}

	infos, err := tk.List(ctx, "distribution")
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(infos))
	for _, i := range infos {
		ids = append(ids, i.ID)
		if i.ID == refreshed.TokenID && (!i.Refreshable || !i.IssuedAt.Equal(now) ||
			i.Subject != i.Issuer+"/users/ann" || !i.ExpiresAt.Equal(now.Add(long))) {
			t.Errorf("info = %+v", i)
		}
	}
	slices.Sort(ids)
	want := []string{third.TokenID, refreshed.TokenID}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("listed %v, want %v", ids, want)
	}

	must(t, tk.RevokeID(ctx, third.TokenID))
	if err := tk.RevokeID(ctx, third.TokenID); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("RevokeID twice = %v", err)
	}
	must(t, tk.RevokeRefresh(ctx, refreshed.RefreshToken))
	if _, err := w.st.Tokens().Get(ctx, refreshed.TokenID); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("record after RevokeRefresh: %v", err)
	}
	if err := tk.RevokeRefresh(ctx, "unknown"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("RevokeRefresh unknown = %v", err)
	}

	// An API restriction refuses the refresh as itself.
	again := issue("distribution", true)
	if _, err := w.st.APIRestrictions().Put(ctx, port.APIRestriction{
		User: "ann", Actor: "admin", Reason: "test", Changed: now, Until: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tk.Refresh(ctx, accessapi.RefreshRequest{
		RefreshToken: again.RefreshToken,
	}); !errors.Is(err, kernel.ErrAPIRestricted) {
		t.Errorf("restricted refresh = %v", err)
	}

	canceled := canceledContext(ctx)
	if _, err := tk.List(canceled, "distribution"); err == nil {
		t.Error("List with a canceled context succeeded")
	}
	if _, err := tk.Refresh(canceled, accessapi.RefreshRequest{
		RefreshToken: again.RefreshToken,
	}); err == nil || errors.Is(err, accessapi.ErrInvalidRefresh) {
		t.Errorf("Refresh with a canceled context = %v", err)
	}
}

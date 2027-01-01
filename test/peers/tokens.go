package peers

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// Access is the access module over the instance's database, with its token
// service, as its own server builds it: a scenario issues tokens with the
// instance's keys, reads the token keys it shares and holds from its peers
// through API().TokenKeys, and rotates its keys. A rotation here reaches
// the server's peers only once the server restarts, since the re-share it
// triggers runs in the server's process.
func (in *Instance) Access(t testing.TB) *accesstest.Kit {
	t.Helper()
	return accesstest.Over(t, in.openStore(t), accesstest.WithTokens())
}

// adminBearer is the administrator's token for the instance's Access API,
// which takes no password. It is issued once, or again when renew is set,
// and through the scenario's own store handle: that write bypasses the
// server's feed, so the token never counts among the changes the instance's
// access stream carries.
func (in *Instance) adminBearer(t testing.TB, renew bool) string {
	t.Helper()
	in.bearerMu.Lock()
	defer in.bearerMu.Unlock()
	if in.bearer == "" || renew {
		issued, err := in.Access(t).API().Tokens.Issue(t.Context(), accessapi.TokenRequest{Username: AdminUser})
		if err != nil {
			t.Fatalf("peers: %s issues its administrator a token: %v", in.Name, err)
		}
		in.bearer = issued.AccessToken
	}
	return in.bearer
}

// SigningKeys reads every signing key row the instance holds, private keys
// included, so a scenario can require that no answer disclosed one and
// that no peer's key arrived with one. A scenario must never print them.
func (in *Instance) SigningKeys(t testing.TB) []accesstest.SigningKey {
	t.Helper()
	keys, err := in.openStore(t).Keys().SigningKeys(t.Context())
	if err != nil {
		t.Fatalf("peers: read %s's signing keys: %v", in.Name, err)
	}
	return keys
}

// Token reads the instance's token record id; ok is false while it holds
// none.
func (in *Instance) Token(t testing.TB, id string) (accesstest.Token, bool) {
	t.Helper()
	rec, err := in.openStore(t).Tokens().Get(t.Context(), id)
	if err != nil {
		return accesstest.Token{}, false
	}
	return rec, true
}

// PutToken stores rec as the instance's token record, as the access stream
// delivers a peer's (AFED-03): a scenario can then show which records a
// peer's key verifies without registering a target.
func (in *Instance) PutToken(t testing.TB, rec accesstest.Token) {
	t.Helper()
	if err := in.openStore(t).Tokens().Create(t.Context(), rec); err != nil {
		t.Fatalf("peers: store %s's token record: %v", in.Name, err)
	}
}

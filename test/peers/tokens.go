package peers

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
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

// PutToken stores rec as the instance's token record, as the delivery of a
// peer's token records will (AFED-03): a scenario can then show which
// records a peer's key verifies before that delivery exists.
func (in *Instance) PutToken(t testing.TB, rec accesstest.Token) {
	t.Helper()
	if err := in.openStore(t).Tokens().Create(t.Context(), rec); err != nil {
		t.Fatalf("peers: store %s's token record: %v", in.Name, err)
	}
}

package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Secret holds a client secret for sign-in. Every way of printing, logging
// or encoding it shows only that it is redacted, so logging a Provider or a
// Snapshot never leaks it; Reveal is the one way to the value.
type Secret struct{ value string }

const redacted = "[redacted]"

// SecretOf wraps a client secret.
func SecretOf(secret string) Secret { return Secret{secret} }

// Reveal returns the secret.
func (s Secret) Reveal() string { return s.value }

// IsZero reports whether no secret is stored.
func (s Secret) IsZero() bool { return s.value == "" }

func (Secret) String() string { return redacted }

// GoString keeps %#v from printing the field.
func (Secret) GoString() string { return redacted }

// LogValue keeps slog from printing the field.
func (Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalJSON keeps encoding/json from writing the value.
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// MarshalText keeps text encoders from writing the value.
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// General is the switches with the revision of their last write; the
// revision is empty while they were never written.
type General struct {
	accessapi.OAuthGeneral
	Revision string
}

// Provider is one provider with its sealed client secret and the revision of
// its last write.
type Provider struct {
	accessapi.OAuthProvider
	Secret   Secret
	Revision string
}

// Snapshot is the switches and every provider, by name, read in one guarded
// transaction, with a revision that changes whenever any of them does or a
// provider is added or removed.
type Snapshot struct {
	Revision  string
	General   General
	Providers []Provider
}

// Provider returns the provider named name.
func (s Snapshot) Provider(name string) (Provider, bool) {
	for _, p := range s.Providers {
		if p.Name == name {
			return p, true
		}
	}
	return Provider{}, false
}

// Source is the revisioned settings port that sign-in (OAUTH-02) reads: it
// keeps what it built from a Snapshot under its revisions and drops whatever
// a later revision no longer names. The port lives in core so the sign-in
// adapter depends on it and not the reverse (decision 0044).
type Source interface {
	Snapshot(ctx context.Context) (Snapshot, error)
}

var _ Source = Service{}

// errNoSnapshot refuses a Service built without the transaction and guard a
// consistent snapshot needs; no production binding does that.
var errNoSnapshot = errors.New("oauth: Snapshot needs Tx and Guard")

// Snapshot reads the settings in one transaction under the administration
// guard, which every write of them also holds, and so never pairs one
// write's settings with another's secret. The transaction joins one ctx
// carries, as every tx.Runner here does, so the internal password force-on,
// which counts the providers inside its own write, opens no second one.
func (s Service) Snapshot(ctx context.Context) (Snapshot, error) {
	if s.Tx == nil || s.Guard == nil {
		return Snapshot{}, fmt.Errorf("%w: %w", errNoSnapshot, kernel.ErrStore)
	}
	var (
		gen storedGeneral
		all []storedProvider
	)
	err := s.Tx.ReadTx(ctx, func(ctx context.Context) error {
		if err := s.Guard(ctx); err != nil {
			return fmt.Errorf("oauth: guard snapshot: %w", err)
		}
		var err error
		if gen, err = s.loadGeneral(ctx); err != nil {
			return err
		}
		all, err = s.providers(ctx)
		return err
	})
	if err != nil {
		return Snapshot{}, err //nolint:wrapcheck // the guard and store errors name themselves
	}
	h := sha256.New()
	_, _ = h.Write([]byte("general\x00" + gen.revision + "\x00"))
	out := Snapshot{General: General{OAuthGeneral: gen.general, Revision: gen.revision}}
	for _, st := range all {
		// validate refuses control characters in names, so the NUL
		// separators keep ("ab","c") and ("a","bc") apart.
		_, _ = h.Write([]byte(st.provider.Name + "\x00" + st.revision + "\x00"))
		out.Providers = append(out.Providers, Provider{
			OAuthProvider: st.provider, Secret: Secret{st.secret}, Revision: st.revision,
		})
	}
	out.Revision = hex.EncodeToString(h.Sum(nil))
	return out, nil
}

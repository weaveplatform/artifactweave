package signing

import (
	"context"
	"errors"
	"fmt"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Propagation report statuses (research 17, section 5).
const (
	StatusSuccess        = "SUCCESS"
	StatusPartialSuccess = "PARTIAL_SUCCESS"
	StatusFailure        = "FAILURE"
	StatusNotRequested   = "PROPAGATION_NOT_REQUESTED"
	StatusNoKey          = "NO_GPG_KEY_TO_PROPAGATE"
)

// Report is the outcome of pushing signing keys to the edges.
type Report struct {
	Message string
	Status  string
	Details []ReportDetail
}

// ReportDetail is the outcome for one edge and key.
type ReportDetail struct {
	JPDID    string
	Name     string
	KeyAlias string
	Status   string
}

// Propagator pushes the public halves of the keys with aliases to every
// edge, which add them to the keys they trust. EdgePropagator implements
// it.
type Propagator interface {
	Propagate(ctx context.Context, aliases []string) (Report, error)
}

// KeyPair is a key as an upload names it. Passphrase unlocks PrivateKey and
// is stored with it.
type KeyPair struct {
	Alias      string
	PublicKey  string
	PrivateKey string
	Passphrase string
}

// Upload is a key upload in either body form: the wrapped form sets Key
// (and Vault when the key was sent as vault_data), the flat form Flat. The
// propagation and default flags sit at the top level of both.
type Upload struct {
	Key                      *KeyPair
	Vault                    bool
	Flat                     KeyPair
	Propagate                bool
	FailOnPropagationFailure bool
	SetAsDefault             bool
}

// Normalise returns the key the upload carries: the wrapped key when one is
// sent, the flat fields otherwise. A key sent as vault_data, and a missing
// alias, public key or private key, match kernel.ErrInvalid.
func (u Upload) Normalise() (KeyPair, error) {
	if u.Vault {
		return KeyPair{}, invalid("keys read from a vault are not supported; send public_key and private_key")
	}
	k := u.Flat
	if u.Key != nil {
		k = *u.Key
	}
	switch {
	case strings.TrimSpace(k.Alias) == "":
		return KeyPair{}, invalid("a key alias is required")
	case strings.TrimSpace(k.PublicKey) == "":
		return KeyPair{}, invalid("a public key is required")
	case strings.TrimSpace(k.PrivateKey) == "":
		return KeyPair{}, invalid("a private key is required")
	}
	return k, nil
}

// Keys manages the bundle signing keys over the access module's store
// (decision 0023), signs with them and propagates them to the edges. A nil
// Propagator is an EdgePropagator over Store with no edge.
type Keys struct {
	Store      accessapi.BundleSigningKeys
	Propagator Propagator
}

// Upload stores the key u carries and answers the propagation report. The
// first key, or one sent with SetAsDefault, becomes the default. Without
// Propagate the report is PROPAGATION_NOT_REQUESTED; with it the report is
// the propagation's. With FailOnPropagationFailure too, a propagation that
// is not SUCCESS removes the key again and the upload is refused with the
// report's message. A taken alias and key material that does not check
// match kernel.ErrInvalid.
func (s Keys) Upload(ctx context.Context, u Upload) (Report, error) {
	k, err := u.Normalise()
	if err != nil {
		return Report{}, err
	}
	_, err = s.Store.Add(ctx, accessapi.BundleSigningKey{
		Alias: k.Alias, PublicKey: k.PublicKey, PrivateKey: k.PrivateKey, Passphrase: k.Passphrase,
		IsDefault: u.SetAsDefault,
	})
	if err != nil {
		return Report{}, refusal(err, k.Alias)
	}
	if !u.Propagate {
		return Report{Status: StatusNotRequested}, nil
	}
	report, err := s.propagator().Propagate(ctx, []string{k.Alias})
	failed := err != nil || (report.Status != StatusSuccess && report.Status != StatusNotRequested)
	if !failed || !u.FailOnPropagationFailure {
		if err != nil {
			return Report{}, fmt.Errorf("signing: propagate key: %w", err)
		}
		return report, nil
	}
	// The key is taken back out so that a refused upload stores nothing.
	if derr := s.Store.Delete(ctx, k.Alias); derr != nil {
		return Report{}, fmt.Errorf("signing: remove the key after failed propagation: %w", derr)
	}
	if err != nil {
		return Report{}, fmt.Errorf("signing: propagate key: %w", err)
	}
	return Report{}, invalid("the key was not stored: " + report.Message)
}

func (s Keys) propagator() Propagator {
	if s.Propagator != nil {
		return s.Propagator
	}
	return EdgePropagator{Keys: s.Store}
}

// Propagate pushes the key with alias, or every key when all is true (all
// wins), to every edge and answers the report (keys/pgp/propagate). No key
// to send, an unknown or empty alias included, is NO_GPG_KEY_TO_PROPAGATE.
func (s Keys) Propagate(ctx context.Context, alias string, all bool) (Report, error) {
	var aliases []string
	switch {
	case all:
		keys, err := s.Store.List(ctx)
		if err != nil {
			return Report{}, fromAccess(err)
		}
		for _, k := range keys {
			aliases = append(aliases, k.Alias)
		}
	case alias != "":
		aliases = []string{alias}
	}
	if len(aliases) == 0 {
		return Report{Status: StatusNoKey, Message: MessageNoKey}, nil
	}
	return s.propagator().Propagate(ctx, aliases) //nolint:wrapcheck // the propagator names what it read
}

// refusal maps the access store's errors: a taken alias is a refusal of the
// request (400), as JFrog answers it; the rest pass through.
func refusal(err error, alias string) error {
	if errors.Is(err, kernel.ErrConflict) {
		return invalid(fmt.Sprintf("the alias %q is already taken", alias))
	}
	return fromAccess(err)
}

// Default returns the default key; kernel.ErrNotFound when no key is.
func (s Keys) Default(ctx context.Context) (accessapi.BundleSigningKey, error) {
	return s.Store.Default(ctx) //nolint:wrapcheck // the contract's errors carry the status
}

// Get returns the key with alias; kernel.ErrNotFound when there is none.
func (s Keys) Get(ctx context.Context, alias string) (accessapi.BundleSigningKey, error) {
	return s.Store.Get(ctx, alias) //nolint:wrapcheck // the contract's errors carry the status
}

// List returns every key ordered by alias.
func (s Keys) List(ctx context.Context) ([]accessapi.BundleSigningKey, error) {
	return s.Store.List(ctx) //nolint:wrapcheck // the contract's errors carry the status
}

// Rename moves the key at alias to newAlias, keeping its material and
// default flag, and returns it. kernel.ErrNotFound for an unknown alias;
// kernel.ErrInvalid for a blank or taken newAlias.
func (s Keys) Rename(ctx context.Context, alias, newAlias string) (accessapi.BundleSigningKey, error) {
	if strings.TrimSpace(newAlias) == "" {
		return accessapi.BundleSigningKey{}, invalid("a new alias is required in alias or new_alias")
	}
	if err := s.Store.Rename(ctx, alias, newAlias); err != nil {
		return accessapi.BundleSigningKey{}, refusal(err, newAlias)
	}
	return s.Store.Get(ctx, newAlias) //nolint:wrapcheck // the contract's errors carry the status
}

// Delete removes the key with alias; kernel.ErrNotFound when there is none.
func (s Keys) Delete(ctx context.Context, alias string) error {
	return s.Store.Delete(ctx, alias) //nolint:wrapcheck // the contract's errors carry the status
}

// Sign signs canonical with the key alias names, or the default key when
// alias is empty, choosing the passphrase as Sign does, and returns the
// detached signature with the key that made it. kernel.ErrNotFound when
// there is no such key; kernel.ErrInvalid when it does not unlock.
func (s Keys) Sign(ctx context.Context, alias, passphrase string, canonical []byte) ([]byte, accessapi.BundleSigningKey, error) {
	var (
		key accessapi.BundleSigningKey
		err error
	)
	if alias == "" {
		key, err = s.Store.Default(ctx)
	} else {
		key, err = s.Store.Get(ctx, alias)
	}
	if err != nil {
		return nil, accessapi.BundleSigningKey{}, err //nolint:wrapcheck // the contract's errors carry the status
	}
	signature, err := Sign(canonical, key, passphrase)
	if err != nil {
		return nil, accessapi.BundleSigningKey{}, err
	}
	return signature, key, nil
}

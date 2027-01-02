package saml

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Setting is one setting as sign-in reads it, with the revision that changes
// on every write of it.
type Setting struct {
	accessapi.SAMLSetting
	Revision string
}

// Snapshot is every setting by name and the general switch, read in one
// guarded transaction, with a revision that changes whenever any of them
// does or one is added or removed.
type Snapshot struct {
	Revision string
	General  accessapi.SAMLGeneral
	// GeneralRevision changes on every write of the general switch, and not
	// when the SP key is first stored.
	GeneralRevision string
	Settings        []Setting
}

// Setting returns the setting named name.
func (s Snapshot) Setting(name string) (Setting, bool) {
	for _, st := range s.Settings {
		if st.Name == name {
			return st, true
		}
	}
	return Setting{}, false
}

// Source is the revisioned settings port of SAML sign-in (SAML-02): it reads
// a Snapshot, keeps what it built from it under its revisions, and drops
// whatever a later revision no longer names. The port lives in core so the
// protocol adapter depends on it and not the reverse (decision 0044).
type Source interface {
	Snapshot(ctx context.Context) (Snapshot, error)
}

var _ Source = Service{}

// errNoSnapshot refuses a Service built without the transaction and guard a
// consistent snapshot needs; no production binding does that.
var errNoSnapshot = errors.New("saml: Snapshot needs Tx and Guard")

// Snapshot reads every setting in its own transaction under the
// administration guard, which every setting write also holds, so the
// documents it returns belong to one committed state.
func (s Service) Snapshot(ctx context.Context) (Snapshot, error) {
	if s.Tx == nil || s.Guard == nil {
		return Snapshot{}, fmt.Errorf("%w: %w", errNoSnapshot, kernel.ErrStore)
	}
	var out Snapshot
	err := s.Tx.ReadTx(ctx, func(ctx context.Context) error {
		if err := s.Guard(ctx); err != nil {
			return fmt.Errorf("saml: guard snapshot: %w", err)
		}
		var err error
		out, err = s.Current(ctx)
		return err
	})
	if err != nil {
		return Snapshot{}, err //nolint:wrapcheck // the guard and store errors name themselves
	}
	return out, nil
}

// Current reads the snapshot in the transaction ctx carries, or in the
// store's own short reads when it carries none: publication rechecks a
// provider's settings inside its guarded transaction, which a second
// transaction would deadlock on SQLite.
func (s Service) Current(ctx context.Context) (Snapshot, error) {
	all, err := s.all(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	g, err := s.readGeneral(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	general := g.doc
	h := sha256.New()
	// validate refuses control characters in names, so the NUL separators
	// keep ("ab","c") and ("a","bc") apart.
	_, _ = fmt.Fprintf(h, "general\x00%t\x00%s\x00", general.Enable, general.Revision)
	out := Snapshot{
		General:         accessapi.SAMLGeneral{Enable: general.Enable, CertificatePresent: g.key != ""},
		GeneralRevision: general.Revision, Settings: make([]Setting, 0, len(all)),
	}
	for _, st := range all {
		_, _ = h.Write([]byte(st.setting.Name + "\x00" + st.revision + "\x00"))
		out.Settings = append(out.Settings, Setting{SAMLSetting: st.setting, Revision: st.revision})
	}
	out.Revision = hex.EncodeToString(h.Sum(nil))
	return out, nil
}

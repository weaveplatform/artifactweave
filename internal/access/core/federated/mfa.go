package federated

import (
	"context"
	"errors"
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// MFA is the MFA policy decision and TOTP enrolment (research 44, XR-17 to
// XR-24). A user's status is derived, never stored: NONE while Enabled is
// off or for a user of a realm whose IdP applies its own MFA, VERIFY with a
// confirmed enrolment, and ENROLL otherwise. So turning MFA on makes every
// internal, LDAP and Crowd user ENROLL at once, a reset makes the user
// ENROLL, and turning it off makes everyone NONE, as XR-17's transitions
// say, without writing every user row.
//
// Every method but Status, StatusOf and Required runs one guarded transaction
// and does no I/O outside the store; Status and Required join the
// transaction ctx carries, and StatusOf runs its own without the guard.
type MFA struct {
	Store port.Store
	// Guard is the administration guard the identity writes hold.
	Guard func(context.Context) error
	// Now supplies the time; nil means time.Now.
	Now func() time.Time
	// Enabled is mfa.enabled (XR-18).
	Enabled bool
	// Failed counts a wrong code toward the lock policy and the login
	// suspension (XR-20), after the transaction; bound to
	// (*authn.Authenticator).RecordFailedCode. Nil counts nothing.
	Failed func(ctx context.Context, user string)
}

// Enrolment is a begun enrolment: the Key URI and the base32 secret, which
// the enrolment page shows once.
type Enrolment struct{ URI, Secret string }

func (m *MFA) now() time.Time {
	if m.Now == nil {
		return time.Now()
	}
	return m.Now()
}

// tx runs f in a guarded transaction.
func (m *MFA) tx(ctx context.Context, f func(ctx context.Context) error) error {
	return m.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // callers wrap
		if err := m.Guard(ctx); err != nil {
			return fmt.Errorf("mfa: guard: %w", err)
		}
		return f(ctx)
	})
}

// user is the stored, enabled user name names, of a realm MFA covers.
func (m *MFA) user(ctx context.Context, name string) (model.User, error) {
	u, err := m.Store.Users().Get(ctx, model.FoldUsername(name))
	if err != nil {
		return model.User{}, fmt.Errorf("mfa: user %s: %w", name, err)
	}
	if u.Status != "" && u.Status != model.UserEnabled {
		return model.User{}, kernel.ErrBadCredentials
	}
	if !model.MFARealm(u.Realm) {
		return model.User{}, accessapi.ErrMFARealm
	}
	return u, nil
}

// Status is u's MFA status (XR-17). It reads the enrolment only when MFA
// applies to u.
func (m *MFA) Status(ctx context.Context, u model.User) (model.MFAStatus, error) {
	if !m.Enabled || !model.MFARealm(u.Realm) {
		return model.MFANone, nil
	}
	e, err := m.Store.MFA().Get(ctx, u.Name)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.MFAEnroll, nil
	case err != nil:
		return "", fmt.Errorf("mfa: enrolment of %s: %w", u.Name, err)
	case !e.Confirmed:
		return model.MFAEnroll, nil
	}
	return model.MFAVerify, nil
}

// StatusOf is the MFA status of the stored user named user, read with the
// user in one transaction. It is an administrator's read, so unlike the
// methods that act for the user it takes no guard and answers for a disabled
// user and for a user of an SSO realm.
func (m *MFA) StatusOf(ctx context.Context, user string) (model.MFAStatus, error) {
	var out model.MFAStatus
	err := m.Store.ReadTx(ctx, func(ctx context.Context) error {
		u, err := m.Store.Users().Get(ctx, model.FoldUsername(user))
		if err != nil {
			return fmt.Errorf("mfa status of %s: %w", user, err)
		}
		out, err = m.Status(ctx, u)
		return err
	})
	return out, err //nolint:wrapcheck // wrapped above
}

// Required is what a password sign-in by p needs before it may approve
// anything: NONE while MFA is off, else p's status. A password sign-in as a
// user of an SSO realm is refused with accessapi.ErrMFARealm: MFA covers the
// sign-in, yet such a user has no enrolment to verify (decision 21). Any
// error refuses: the caller fails closed.
func (m *MFA) Required(ctx context.Context, p kernel.Principal) (model.MFAStatus, error) {
	if !m.Enabled {
		return model.MFANone, nil
	}
	u, err := m.Store.Users().Get(ctx, model.FoldUsername(p.Name))
	if err != nil {
		return "", fmt.Errorf("mfa: user %s: %w", p.Name, err)
	}
	if !model.MFARealm(u.Realm) {
		return "", accessapi.ErrMFARealm
	}
	return m.Status(ctx, u)
}

// Begin starts name's enrolment with a fresh secret, replacing one begun
// earlier and never confirmed. A confirmed enrolment answers
// accessapi.ErrMFAEnrolled.
func (m *MFA) Begin(ctx context.Context, name string) (Enrolment, error) {
	if !m.Enabled {
		return Enrolment{}, accessapi.ErrMFAOff
	}
	var out Enrolment
	err := m.tx(ctx, func(ctx context.Context) error {
		u, err := m.user(ctx, name)
		if err != nil {
			return err
		}
		e, err := m.Store.MFA().Get(ctx, u.Name)
		switch {
		case err == nil && e.Confirmed:
			return accessapi.ErrMFAEnrolled
		case err != nil && !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("mfa: enrolment of %s: %w", u.Name, err)
		}
		secret := newTOTPSecret()
		if err := m.Store.MFA().Put(ctx, model.MFAEnrolment{User: u.Name, Secret: secret, Created: m.now()}); err != nil {
			return fmt.Errorf("mfa: begin enrolment of %s: %w", u.Name, err)
		}
		text := totpEncoding.EncodeToString(secret)
		out = Enrolment{URI: otpauthURI(totpIssuer, u.Name, text), Secret: text}
		return nil
	})
	return out, err //nolint:wrapcheck // the sentinels above, or wrapped store errors
}

// Confirm completes name's begun enrolment with a code from the
// authenticator, recording the code's step as used. A wrong code answers
// accessapi.ErrMFACode and counts (XR-20).
func (m *MFA) Confirm(ctx context.Context, name, code string) error {
	if !m.Enabled {
		return accessapi.ErrMFAOff
	}
	wrong := false
	err := m.tx(ctx, func(ctx context.Context) error {
		u, err := m.user(ctx, name)
		if err != nil {
			return err
		}
		e, err := m.Store.MFA().Get(ctx, u.Name)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return accessapi.ErrMFANotEnrolling
		case err != nil:
			return fmt.Errorf("mfa: enrolment of %s: %w", u.Name, err)
		case e.Confirmed:
			return accessapi.ErrMFAEnrolled
		}
		step, ok := verifyTOTP(e.Secret, code, m.now(), totpPeriod, totpWindow)
		if !ok {
			wrong = true
			return accessapi.ErrMFACode
		}
		e.Confirmed, e.LastStep = true, step
		if err := m.Store.MFA().Put(ctx, e); err != nil {
			return fmt.Errorf("mfa: confirm enrolment of %s: %w", u.Name, err)
		}
		return nil
	})
	if wrong && m.Failed != nil {
		m.Failed(ctx, model.FoldUsername(name))
	}
	return err //nolint:wrapcheck // the sentinels above, or wrapped store errors
}

// Verify checks a code for name's confirmed enrolment and uses its step. It
// answers false for a wrong code, a code for a step already used and a lost
// race for one, and true only when this call advanced the step. Only a
// wrong code counts (XR-20): a replay proves the code was known. An error is
// a store or guard failure, or an account that may not sign in.
func (m *MFA) Verify(ctx context.Context, name, code string) (bool, error) {
	if !m.Enabled {
		return false, accessapi.ErrMFAOff
	}
	ok, wrong := false, false
	err := m.tx(ctx, func(ctx context.Context) error {
		u, err := m.user(ctx, name)
		if err != nil {
			return err
		}
		e, err := m.Store.MFA().Get(ctx, u.Name)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("mfa: enrolment of %s: %w", u.Name, err)
		case !e.Confirmed:
			return nil
		}
		step, matched := verifyTOTP(e.Secret, code, m.now(), totpPeriod, totpWindow)
		if !matched {
			wrong = true
			return nil
		}
		// The window check came first and only the matched step is stored:
		// Advance's affected row decides, so two requests with one code
		// cannot both pass.
		if ok, err = m.Store.MFA().Advance(ctx, u.Name, step); err != nil {
			return fmt.Errorf("mfa: use step of %s: %w", u.Name, err)
		}
		return nil
	})
	if err != nil {
		return false, err //nolint:wrapcheck // the sentinels above, or wrapped store errors
	}
	if wrong && m.Failed != nil {
		m.Failed(ctx, model.FoldUsername(name))
	}
	return ok, nil
}

// Reset deletes name's enrolment (XR-21), leaving the user ENROLL while MFA
// applies. kernel.ErrNotFound when no such user is stored.
func (m *MFA) Reset(ctx context.Context, name string) error {
	return m.tx(ctx, func(ctx context.Context) error {
		u, err := m.Store.Users().Get(ctx, model.FoldUsername(name))
		if err != nil {
			return fmt.Errorf("mfa: user %s: %w", name, err)
		}
		if err := m.Store.MFA().Delete(ctx, u.Name); err != nil {
			return fmt.Errorf("mfa: reset %s: %w", u.Name, err)
		}
		return nil
	})
}

// ClearWhenOff deletes every enrolment while MFA is off, as turning it off
// does in 7.x (XR-17): turning it on again starts everyone at ENROLL rather
// than reviving old secrets. It reports how many it deleted, and does
// nothing while MFA is on.
func (m *MFA) ClearWhenOff(ctx context.Context) (int64, error) {
	if m.Enabled {
		return 0, nil
	}
	var n int64
	err := m.tx(ctx, func(ctx context.Context) error {
		var err error
		n, err = m.Store.MFA().DeleteAll(ctx)
		return err //nolint:wrapcheck // wrapped below
	})
	if err != nil {
		return 0, fmt.Errorf("mfa: clear enrolments: %w", err)
	}
	return n, nil
}

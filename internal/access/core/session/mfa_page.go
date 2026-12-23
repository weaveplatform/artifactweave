package session

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

const (
	// enrolmentLifetime matches the aw_mfa_session cookie's Max-Age: an
	// unconfirmed secret expires with its page (research 44, XR-19).
	enrolmentLifetime = 5 * time.Minute
	maxEnrolments     = 1024
)

// errMFAPageUnbound refuses a page built without its MFA policy.
var errMFAPageUnbound = errors.New("mfa page: no MFA policy is bound")

// MFAPagesDeps is what the enrolment page needs; the access module binds it
// over the same authenticator, store and guard as the approval service.
type MFAPagesDeps struct {
	// Authenticate verifies a password with WithUIRequest and
	// WithApprovalLogin, outside any transaction.
	Authenticate func(ctx context.Context, name, password string) (kernel.Principal, error)
	Store        tx.Runner
	Guard        func(context.Context) error
	Auth         accessapi.Authenticator
	// Eligible refuses a browser sign-in the approval page refuses too,
	// such as a disable_ui_access user (XR-19).
	Eligible func(context.Context, kernel.Principal) error
	// Required is federated.MFA.Required, in the guarded transaction; nil
	// refuses every sign-in.
	Required func(context.Context, kernel.Principal) (MFAState, error)
	// Begin and Confirm are federated.MFA's, each in its own guarded
	// transaction; nil refuses.
	Begin   func(ctx context.Context, user string) (uri, secret string, err error)
	Confirm func(ctx context.Context, user, code string) error
	Now     func() time.Time
}

// enrolment is one page session: the user whose enrolment it began, the
// digest of its CSRF value, and the wrong codes it took.
type enrolment struct {
	user       string
	csrf       string
	expires    time.Time
	wrongCodes int
	busy       bool
}

// MFAPages is the enrolment page's process-local state
// (accessapi.MFAPage): at most maxEnrolments sessions, each keyed by the
// digest of its cookie, so a dump of the map holds no usable capability.
type MFAPages struct {
	d       MFAPagesDeps
	mu      sync.Mutex
	entries map[string]*enrolment
}

// NewMFAPages returns an empty page state over d. Nothing in d is called
// until a request arrives.
func NewMFAPages(d MFAPagesDeps) *MFAPages {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Required == nil {
		d.Required = func(context.Context, kernel.Principal) (MFAState, error) { return MFAOff, errMFAPageUnbound }
	}
	if d.Begin == nil {
		d.Begin = func(context.Context, string) (string, string, error) { return "", "", errMFAPageUnbound }
	}
	if d.Confirm == nil {
		d.Confirm = func(context.Context, string, string) error { return errMFAPageUnbound }
	}
	return &MFAPages{d: d, entries: map[string]*enrolment{}}
}

// Login verifies the password, rechecks the account under the guard and
// answers by its status: VERIFY is enrolled and gets no session; ENROLL
// begins an enrolment and gets the secret once, with a new session.
func (m *MFAPages) Login(ctx context.Context, name, password string) (accessapi.MFAView, error) {
	p, err := m.d.Authenticate(ctx, name, password)
	if err != nil {
		return accessapi.MFAView{}, fmt.Errorf("mfa page credentials: %w", err)
	}
	var (
		current kernel.Principal
		state   MFAState
	)
	err = m.d.Store.Tx(ctx, func(ctx context.Context) error {
		if err := m.d.Guard(ctx); err != nil {
			return fmt.Errorf("mfa page authority: %w", err)
		}
		var err error
		if current, err = m.d.Auth.Current(ctx, p); err != nil {
			return fmt.Errorf("mfa page current identity: %w", err)
		}
		if current.Anonymous || !current.Password || current.Identity != kernel.IdentityStored {
			// A transient user has no row to hold a secret.
			return accessapi.ErrNativeLogin
		}
		if err := m.d.Eligible(ctx, current); err != nil {
			return fmt.Errorf("mfa page browser eligibility: %w", err)
		}
		state, err = m.d.Required(ctx, current)
		return err
	})
	if err != nil {
		return accessapi.MFAView{}, err //nolint:wrapcheck // the refusals above, or wrapped store errors
	}
	switch state {
	case MFACode:
		return accessapi.MFAView{User: current.Name, Enrolled: true}, nil
	case MFAOff:
		return accessapi.MFAView{}, accessapi.ErrMFAOff
	case MFAEnrol:
	default:
		return accessapi.MFAView{}, accessapi.ErrNativeLogin
	}
	m.mu.Lock()
	m.purge()
	full := len(m.entries) >= maxEnrolments
	m.mu.Unlock()
	if full {
		// Refused before a secret is written: a full page writes nothing.
		return accessapi.MFAView{}, accessapi.ErrNativeCapacity
	}
	uri, secretText, err := m.d.Begin(ctx, current.Name)
	if err != nil {
		return accessapi.MFAView{}, fmt.Errorf("mfa page enrolment: %w", err)
	}
	cookie, csrf := secret(), secret()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purge()
	if len(m.entries) >= maxEnrolments {
		return accessapi.MFAView{}, accessapi.ErrNativeCapacity
	}
	m.entries[digest(cookie)] = &enrolment{user: current.Name, csrf: digest(csrf), expires: m.d.Now().Add(enrolmentLifetime)}
	return accessapi.MFAView{Session: cookie, CSRF: csrf, User: current.Name, URI: uri, Secret: secretText}, nil
}

// purge drops expired sessions no call holds. Callers hold m.mu.
func (m *MFAPages) purge() {
	now := m.d.Now()
	for k, e := range m.entries {
		if !e.busy && !now.Before(e.expires) {
			delete(m.entries, k)
		}
	}
}

// claim reserves the live session cookie names whose CSRF value is csrf.
func (m *MFAPages) claim(cookie, csrf string) (*enrolment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[digest(cookie)]
	if cookie == "" || e == nil || e.busy || !m.d.Now().Before(e.expires) || !same(digest(csrf), e.csrf) {
		return nil, accessapi.ErrNativeLogin
	}
	e.busy = true
	return e, nil
}

// Confirm completes the session's enrolment. The session ends on success
// and on the fifth wrong code; a wrong code also counts toward the lock
// policy (Confirm's binding counts it).
func (m *MFAPages) Confirm(ctx context.Context, cookie, csrf, code string) (accessapi.MFAView, error) {
	e, err := m.claim(cookie, csrf)
	if err != nil {
		return accessapi.MFAView{}, err
	}
	err = m.d.Confirm(ctx, e.user, code)
	m.mu.Lock()
	defer m.mu.Unlock()
	e.busy = false
	switch {
	case errors.Is(err, accessapi.ErrMFACode):
		e.wrongCodes++
		if e.wrongCodes >= maxWrongCodes {
			delete(m.entries, digest(cookie))
		}
		return accessapi.MFAView{}, err //nolint:wrapcheck // the sentinel itself
	case err != nil:
		return accessapi.MFAView{}, fmt.Errorf("mfa page confirmation: %w", err)
	}
	delete(m.entries, digest(cookie))
	return accessapi.MFAView{User: e.user, Enrolled: true}, nil
}

// Logout ends the session.
func (m *MFAPages) Logout(cookie, csrf string) error {
	if _, err := m.claim(cookie, csrf); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, digest(cookie))
	return nil
}

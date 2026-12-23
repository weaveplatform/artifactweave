package api

import (
	"context"
	"errors"
	"fmt"
)

// The refusals of MFA enrolment and challenge (research 44, XR-17 to XR-23).
// Each wraps ErrMFA, so a caller that answers every MFA refusal alike tests
// that alone.
var (
	// ErrMFA is the base of every MFA refusal.
	ErrMFA = errors.New("mfa")
	// ErrMFAOff refuses enrolment while mfa.enabled is off.
	ErrMFAOff = fmt.Errorf("%w: multi-factor authentication is not enabled", ErrMFA)
	// ErrMFARealm refuses a user of a realm whose IdP enforces its own MFA:
	// SAML, OAuth and HTTP SSO users (XR-23).
	ErrMFARealm = fmt.Errorf("%w: this account signs in through its identity provider, which applies its own MFA", ErrMFA)
	// ErrMFAEnrolled refuses a second enrolment; an administrator's reset
	// is the recovery (XR-21).
	ErrMFAEnrolled = fmt.Errorf("%w: already enrolled", ErrMFA)
	// ErrMFANotEnrolling refuses a confirmation with no enrolment begun.
	ErrMFANotEnrolling = fmt.Errorf("%w: no enrolment in progress", ErrMFA)
	// ErrMFACode refuses a wrong code.
	ErrMFACode = fmt.Errorf("%w: the code is not valid", ErrMFA)
)

// ErrNativeMFAEnroll refuses an approval page sign-in by a user who must
// enrol first (status ENROLL, XR-23): the page sends them to /ui/mfa. It
// wraps ErrNativeLogin, so every caller that refuses that refuses this.
var ErrNativeMFAEnroll = fmt.Errorf("%w: enrol in multi-factor authentication first", ErrNativeLogin)

// MFA is the administrator's view of users' MFA (research 44, XR-17 and
// XR-21). Each call runs its own guarded transaction.
type MFA interface {
	// Status is the user's mfaStatus as 7.161.26 spells it: NONE, ENROLL or
	// VERIFY. kernel.ErrNotFound when no such user is stored.
	Status(ctx context.Context, user string) (string, error)
	// Reset deletes the user's enrolment, which leaves them ENROLL while
	// MFA applies to them. kernel.ErrNotFound when no such user is stored.
	// The caller has checked that its principal is an administrator.
	Reset(ctx context.Context, user string) error
}

// MFAView is the enrolment page's state. Secret and URI are set only in the
// answer that begins an enrolment: the page shows the secret once (XR-19).
type MFAView struct {
	Session, CSRF, User, URI, Secret, Message string
	// Enrolled reports a confirmed enrolment, which the page cannot change.
	Enrolled bool
}

// MFAPage is the bounded, single-process enrolment page (/ui/mfa) for users
// MFA applies to: internal, LDAP and Crowd users. A restart ends its
// sessions; enrolment itself is durable. Methods are safe for concurrent use
// and are called outside any store transaction.
type MFAPage interface {
	// Login verifies the password with the page's own approval marker,
	// rechecks the account under the guard and, for a user who has to
	// enrol, begins an enrolment and returns its secret and Key URI with a
	// new session. A user already enrolled gets Enrolled and no session.
	Login(ctx context.Context, name, password string) (MFAView, error)
	// Confirm completes the session's enrolment with a code from the
	// authenticator. A wrong code counts toward the lock policy, and the
	// fifth ends the session.
	Confirm(ctx context.Context, session, csrf, code string) (MFAView, error)
	// Logout ends the session.
	Logout(session, csrf string) error
}

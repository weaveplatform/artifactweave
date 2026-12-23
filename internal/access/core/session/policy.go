package session

import (
	"context"
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Lifetimes are the browser SSO session's idle and absolute lifetimes, with
// 30m and 8h for a zero value, which only a module built without
// config.Load sees. The numbers must match
// config.DefaultNativeLoginSessionIdle and DefaultNativeLoginSessionLifetime.
func Lifetimes(s accessapi.Settings) (idle, lifetime time.Duration) {
	idle, lifetime = s.NativeLoginSessionIdle, s.NativeLoginSessionLifetime
	if idle <= 0 {
		idle = 30 * time.Minute
	}
	if lifetime <= 0 {
		lifetime = 8 * time.Hour
	}
	return idle, lifetime
}

// approvalRealms are the realms whose stored users may approve a native
// client login (research 44, XR-16): internal, LDAP and Crowd users through
// the password form, SAML and OAuth users through an SSO session. HTTP SSO
// has no session to approve from. "" is a user stored before realms were.
var approvalRealms = map[string]bool{
	"": true, model.RealmInternal: true, model.RealmLDAP: true, model.RealmCrowd: true,
	model.RealmSAML: true, model.RealmOAuth: true,
}

// UserSource is the stored users BrowserEligible reads. The application's
// composite store satisfies it.
type UserSource interface {
	Users() port.UserStore
}

// BrowserEligible refuses a browser sign-in by a disable_ui_access user or a
// user of a realm that may not approve (XR-07, XR-16). MFA is not decided
// here: the session's check gate asks for the code (XR-23), so recorded MFA
// never turns into a bypass.
func BrowserEligible(st UserSource) func(context.Context, kernel.Principal) error {
	return func(ctx context.Context, p kernel.Principal) error {
		u, err := st.Users().Get(ctx, model.FoldUsername(p.Name))
		if err != nil {
			return fmt.Errorf("browser account: %w", err)
		}
		if u.DisableUIAccess || !approvalRealms[u.Realm] {
			return accessapi.ErrNativeLogin
		}
		return nil
	}
}

// MFAPolicy is the session's MFA policy over required: what a password
// sign-in needs before it signs anybody in. Every error refuses. required is
// (*federated.MFA).Required, a function so that this package does not import
// core/federated.
func MFAPolicy(
	required func(context.Context, kernel.Principal) (model.MFAStatus, error),
) func(context.Context, kernel.Principal) (MFAState, error) {
	return func(ctx context.Context, p kernel.Principal) (MFAState, error) {
		status, err := required(ctx, p)
		if err != nil {
			return MFAOff, err //nolint:wrapcheck // the session wraps it
		}
		switch status {
		case model.MFANone:
			return MFAOff, nil
		case model.MFAVerify:
			return MFACode, nil
		}
		return MFAEnrol, nil
	}
}

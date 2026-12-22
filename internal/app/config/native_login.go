package config

import (
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// NativeLogin enables the shared npm/Terraform browser approval page. Its
// canonical origin must be explicit; ordinary proxy/override headers cannot
// choose where a client receives a credential.
type NativeLogin struct {
	Enabled bool   `yaml:"enabled"`
	Origin  string `yaml:"origin"`
	// SessionIdle and SessionLifetime bound a browser SSO session: it ends
	// once unused for SessionIdle, and SessionLifetime after its sign-in
	// (research 44, XR-11).
	SessionIdle     time.Duration `yaml:"session_idle"`
	SessionLifetime time.Duration `yaml:"session_lifetime"`
}

func setNativeLogin(n *NativeLogin, sub, key, value string) error {
	switch sub {
	case "origin":
		n.Origin = value
		return nil
	case "session_idle":
		return setDuration(&n.SessionIdle, key, value)
	case "session_lifetime":
		return setDuration(&n.SessionLifetime, key, value)
	}
	return fmt.Errorf("%w: %q", ErrUnknownKey, key)
}

func (n NativeLogin) validate() []error {
	var errs []error
	if n.Enabled && !accessapi.ValidNativeOrigin(n.Origin) {
		errs = append(errs, fmt.Errorf("%w: native_login.origin requires a canonical HTTPS origin (HTTP only on loopback)", ErrInvalidValue))
	}
	if n.SessionIdle <= 0 || n.SessionLifetime <= 0 {
		errs = append(errs, fmt.Errorf("%w: native_login.session_idle %s and native_login.session_lifetime %s must be more than zero",
			ErrInvalidValue, n.SessionIdle, n.SessionLifetime))
	} else if n.SessionIdle > n.SessionLifetime {
		errs = append(errs, fmt.Errorf("%w: native_login.session_idle %s exceeds native_login.session_lifetime %s",
			ErrInvalidValue, n.SessionIdle, n.SessionLifetime))
	}
	return errs
}

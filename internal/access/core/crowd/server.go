package crowd

import (
	"context"
	"errors"
)

// MaxGroups bounds the nested group memberships one user's sign-in reads,
// as accessldap.MaxGroups bounds a directory's. Past it Server.Groups
// answers an error rather than a partial list, which would publish a
// membership set Crowd never asserted [I].
const MaxGroups = 10_000

// DefaultCookieName is the SSO cookie Crowd sets when neither
// custom_cookie_token_key nor Crowd's own cookie configuration names one:
// crowd.token_key, the crowd.properties default (Atlassian, "The
// crowd.properties file").
const DefaultCookieName = "crowd.token_key"

// User is a Crowd user entity: the fields of POST /authentication and
// GET /user that a sign-in reads.
type User struct {
	Name, Email, DisplayName string
	Active                   bool
}

// CookieConfig is GET /config/cookie: the SSO cookie Crowd's applications
// share.
type CookieConfig struct {
	Name, Domain string
	Secure       bool
}

// ErrRefused is Crowd's definite answer that the password, the user or the
// session is not accepted: a 400 of any reason, a 404 for a session token,
// or a user that is not active. It counts toward the lock policy; a
// ServerError never does.
var ErrRefused = errors.New("crowd: refused")

// ServerError is Crowd being unavailable: a connection failure, a timeout,
// any 5xx, a 401 (Crowd refused the application's own name or password, a
// configuration mistake rather than a wrong user password), or an answer
// the client cannot read. Op names the call and Reason the failure; neither
// ever holds a password, a token or the application password.
type ServerError struct {
	Op, Reason string
}

func (e *ServerError) Error() string { return "crowd: " + e.Op + ": " + e.Reason }

// Server is the Crowd REST client (internal/access/adapters/crowd), behind a
// core port so core never imports the adapter (decision 0044). Every call
// authenticates as the application snap names and does network I/O, so none
// is made inside a transaction. A refusal answers ErrRefused and an
// unavailable Crowd a *ServerError.
type Server interface {
	// Authenticate checks a user's password: POST /authentication.
	Authenticate(ctx context.Context, snap Snapshot, name, password string) (User, error)
	// ValidateSession checks an SSO token against the remote_address
	// validation factor and keeps the Crowd session alive:
	// POST /session/{token}.
	ValidateSession(ctx context.Context, snap Snapshot, token, remoteAddr string) error
	// SessionUser is the user name of an SSO token: GET /session/{token}.
	SessionUser(ctx context.Context, snap Snapshot, token string) (string, error)
	// User reads a user: GET /user.
	User(ctx context.Context, snap Snapshot, name string) (User, error)
	// Groups reads the user's direct and nested group names, at most
	// MaxGroups: GET /user/group/nested.
	Groups(ctx context.Context, snap Snapshot, name string) ([]string, error)
	// InvalidateSession ends an SSO session: DELETE /session/{token}.
	InvalidateSession(ctx context.Context, snap Snapshot, token string) error
	// CookieConfig reads the SSO cookie configuration: GET /config/cookie.
	CookieConfig(ctx context.Context, snap Snapshot) (CookieConfig, error)
}

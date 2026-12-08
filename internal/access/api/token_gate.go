package api

import (
	"context"
	"errors"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The token before-actions (HOOK-08): the only catalogue actions whose
// producer is the access module. Their names are the workers catalogue's.
const (
	// ActionBeforeCreateToken runs before a client-requested token is
	// stored, and may refuse it.
	ActionBeforeCreateToken = "BEFORE_CREATE_TOKEN"
	// ActionBeforeRevokeToken runs before a client-requested revocation,
	// and may refuse it.
	ActionBeforeRevokeToken = "BEFORE_REVOKE_TOKEN"
	// ActionBeforeTokenExpiry runs once for each stored token that is
	// about to expire; it returns a message only.
	ActionBeforeTokenExpiry = "BEFORE_TOKEN_EXPIRY" //nolint:gosec // an action name, not a credential
)

// TokenGate decides whether a token operation goes ahead (decision 0026,
// Hook points). It mirrors artifacts/api.Gate, which this package may not
// import (decision 0044): the workers module implements it, and
// internal/app registers it with the access module, so access never
// imports workers. A gate runs before, and outside, the operation's
// metadata transaction (baseline rule 13). Without one every operation
// proceeds.
type TokenGate interface {
	// Wants is the cheap pre-check: false means no enabled worker of
	// action could run, and the caller skips the gate and every read it
	// would have needed. It reads no store.
	Wants(action string) bool
	// BeforeCreate runs the BEFORE_CREATE_TOKEN workers for req and
	// combines their answers. A worker that fails does not refuse [I];
	// the error is only for a gate that could not decide at all, and the
	// caller proceeds on it too.
	BeforeCreate(ctx context.Context, req TokenGateRequest) (TokenDecision, error)
	// BeforeRevoke is BeforeCreate for BEFORE_REVOKE_TOKEN.
	BeforeRevoke(ctx context.Context, req TokenGateRequest) (TokenDecision, error)
	// BeforeExpiry stages one run of each BEFORE_TOKEN_EXPIRY worker for
	// tokens, those of a project worker's project alone, in the
	// transaction ctx carries: it runs no worker, so the caller may hold
	// one open. The runs commit, or roll back, with the caller's change.
	BeforeExpiry(ctx context.Context, tokens []GatedToken) error
}

// TokenGateRequest is one token operation a gate decides: the payload
// fields JFrog documents for the action, and the caller.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type TokenGateRequest struct {
	// TokenSpec is BEFORE_CREATE_TOKEN's token, as validated; nil for a
	// revocation.
	TokenSpec *TokenSpec `json:"tokenSpec,omitempty"`
	// Token is BEFORE_REVOKE_TOKEN's stored token; nil for a creation.
	Token *GatedToken `json:"token,omitempty"`
	// UserContext is who asked.
	UserContext TokenUserContext `json:"userContext"`
	// Principal is the caller whose operation runs the gate; workers never
	// see it.
	Principal kernel.Principal `json:"-"`
	// ProjectKey is the project the token belongs to, empty for none; a
	// project worker runs only for its project's tokens [I].
	ProjectKey string `json:"-"`
}

// TokenSpec is BEFORE_CREATE_TOKEN's tokenSpec: the token as the request
// asked for it, after validation.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type TokenSpec struct {
	// Subject is the token's subject, <issuer>/users/<name>.
	Subject string `json:"subject"`
	// Owner is the issuer's service id.
	Owner string `json:"owner"`
	// Scope is the token's scope entries, each as a string.
	Scope []string `json:"scope"`
	// Audience is the token's audiences.
	Audience []string `json:"audience"`
	// ExpiresIn is the lifetime in seconds; zero for a token that never
	// expires.
	ExpiresIn int64 `json:"expiresIn"`
	// Refreshable is whether a refresh token is issued with it.
	Refreshable bool `json:"refreshable"`
	// Extension is always empty: artifactweave keeps no token extension.
	Extension string `json:"extension"`
	// Description is the request's description.
	Description string `json:"description"`
	// IncludeReferenceToken is whether a reference token is issued with it.
	IncludeReferenceToken bool `json:"includeReferenceToken"`
}

// GatedToken is a stored token as BEFORE_REVOKE_TOKEN and
// BEFORE_TOKEN_EXPIRY describe it (the catalogue's Token): never its
// secrets.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type GatedToken struct {
	ID       string `json:"id"`
	Subject  string `json:"subject"`
	Owner    string `json:"owner"`
	Scope    string `json:"scope"`
	Audience string `json:"audience"`
	// ExpirationTime and Created are epoch seconds; ExpirationTime is
	// omitted for a token that never expires.
	ExpirationTime int64 `json:"expirationTime,omitempty"`
	Created        int64 `json:"created"`
	// Type is "generic" for every token [I]: artifactweave keeps no
	// session tokens.
	Type string `json:"type"`
	// Username is the subject's last segment.
	Username    string `json:"username"`
	Description string `json:"description"`
	ProjectKey  string `json:"projectKey"`
}

// TokenTypeGeneric is GatedToken.Type.
const TokenTypeGeneric = "generic"

// TokenUserContext is a token payload's userContext: who made the
// request.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type TokenUserContext struct {
	ID      string `json:"id"`
	IsToken bool   `json:"isToken"`
	Realm   string `json:"realm"`
}

// SystemUserContext is the userContext of the expiry sweep, which no
// user asked for [I].
var SystemUserContext = TokenUserContext{ID: "system", Realm: "internal"}

// TokenOutcome is a gate's combined decision.
type TokenOutcome int

// The outcomes: proceed unchanged, refuse with 403, or proceed with a
// warning header.
const (
	TokenProceed TokenOutcome = iota
	TokenRefuse
	TokenWarn
)

// TokenDecision is what a token gate decided. A worker's answer can only
// refuse or warn: nothing in it changes the token (baseline rule 12).
type TokenDecision struct {
	Outcome TokenOutcome
	// Message is a refusal's text, or the warnings joined by "; ".
	Message string
	// Worker is the key of the worker that refused; empty otherwise.
	Worker string
}

// ErrTokenRefused matches every *TokenRefusal with errors.Is.
var ErrTokenRefused = errors.New("token: refused by a worker")

// TokenRefusal is a worker's refusal of a token operation. The token
// service returns it, and each API's HTTP layer finds it with errors.As
// and answers 403 with Message in its own envelope (baseline rule 8).
type TokenRefusal struct {
	Action, Worker, Message string
}

// Error returns the worker's message.
func (e *TokenRefusal) Error() string { return e.Message }

// Is makes errors.Is hold for ErrTokenRefused and kernel.ErrForbidden.
func (e *TokenRefusal) Is(target error) bool {
	return target == ErrTokenRefused || target == kernel.ErrForbidden
}

// tokenGateSkippedKey marks a context whose token operations run no gate.
type tokenGateSkippedKey struct{}

// WithoutTokenGate marks ctx's token operations as the platform's own:
// they run no token gate. A worker's platformToken is one, so a
// BEFORE_CREATE_TOKEN worker never gates the token its own execution
// needs, and a module that issues tokens for itself marks its calls so.
func WithoutTokenGate(ctx context.Context) context.Context {
	return context.WithValue(ctx, tokenGateSkippedKey{}, true)
}

// TokenGateSkipped reports whether ctx carries WithoutTokenGate's mark.
func TokenGateSkipped(ctx context.Context) bool {
	skipped, _ := ctx.Value(tokenGateSkippedKey{}).(bool)
	return skipped
}

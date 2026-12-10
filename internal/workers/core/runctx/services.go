package runctx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// The services and methods of the Call frames the helper sends (host's
// context.go names the same ones).
const (
	ServiceToken    = "token"    // get: context.platformToken
	ServicePlatform = "platform" // request: clients.platformHttp
	ServiceAxios    = "axios"    // request and forget: clients.axios
	ServiceSecrets  = "secrets"  // get: context.secrets.get
)

var _ port.ContextServices = (*Services)(nil)

// Services answers one execution's context calls. Calls may arrive
// concurrently: the script can await several at once.
type Services struct {
	r     *Runtime
	exec  Execution
	chain workersapi.Chain

	mu     sync.Mutex
	issued *accessapi.IssuedToken
}

// errUnknownCall answers a service or method this version does not serve.
var errUnknownCall = errors.New("unknown context call")

// Call implements port.ContextServices. args is the JSON array of the
// script's arguments. The error's text is what the script sees: it never
// carries a secret, a token or an outbound address.
func (s *Services) Call(ctx context.Context, service, method string, args json.RawMessage) (json.RawMessage, error) {
	var list []json.RawMessage
	if len(args) > 0 {
		if err := json.Unmarshal(args, &list); err != nil {
			return nil, fmt.Errorf("%w: %s.%s arguments are not an array", errUnknownCall, service, method)
		}
	}
	if !s.exec.Deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, s.exec.Deadline)
		defer cancel()
	}
	switch service + "." + method {
	case ServiceToken + ".get":
		tok, err := s.token(ctx)
		if err != nil {
			return nil, err
		}
		return marshal(tok)
	case ServicePlatform + ".request":
		return s.platform(ctx, list)
	case ServiceAxios + ".request":
		return s.axios(ctx, list)
	case ServiceAxios + ".forget":
		return s.forget(ctx, list)
	case ServiceSecrets + ".get":
		return s.secret(ctx, list)
	}
	return nil, fmt.Errorf("%w: %s.%s", errUnknownCall, service, method)
}

// Close revokes the platformToken, if the execution had one issued. The
// record stays until access's DeleteExpired removes it.
func (s *Services) Close(ctx context.Context) error {
	s.mu.Lock()
	issued := s.issued
	s.issued = nil
	s.mu.Unlock()
	if issued == nil {
		return nil
	}
	// The platform's own revocation: a BEFORE_REVOKE_TOKEN worker must not
	// keep an execution's token alive, nor run for it [I].
	if err := s.r.deps.Tokens.RevokeID(accessapi.WithoutTokenGate(ctx), issued.TokenID); err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("revoke the platform token: %w", err)
	}
	return nil
}

// token returns the execution's platformToken, issuing it on first use: a
// worker that never reads it costs no token. It acts as the worker's
// creator (the caller for unsaved code) with applied-permissions/user, so
// it holds no more than that user does when it is issued (baseline rule
// 12). JFrog's token is scoped to the action too; no token field carries
// that, so the description names it [I].
func (s *Services) token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.issued != nil {
		return s.issued.AccessToken, nil
	}
	user := s.exec.Worker.CreatedBy
	if s.exec.Worker.Key == "" || user == "" {
		user = s.exec.Caller
	}
	d := s.r.deps
	if user == "" || d.Tokens == nil || d.Identity == nil {
		return "", ErrTokenUnavailable
	}
	info, err := d.Identity.User(ctx, user)
	if err != nil || !info.Enabled() {
		d.Log.DebugContext(ctx, "worker platform token refused", "worker", s.exec.Worker.Key, "error", err)
		return "", ErrTokenUnavailable
	}
	deadline := s.exec.Deadline
	if deadline.IsZero() {
		deadline = time.Now().Add(workersapi.DefaultTimeout)
	}
	notAfter := deadline.Add(tokenGrace)
	life := time.Until(notAfter)
	// The platform's own token: BEFORE_CREATE_TOKEN does not gate it [I],
	// so a token worker that calls platformHttp never runs for its own
	// execution's token, recursively.
	issued, err := d.Tokens.Issue(accessapi.WithoutTokenGate(ctx), accessapi.TokenRequest{
		Username:       user,
		Scope:          kernel.UserScope(),
		ExpiresIn:      &life,
		ForceRevocable: true,
		Description:    s.description(),
		NotAfter:       notAfter,
	})
	if err != nil {
		d.Log.DebugContext(ctx, "worker platform token refused", "worker", s.exec.Worker.Key, "error", err)
		return "", ErrTokenUnavailable
	}
	if s.exec.Protect != nil {
		s.exec.Protect(issued.AccessToken)
	}
	s.issued = &issued
	return issued.AccessToken, nil
}

// description is the platformToken's description, which lists the
// execution's tokens: worker:<key>:<action>.
func (s *Services) description() string {
	return TokenDescription(s.exec.Worker.Key, string(s.exec.Worker.Action))
}

// TokenDescription is the description of a platformToken issued for an
// execution of worker key on action.
func TokenDescription(key, action string) string { return "worker:" + key + ":" + action }

// secret answers secrets.get(key): the worker's own value, which is a
// test's staged entry when one names the key and the saved value
// otherwise, else its Chain's shared value, else null, which the script
// reads as undefined [I]. The worker's own key wins over the Chain's, as
// 7.x documents; a staged removal leaves the worker without the key, so
// the Chain's value shows through [I]. Only the value asked for leaves the
// server, and nothing here logs it.
func (s *Services) secret(ctx context.Context, args []json.RawMessage) (json.RawMessage, error) {
	var key string
	if len(args) > 0 {
		_ = json.Unmarshal(args[0], &key)
	}
	v, own, err := s.ownSecret(ctx, key)
	if err != nil {
		return nil, err
	}
	if !own {
		if v, _, err = s.sharedSecret(ctx, key); err != nil {
			return nil, err
		}
	}
	if v == nil {
		return nil, nil
	}
	if s.exec.Protect != nil {
		s.exec.Protect(*v)
	}
	return marshal(*v)
}

// ownSecret is the worker's own value of key and whether it has one. A
// test's staged entry for the key decides it, the saved value aside: a
// value is the worker's, and a removal leaves the worker without the key.
func (s *Services) ownSecret(ctx context.Context, key string) (v *string, own bool, err error) {
	decided := false
	if s.exec.Test {
		for _, e := range s.exec.StagedSecrets {
			if e.Key != key {
				continue
			}
			switch {
			case e.Remove:
				v, decided = nil, true
			case e.Value != nil:
				v, decided = e.Value, true
			}
		}
		if v != nil {
			return v, true, nil
		}
		if decided {
			return nil, false, nil
		}
	}
	if s.exec.Worker.Key == "" || s.r.deps.Store == nil {
		return nil, false, nil
	}
	saved, err := s.r.deps.Store.Workers().Secrets(ctx, s.exec.Worker.Key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil, false, nil
	case err != nil:
		s.r.deps.Log.WarnContext(ctx, "worker secrets unreadable", "worker", s.exec.Worker.Key, "error", err)
		return nil, false, ErrSecretsUnavailable
	}
	if got, ok := saved[key]; ok {
		return &got, true, nil
	}
	return nil, false, nil
}

// sharedSecret is the execution's Chain's value of key and whether it has
// one; none without a Chain, a Chain deleted since included, or without
// the key.
func (s *Services) sharedSecret(ctx context.Context, key string) (v *string, found bool, err error) {
	if s.exec.SharedChain == "" || s.r.deps.Store == nil {
		return nil, false, nil
	}
	shared, err := s.r.deps.Store.Workers().ChainSecrets(ctx, s.exec.SharedChain)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil, false, nil
	case err != nil:
		s.r.deps.Log.WarnContext(ctx, "chain secrets unreadable", "worker", s.exec.Worker.Key,
			"chain", s.exec.SharedChain, "error", err)
		return nil, false, ErrSecretsUnavailable
	}
	if got, ok := shared[key]; ok {
		return &got, true, nil
	}
	return nil, false, nil
}

// marshal encodes a call's result.
func marshal(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode the context call's result: %w", err)
	}
	if len(b) > MaxResponse-replyReserve {
		return nil, ErrResponseTooLarge
	}
	return b, nil
}

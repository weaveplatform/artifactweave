package oidcidp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"golang.org/x/oauth2"

	"github.com/weaveplatform/artifactweave/internal/access/core/oauth"
)

// identity is who a provider vouched for: the name to publish, the stable
// subject publication binds it to (XR-03), and the verified email or "".
type identity struct{ username, subject, email string }

// Refusals of a provider's answer. Each is a fixed text: no code, token,
// secret or body the provider sent is ever part of an error (a token
// endpoint's error body may echo the client secret).
var (
	errToken       = errors.New("oauth sign-in: token endpoint refused the code")
	errUnreachable = errors.New("oauth sign-in: identity provider unreachable or answered unexpectedly")
	errUser        = errors.New("oauth sign-in: user document refused")
	errNoUsername  = errors.New("oauth sign-in: the provider named no user")
	errDomain      = errors.New("oauth sign-in: Google account outside the configured domain")
)

// oauthCode keeps an RFC 6749 error code readable in a refusal while
// keeping anything else a provider wrote out of it.
func oauthCode(code string) string {
	if code == "" || len(code) > 64 || strings.ContainsFunc(code, func(r rune) bool { return (r < 'a' || r > 'z') && r != '_' }) {
		return "unrecognised"
	}
	return code
}

// tokenRefusal is the refusal of a failed exchange. oauth2.RetrieveError's
// own text holds the endpoint's whole answer, so only its error code is
// kept.
func tokenRefusal(err error) error {
	var re *oauth2.RetrieveError
	switch {
	case errors.Is(err, errTooLarge):
		return errTooLarge
	case errors.As(err, &re):
		return fmt.Errorf("%w: %s", errToken, oauthCode(re.ErrorCode))
	default:
		return errUnreachable
	}
}

// identify reads who tok signs in, the way p's type does.
func (s *SignIn) identify(ctx context.Context, p oauth.Provider, rec record, tok *oauth2.Token) (identity, error) {
	switch p.Type {
	case oauth.TypeOpenID:
		return s.openID(ctx, p, rec, tok)
	case oauth.TypeGoogle:
		return s.google(ctx, p, tok)
	case oauth.TypeGitHub:
		return s.github(ctx, p, tok)
	default:
		return s.cloudFoundry(ctx, p, tok)
	}
}

// getJSON GETs target with tok's access token through the registered
// client and decodes its JSON answer into v.
func (s *SignIn) getJSON(ctx context.Context, target string, tok *oauth2.Token, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return errUnreachable
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := s.cfg.Client.Do(req)
	if err != nil {
		if errors.Is(err, errTooLarge) {
			return errTooLarge
		}
		return errUnreachable
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	switch {
	case errors.Is(err, errTooLarge):
		return errTooLarge
	case err != nil || resp.StatusCode != http.StatusOK:
		return errUnreachable
	case json.Unmarshal(body, v) != nil:
		return errUser
	}
	return nil
}

// google reads Google's userinfo at apiUrl (7.x documents the v1 endpoint):
// the account id, its email, which must be verified, and its Workspace
// domain hd, which must be domain, compared without case since DNS names
// have none (Q-DOMAINCASE). The username is the email.
func (s *SignIn) google(ctx context.Context, p oauth.Provider, tok *oauth2.Token) (identity, error) {
	var doc struct {
		ID            string `json:"id"`
		Email         string `json:"email"`
		VerifiedEmail bool   `json:"verified_email"`
		HD            string `json:"hd"`
	}
	if err := s.getJSON(ctx, p.APIURL, tok, &doc); err != nil {
		return identity{}, err
	}
	switch {
	case doc.HD == "" || !strings.EqualFold(doc.HD, p.Domain):
		return identity{}, errDomain
	case doc.Email == "" || !doc.VerifiedEmail || doc.ID == "":
		return identity{}, errNoUsername
	}
	return identity{username: doc.Email, subject: doc.ID, email: doc.Email}, nil
}

// github reads GitHub's GET /user at apiUrl and GET /user/emails beside it,
// which serves github.com (api.github.com/user) and Enterprise Server
// (<host>/api/v3/user) alike: the login, the numeric id and the primary
// verified address. No organization restriction exists, as in 7.x
// (Q-GITHUB).
func (s *SignIn) github(ctx context.Context, p oauth.Provider, tok *oauth2.Token) (identity, error) {
	var user struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	}
	if err := s.getJSON(ctx, p.APIURL, tok, &user); err != nil {
		return identity{}, err
	}
	if user.Login == "" || user.ID == 0 {
		return identity{}, errNoUsername
	}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := s.getJSON(ctx, strings.TrimSuffix(p.APIURL, "/")+"/emails", tok, &emails); err != nil {
		return identity{}, err
	}
	id := identity{username: user.Login, subject: strconv.FormatInt(user.ID, 10)}
	for _, e := range emails {
		if e.Primary && e.Verified {
			id.email = e.Email
		}
	}
	return id, nil
}

// cloudFoundry reads UAA's /userinfo at apiUrl: user_name, its user id and
// email.
func (s *SignIn) cloudFoundry(ctx context.Context, p oauth.Provider, tok *oauth2.Token) (identity, error) {
	var doc struct {
		UserName      string `json:"user_name"`
		UserID        string `json:"user_id"`
		Subject       string `json:"sub"`
		Email         string `json:"email"`
		EmailVerified *bool  `json:"email_verified"`
	}
	if err := s.getJSON(ctx, p.APIURL, tok, &doc); err != nil {
		return identity{}, err
	}
	subject := doc.UserID
	if subject == "" {
		subject = doc.Subject
	}
	if doc.UserName == "" || subject == "" {
		return identity{}, errNoUsername
	}
	id := identity{username: doc.UserName, subject: subject, email: doc.Email}
	if doc.EmailVerified != nil && !*doc.EmailVerified {
		id.email = ""
	}
	return id, nil
}

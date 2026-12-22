package oidcidp

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/weaveplatform/artifactweave/internal/access/core/oauth"
)

// skew is how far ID-token times may disagree with this clock (research
// 44, XR-10; infraweave's relying party) [I]. go-oidc has no skew setting,
// so the times are checked here with its own check off.
const skew = 60 * time.Second

// maxIssuers bounds the cached discovery documents.
const maxIssuers = 64

// signingAlgs are the ID-token algorithms accepted [I]: no HS* (a client
// secret is no signing key a provider can be held to) and no none.
var signingAlgs = []string{oidc.RS256, oidc.RS384, oidc.RS512, oidc.ES256, oidc.ES384, oidc.PS256}

// Refusals of an ID token, each a fixed text.
var (
	errNoIDToken     = errors.New("oauth sign-in: no ID token")
	errForeignIssuer = errors.New("oauth sign-in: ID token issuer is not authUrl's origin")
	errDiscovery     = errors.New("oauth sign-in: issuer discovery refused")
	errEndpoints     = errors.New("oauth sign-in: discovered endpoints differ from the configured ones")
	errIDToken       = errors.New("oauth sign-in: ID token refused")
	errExpired       = errors.New("oauth sign-in: ID token expired or not yet valid")
	errNonce         = errors.New("oauth sign-in: ID token nonce is not the sign-in's")
	errAZP           = errors.New("oauth sign-in: ID token authorized party is another client")
	errUserinfo      = errors.New("oauth sign-in: userinfo names another subject")
)

// issuer is one discovered issuer under one settings revision: the
// discovery document's issuer and jwks_uri. Only discovery is cached: a
// key set kept between sign-ins verifies with a key it once fetched
// after the issuer dropped it from its JWKS (go-oidc refetches only for a
// key ID it has not seen), so each sign-in verifies against the JWKS as it
// is now, one fetch per human sign-in.
type issuer struct{ iss, jwks, endSession string }

// verifier is a verifier for p over a key set fetched for this sign-in.
func (s *SignIn) verifier(ctx context.Context, is *issuer, p oauth.Provider) *oidc.IDTokenVerifier {
	return oidc.NewVerifier(is.iss, oidc.NewRemoteKeySet(ctx, is.jwks), &oidc.Config{
		ClientID: p.ClientID, SupportedSigningAlgs: signingAlgs, SkipExpiryCheck: true, Now: s.cfg.Now,
	})
}

// unverifiedIssuer reads the iss of a compact JWT without verifying it, to
// decide whether its issuer may be contacted at all.
func unverifiedIssuer(raw string) (string, bool) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}
	var claims struct {
		Issuer string `json:"iss"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Issuer == "" {
		return "", false
	}
	return claims.Issuer, true
}

// discover returns iss's discovery and verifier for p at revision, from
// the cache or from the issuer. 7.x settings carry no issuer, so trust is
// bound to the configured endpoints (Q-IDTOKEN): the issuer must sit on
// authUrl's origin, checked before any fetch so an issuer the token names
// is never contacted elsewhere; go-oidc then requires discovery's issuer
// to be iss; and for openId discovery's endpoints must be the configured
// ones. Google's are not compared: the URLs JFrog documents for it
// (accounts.google.com/o/oauth2/auth, www.googleapis.com/oauth2/v3/token,
// the v1 userinfo) are not the ones Google's discovery document names
// (o/oauth2/v2/auth, oauth2.googleapis.com/token, openidconnect's
// userinfo), and an ID token only the issuer's keys can sign is what is
// trusted, whichever token endpoint returned it (owner decision 27).
func (s *SignIn) discover(ctx context.Context, p oauth.Provider, revision, iss string) (*issuer, error) {
	if o := originOf(iss); o == "" || o != originOf(p.AuthURL) {
		return nil, errForeignIssuer
	}
	key := iss + "\x00" + p.ClientID + "\x00" + revision
	s.mu.Lock()
	cached := s.issuers[key]
	s.mu.Unlock()
	if cached != nil {
		return cached, nil
	}
	prov, err := oidc.NewProvider(ctx, iss)
	if err != nil {
		if errors.Is(err, errTooLarge) {
			return nil, errTooLarge
		}
		// go-oidc's error holds the discovery body; it is not kept.
		return nil, errDiscovery
	}
	ep := prov.Endpoint()
	if p.Type != oauth.TypeGoogle && (ep.AuthURL != p.AuthURL || ep.TokenURL != p.TokenURL ||
		(prov.UserInfoEndpoint() != "" && prov.UserInfoEndpoint() != p.APIURL)) {
		return nil, errEndpoints
	}
	var doc struct {
		JWKS       string `json:"jwks_uri"`
		EndSession string `json:"end_session_endpoint"`
	}
	if err := prov.Claims(&doc); err != nil || doc.JWKS == "" {
		return nil, errDiscovery
	}
	got := &issuer{iss: iss, jwks: doc.JWKS, endSession: doc.EndSession}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.issuers) >= maxIssuers {
		// Revisions only grow the cache; dropping it all costs one
		// discovery per issuer.
		clear(s.issuers)
	}
	s.issuers[key] = got
	return got, nil
}

// googleIssuer is the issuer Google's discovery names; Google's ID tokens
// may carry it without the scheme (OpenID Connect on Google, "Validating
// an ID token"), which go-oidc accepts for this issuer.
const googleIssuer = "https://accounts.google.com"

// idToken verifies tok's ID token for p and rec (step 4 of OAUTH-02): the
// issuer's origin before any fetch, the signature against the issuer's
// JWKS as it is now, aud (and azp), the times within skew and the
// record's nonce. It returns the token, its claims and the issuer.
func (s *SignIn) idToken(ctx context.Context, p oauth.Provider, rec record, tok *oauth2.Token) (*oidc.IDToken, map[string]any, *issuer, error) {
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return nil, nil, nil, errNoIDToken
	}
	iss, ok := unverifiedIssuer(raw)
	if !ok {
		return nil, nil, nil, errIDToken
	}
	if p.Type == oauth.TypeGoogle && "https://"+iss == googleIssuer {
		iss = googleIssuer
	}
	is, err := s.discover(ctx, p, rec.revision, iss)
	if err != nil {
		return nil, nil, nil, err
	}
	idt, err := s.verifier(ctx, is, p).Verify(ctx, raw)
	if err != nil {
		if errors.Is(err, errTooLarge) {
			return nil, nil, nil, errTooLarge
		}
		return nil, nil, nil, errIDToken
	}
	var claims struct {
		NotBefore int64  `json:"nbf"`
		AZP       string `json:"azp"`
	}
	var all map[string]any
	if idt.Claims(&claims) != nil || idt.Claims(&all) != nil || idt.Subject == "" {
		return nil, nil, nil, errIDToken
	}
	now := s.cfg.Now()
	switch {
	case idt.Expiry.IsZero() || !now.Before(idt.Expiry.Add(skew)),
		idt.IssuedAt.After(now.Add(skew)),
		claims.NotBefore != 0 && time.Unix(claims.NotBefore, 0).After(now.Add(skew)):
		return nil, nil, nil, errExpired
	case rec.nonce == "" || subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(rec.nonce)) != 1:
		return nil, nil, nil, errNonce
	case claims.AZP != "" && claims.AZP != p.ClientID:
		return nil, nil, nil, errAZP
	}
	return idt, all, is, nil
}

// sessionState is what an OIDC sign-in keeps in its browser session's
// ProviderState (server memory only): the issuer, subject and session id
// a back-channel logout token names, and the ID token and end-session
// endpoint RP-initiated logout needs (research 44, XR-12).
type sessionState struct {
	Issuer     string `json:"iss"`
	Subject    string `json:"sub"`
	SessionID  string `json:"sid,omitempty"`
	IDToken    string `json:"idt,omitempty"`
	EndSession string `json:"end,omitempty"`
}

func stateOf(idt *oidc.IDToken, claims map[string]any, is *issuer, raw string) string {
	sid, _ := claims["sid"].(string)
	out, _ := json.Marshal(sessionState{
		Issuer: idt.Issuer, Subject: idt.Subject, SessionID: sid, IDToken: raw, EndSession: is.endSession,
	})
	return string(out)
}

func parseState(raw string) (sessionState, bool) {
	var st sessionState
	return st, raw != "" && json.Unmarshal([]byte(raw), &st) == nil && st.Issuer != ""
}

// openID verifies tok's ID token (idToken) and then the
// userinfo at apiUrl, which must name the same subject (OpenID Connect
// Core 1.0, section 5.3.2). The username is preferred_username, else
// email, else sub [I]; the email counts only when email_verified is not
// false (XR-03).
func (s *SignIn) openID(ctx context.Context, p oauth.Provider, rec record, tok *oauth2.Token) (identity, error) {
	idt, token, is, err := s.idToken(ctx, p, rec, tok)
	if err != nil {
		return identity{}, err
	}
	var info map[string]any
	if err := s.getJSON(ctx, p.APIURL, tok, &info); err != nil {
		return identity{}, err
	}
	if sub, _ := info["sub"].(string); sub != idt.Subject {
		return identity{}, errUserinfo
	}
	claim := func(name string) string {
		if v, ok := info[name].(string); ok && v != "" {
			return v
		}
		v, _ := token[name].(string)
		return v
	}
	verified := true
	for _, src := range []map[string]any{token, info} {
		if v, ok := src["email_verified"].(bool); ok {
			verified = v
		}
	}
	raw, _ := tok.Extra("id_token").(string)
	id := identity{
		subject: idt.Issuer + " " + idt.Subject, username: claim("preferred_username"),
		state: stateOf(idt, token, is, raw),
	}
	if verified {
		id.email = claim("email")
	}
	if id.username == "" {
		id.username = id.email
	}
	if id.username == "" {
		id.username = idt.Subject
	}
	return id, nil
}

// google verifies Google's ID token (owner decision 27): signature, issuer
// (accounts.google.com, on authUrl's origin), audience, times and nonce as
// for openId, then email_verified and, when a domain is configured, the
// Workspace domain hd, compared without case since DNS names have none
// (Q-DOMAINCASE). The username is the verified email. The userinfo at
// apiUrl is not read: every claim needed is in the signed token.
func (s *SignIn) google(ctx context.Context, p oauth.Provider, rec record, tok *oauth2.Token) (identity, error) {
	idt, claims, is, err := s.idToken(ctx, p, rec, tok)
	if err != nil {
		return identity{}, err
	}
	email, _ := claims["email"].(string)
	verified, _ := claims["email_verified"].(bool)
	hd, _ := claims["hd"].(string)
	switch {
	case p.Domain != "" && (hd == "" || !strings.EqualFold(hd, p.Domain)):
		return identity{}, errDomain
	case email == "" || !verified:
		return identity{}, errNoUsername
	}
	raw, _ := tok.Extra("id_token").(string)
	return identity{
		username: email, subject: idt.Issuer + " " + idt.Subject, email: email,
		state: stateOf(idt, claims, is, raw),
	}, nil
}

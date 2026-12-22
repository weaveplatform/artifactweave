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
type issuer struct{ iss, jwks string }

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
// to be iss; and discovery's endpoints must be the configured ones.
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
	if ep.AuthURL != p.AuthURL || ep.TokenURL != p.TokenURL ||
		(prov.UserInfoEndpoint() != "" && prov.UserInfoEndpoint() != p.APIURL) {
		return nil, errEndpoints
	}
	var doc struct {
		JWKS string `json:"jwks_uri"`
	}
	if err := prov.Claims(&doc); err != nil || doc.JWKS == "" {
		return nil, errDiscovery
	}
	got := &issuer{iss: iss, jwks: doc.JWKS}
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

// openID verifies tok's ID token (step 4 of OAUTH-02) and then the
// userinfo at apiUrl, which must name the same subject (OpenID Connect
// Core 1.0, section 5.3.2). The username is preferred_username, else
// email, else sub [I]; the email counts only when email_verified is not
// false (XR-03).
func (s *SignIn) openID(ctx context.Context, p oauth.Provider, rec record, tok *oauth2.Token) (identity, error) {
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return identity{}, errNoIDToken
	}
	iss, ok := unverifiedIssuer(raw)
	if !ok {
		return identity{}, errIDToken
	}
	is, err := s.discover(ctx, p, rec.revision, iss)
	if err != nil {
		return identity{}, err
	}
	idt, err := s.verifier(ctx, is, p).Verify(ctx, raw)
	if err != nil {
		if errors.Is(err, errTooLarge) {
			return identity{}, errTooLarge
		}
		return identity{}, errIDToken
	}
	var claims struct {
		NotBefore int64  `json:"nbf"`
		AZP       string `json:"azp"`
	}
	if idt.Claims(&claims) != nil || idt.Subject == "" {
		return identity{}, errIDToken
	}
	now := s.cfg.Now()
	switch {
	case idt.Expiry.IsZero() || !now.Before(idt.Expiry.Add(skew)),
		idt.IssuedAt.After(now.Add(skew)),
		claims.NotBefore != 0 && time.Unix(claims.NotBefore, 0).After(now.Add(skew)):
		return identity{}, errExpired
	case rec.nonce == "" || subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(rec.nonce)) != 1:
		return identity{}, errNonce
	case claims.AZP != "" && claims.AZP != p.ClientID:
		return identity{}, errAZP
	}
	var token, info map[string]any
	if idt.Claims(&token) != nil {
		return identity{}, errIDToken
	}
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
	id := identity{subject: idt.Issuer + " " + idt.Subject, username: claim("preferred_username")}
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

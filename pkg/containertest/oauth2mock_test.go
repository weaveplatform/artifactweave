package containertest

import (
	"context"
	"crypto/tls"
	"net/http"
	"testing"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// TestAccOAuth2Mock signs in once through navikt's mock-oauth2-server with
// PKCE: its discovery names its endpoints, its sign-in form takes the
// subject and claims, and the ID token verifies against its JWKS with
// go-oidc, trusting only the certificate the server presented.
func TestAccOAuth2Mock(t *testing.T) {
	ep := OAuth2Mock(t)
	tr := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // the standard library's
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: ep.CertPool()}
	client := &http.Client{Transport: tr}
	ctx := oidc.ClientContext(t.Context(), client)
	issuer := ep.Issuer("artifactweave")
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		t.Fatal(err)
	}
	cfg := oauth2.Config{
		ClientID: "artifactweave", ClientSecret: "any", Endpoint: provider.Endpoint(),
		RedirectURL: "https://rp.test/callback", Scopes: []string{oidc.ScopeOpenID},
	}
	verifier, nonce := oauth2.GenerateVerifier(), "n-0S6_WzA2Mj"
	back, err := ep.SignIn(ctx, client, cfg.AuthCodeURL("st", oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce)),
		"alice", map[string]any{"email": "alice@example.test", "groups": []string{"ops"}})
	if err != nil {
		t.Fatal(err)
	}
	if back.Query().Get("state") != "st" || back.Host != "rp.test" {
		t.Fatalf("redirect %s", back)
	}
	tok, err := cfg.Exchange(ctx, back.Query().Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := tok.Extra("id_token").(string)
	idt, err := provider.Verifier(&oidc.Config{ClientID: "artifactweave"}).Verify(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	var claims struct{ Email string }
	if err := idt.Claims(&claims); err != nil {
		t.Fatal(err)
	}
	if idt.Issuer != issuer || idt.Subject != "alice" || idt.Nonce != nonce || claims.Email != "alice@example.test" {
		t.Fatalf("ID token %s %s %s %+v", idt.Issuer, idt.Subject, idt.Nonce, claims)
	}
	if _, err := ep.SignIn(ctx, client, "://", "alice", nil); err == nil {
		t.Fatal("a bad authorize URL was followed")
	}
}

// TestAccOAuth2MockStartsFromItsCopy starts mock-oauth2-server with its
// first source on a host that cannot resolve, as when ghcr.io/navikt does
// not answer, so only the project's copy can serve it. Until that copy
// can be pulled anonymously, as CI pulls it, the test skips and says what
// is missing; any other answer from GHCR fails it.
func TestAccOAuth2MockStartsFromItsCopy(t *testing.T) {
	RequireLinux(t)
	ctx := t.Context()
	copyRef := oauth2MockSources[1]
	refused, err := refusedAnonymously(ctx, copyRef)
	if err != nil {
		t.Fatal(err)
	}
	if refused != "" {
		t.Skipf("GHCR refuses an anonymous pull of mock-oauth2-server's copy %s (%s): run the "+
			".github/workflows/emulator-copy.yml workflow and make its package public; "+
			"docs/testing/ci.md, \"Azurite's copy\", has the steps", copyRef, refused)
	}
	sources := []string{"ghcr.invalid/navikt/mock-oauth2-server@" + oauth2MockDigest, copyRef}
	image, err := requireImage(ctx, sources...)
	if err != nil {
		t.Fatal(err)
	}
	if image != copyRef {
		t.Fatalf("got %s, want the copy %s", image, copyRef)
	}
	_, stop, err := runOAuth2Mock(context.Background(), []string{image})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
}

package access_test

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // G505: RFC 6238's default, which every authenticator app uses
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// totpAt is the RFC 6238 code of the base32 secret at now, computed here
// independently of the module's own implementation.
func totpAt(t *testing.T, secret string) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(now.Unix()/30)) //nolint:gosec // G115: a positive Unix time
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[off:off+4])&0x7fffffff%1_000_000)
}

// mfaWorld is newWorld with mfa.enabled set to on.
func mfaWorld(t *testing.T, on bool) (world, *access.Module) {
	t.Helper()
	w := newWorld(t)
	tokens, err := token.New(t.Context(), w.st, token.Options{Now: clock, KeyBits: 1024})
	if err != nil {
		t.Fatal(err)
	}
	a, err := authn.NewAuthenticator(w.st.Users(), w.st.Settings(), authn.Options{
		Hash: testHash, Now: clock, Tokens: tokens, Groups: w.st.Groups(), APIRestrictions: w.st.APIRestrictions(), MFA: on,
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := access.New(access.Deps{Store: w.st, Authenticator: a, Tokens: tokens, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	w.api = m.API()
	return w, m
}

// TestUnitModuleMFABinding: the module binds one MFA policy over the
// authenticator's switch, so the API refusal, the enrolment page, the
// approval page's code step, the REST reset and the start-up sweep agree.
func TestUnitModuleMFABinding(t *testing.T) {
	ctx := t.Context()
	w, m := mfaWorld(t, true)
	if w.api.MFA == nil || w.api.MFAPage == nil {
		t.Fatal("MFA contracts unbound while mfa.enabled is on")
	}
	status := func(want string) {
		t.Helper()
		if got, err := w.api.MFA.Status(ctx, "ann"); err != nil || got != want {
			t.Fatalf("Status = %q, %v; want %s", got, err, want)
		}
	}
	status(string(model.MFAEnroll))
	if _, err := w.api.Authenticator.Basic(ctx, "ann", "secret"); !errors.Is(err, authn.ErrMFARequired) {
		t.Fatalf("Basic with MFA on: %v", err)
	}
	v, err := w.api.MFAPage.Login(ctx, "ann", "secret")
	if err != nil || v.Secret == "" || !strings.Contains(v.URI, "secret="+v.Secret) {
		t.Fatalf("enrolment page Login = %+v, %v", v, err)
	}
	code := totpAt(t, v.Secret)
	if _, err := w.api.MFAPage.Confirm(ctx, v.Session, v.CSRF, code); err != nil {
		t.Fatal(err)
	}
	status(string(model.MFAVerify))

	// The approval page asks ann for a code and takes the next step's.
	start, err := w.api.NativeLogin.Start(ctx, accessapi.NativeRequest{
		Kind: "terraform", ClientID: "terraform-cli", RedirectURI: "http://localhost:10000/login", State: "s",
		Challenge: "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM", ChallengeMethod: "S256",
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := w.api.NativeLogin.Open(ctx, start.Browser, "", "")
	if err != nil {
		t.Fatal(err)
	}
	p, err = w.api.NativeLogin.Login(ctx, start.Browser, p.Session, p.CSRF, "ann", "secret")
	if err != nil || !p.MFARequired {
		t.Fatalf("approval Login = %+v, %v", p, err)
	}
	// The enrolment code's step is used: it is refused as a replay.
	if _, err := w.api.NativeLogin.VerifyMFA(ctx, start.Browser, p.Session, p.CSRF, code); !errors.Is(err, accessapi.ErrNativeLogin) {
		t.Fatalf("replayed enrolment code: %v", err)
	}
	// The next step's code passes. now is the package clock every test
	// shares; it is put back for the tests that follow.
	now = now.Add(30 * time.Second)
	t.Cleanup(func() { now = now.Add(-30 * time.Second) })
	p, err = w.api.NativeLogin.VerifyMFA(ctx, start.Browser, p.Session, p.CSRF, totpAt(t, v.Secret))
	if err != nil || p.User != "ann" {
		t.Fatalf("VerifyMFA = %+v, %v", p, err)
	}
	if redirect, err := w.api.NativeLogin.Consent(ctx, start.Browser, p.Session, p.CSRF, true); err != nil || redirect == "" {
		t.Fatalf("Consent = %q, %v", redirect, err)
	}

	// An enrolled user gets no second secret.
	if v, err := w.api.MFAPage.Login(ctx, "ann", "secret"); err != nil || !v.Enrolled || v.Secret != "" {
		t.Fatalf("enrolled Login = %+v, %v", v, err)
	}
	if n, err := m.ClearMFAWhenOff(ctx); err != nil || n != 0 {
		t.Fatalf("sweep with MFA on = %d, %v", n, err)
	}
	if err := w.api.MFA.Reset(ctx, "ann"); err != nil {
		t.Fatal(err)
	}
	status(string(model.MFAEnroll))
	if err := w.api.MFA.Reset(ctx, "nobody"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Reset of an unknown user: %v", err)
	}
	if _, err := w.api.MFA.Status(ctx, "nobody"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Status of an unknown user: %v", err)
	}

	t.Run("enrol_required_on_approval", func(t *testing.T) {
		start, err := w.api.NativeLogin.Start(ctx, accessapi.NativeRequest{
			Kind: "terraform", ClientID: "terraform-cli", RedirectURI: "http://localhost:10000/login", State: "s",
			Challenge: "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM", ChallengeMethod: "S256",
		})
		if err != nil {
			t.Fatal(err)
		}
		p, _ := w.api.NativeLogin.Open(ctx, start.Browser, "", "")
		if _, err := w.api.NativeLogin.Login(ctx, start.Browser, p.Session, p.CSRF, "ann", "secret"); !errors.Is(err, accessapi.ErrNativeMFAEnroll) {
			t.Fatalf("ENROLL user on the approval page: %v", err)
		}
	})
	t.Run("off", func(t *testing.T) {
		off, om := mfaWorld(t, false)
		if off.api.MFAPage != nil {
			t.Fatal("/ui/mfa bound while mfa.enabled is off")
		}
		if got, err := off.api.MFA.Status(ctx, "ann"); err != nil || got != string(model.MFANone) {
			t.Fatalf("Status with MFA off = %q, %v", got, err)
		}
		if _, err := off.api.Authenticator.Basic(ctx, "ann", "secret"); err != nil {
			t.Fatalf("Basic with MFA off: %v", err)
		}
		// An enrolment left from when MFA was on.
		must(t, off.st.MFA().Put(ctx, model.MFAEnrolment{User: "ann", Secret: []byte("12345678901234567890"), Confirmed: true}))
		if n, err := om.ClearMFAWhenOff(ctx); err != nil || n != 1 {
			t.Fatalf("sweep with MFA off = %d, %v", n, err)
		}
		if _, err := off.st.MFA().Get(ctx, "ann"); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("enrolment after the sweep: %v", err)
		}
	})
	t.Run("no_authenticator", func(t *testing.T) {
		bare, err := access.New(access.Deps{Store: w.st})
		if err != nil {
			t.Fatal(err)
		}
		if n, err := bare.ClearMFAWhenOff(ctx); err != nil || n != 0 {
			t.Fatalf("sweep without an authenticator = %d, %v", n, err)
		}
	})
}

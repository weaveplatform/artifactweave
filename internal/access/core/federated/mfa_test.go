package federated

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

type mfaWorld struct {
	db     *inmem.Store
	m      *MFA
	now    time.Time
	failed atomic.Int64
}

func newMFAWorld(t *testing.T) *mfaWorld {
	t.Helper()
	w := &mfaWorld{db: inmem.New(), now: time.Unix(1_800_000_000, 0)}
	w.m = &MFA{
		Store: w.db, Guard: w.db.Projects().Guard, Enabled: true,
		Now:    func() time.Time { return w.now },
		Failed: func(context.Context, string) { w.failed.Add(1) },
	}
	for _, u := range []model.User{
		{Name: "alice", Realm: model.RealmInternal, Status: model.UserEnabled},
		{Name: "legacy", Realm: "", Status: model.UserEnabled},
		{Name: "lena", Realm: model.RealmLDAP, Status: model.UserEnabled},
		{Name: "cora", Realm: model.RealmCrowd, Status: model.UserEnabled},
		{Name: "sam", Realm: model.RealmSAML, Status: model.UserEnabled},
		{Name: "otto", Realm: model.RealmOAuth, Status: model.UserEnabled},
		{Name: "hugo", Realm: model.RealmHTTPSSO, Status: model.UserEnabled},
		{Name: "dora", Realm: model.RealmInternal, Status: model.UserDisabled},
	} {
		if err := w.db.Users().Create(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// code is the current code for the secret Begin showed.
func (w *mfaWorld) code(t *testing.T, secret string, offset int) string {
	t.Helper()
	key, err := totpEncoding.DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	return hotp(key, uint64(int64(totpStep(w.now, totpPeriod))+int64(offset)), totpDigits, totpHash)
}

// enrol begins and confirms name's enrolment, returning the secret.
func (w *mfaWorld) enrol(t *testing.T, name string) string {
	t.Helper()
	e, err := w.m.Begin(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.m.Confirm(t.Context(), name, w.code(t, e.Secret, 0)); err != nil {
		t.Fatal(err)
	}
	return e.Secret
}

func (w *mfaWorld) status(t *testing.T, name string) model.MFAStatus {
	t.Helper()
	u, err := w.db.Users().Get(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	s, err := w.m.Status(t.Context(), u)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestUnitMFABeginRealms: internal, LDAP and Crowd users enrol; SAML, OAuth
// and HTTP SSO users rely on their IdP (research 44, XR-23), and enrolment
// needs mfa.enabled (XR-18).
func TestUnitMFABeginRealms(t *testing.T) {
	w := newMFAWorld(t)
	for _, name := range []string{"alice", "legacy", "lena", "cora"} {
		e, err := w.m.Begin(t.Context(), name)
		if err != nil || e.Secret == "" {
			t.Fatalf("%s: %+v, %v", name, e, err)
		}
		u, err := url.Parse(e.URI)
		if err != nil || u.Scheme != "otpauth" || u.Host != "totp" || u.Opaque != "" ||
			!strings.HasPrefix(e.URI, "otpauth://totp/artifactweave:"+name+"?secret="+e.Secret+"&") {
			t.Fatalf("%s: URI %s", name, e.URI)
		}
		q := u.Query()
		if q.Get("issuer") != "artifactweave" || q.Get("algorithm") != "SHA1" || q.Get("digits") != "6" || q.Get("period") != "30" {
			t.Fatalf("%s: parameters %v", name, q)
		}
		if key, _ := totpEncoding.DecodeString(e.Secret); len(key) != 20 {
			t.Fatalf("%s: secret is %d bytes", name, len(key))
		}
	}
	for _, name := range []string{"sam", "otto", "hugo"} {
		if _, err := w.m.Begin(t.Context(), name); !errors.Is(err, accessapi.ErrMFARealm) {
			t.Fatalf("%s: %v, want ErrMFARealm", name, err)
		}
		if s := w.status(t, name); s != model.MFANone {
			t.Fatalf("%s: status %s, want NONE", name, s)
		}
	}
	if _, err := w.m.Begin(t.Context(), "dora"); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Fatalf("disabled user: %v", err)
	}
	if _, err := w.m.Begin(t.Context(), "nobody"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("unknown user: %v", err)
	}
	off := *w.m
	off.Enabled = false
	if _, err := off.Begin(t.Context(), "alice"); !errors.Is(err, accessapi.ErrMFAOff) {
		t.Fatalf("MFA off: %v", err)
	}
}

// TestUnitMFAStatusTransitions: XR-17's transitions, on, enrol, reset and
// off, follow from the switch and the enrolment alone.
func TestUnitMFAStatusTransitions(t *testing.T) {
	w := newMFAWorld(t)
	ctx := t.Context()
	if s := w.status(t, "alice"); s != model.MFAEnroll {
		t.Fatalf("on: %s, want ENROLL", s)
	}
	// A secret not yet confirmed is not VERIFY (XR-19).
	e, err := w.m.Begin(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if s := w.status(t, "alice"); s != model.MFAEnroll {
		t.Fatalf("begun: %s, want ENROLL", s)
	}
	if err := w.m.Confirm(ctx, "alice", "12345"); !errors.Is(err, accessapi.ErrMFACode) {
		t.Fatalf("wrong code: %v", err)
	}
	if err := w.m.Confirm(ctx, "alice", w.code(t, e.Secret, 0)); err != nil {
		t.Fatal(err)
	}
	if s := w.status(t, "alice"); s != model.MFAVerify {
		t.Fatalf("confirmed: %s, want VERIFY", s)
	}
	if _, err := w.m.Begin(ctx, "alice"); !errors.Is(err, accessapi.ErrMFAEnrolled) {
		t.Fatalf("second Begin: %v", err)
	}
	if err := w.m.Confirm(ctx, "alice", w.code(t, e.Secret, 0)); !errors.Is(err, accessapi.ErrMFAEnrolled) {
		t.Fatalf("second Confirm: %v", err)
	}
	if err := w.m.Confirm(ctx, "lena", "123456"); !errors.Is(err, accessapi.ErrMFANotEnrolling) {
		t.Fatalf("Confirm before Begin: %v", err)
	}
	p := kernel.Principal{Name: "ALICE"}
	if s, err := w.m.Required(ctx, p); err != nil || s != model.MFAVerify {
		t.Fatalf("Required = %s, %v", s, err)
	}
	if err := w.m.Reset(ctx, "Alice"); err != nil {
		t.Fatal(err)
	}
	if s := w.status(t, "alice"); s != model.MFAEnroll {
		t.Fatalf("reset: %s, want ENROLL", s)
	}
	if err := w.m.Reset(ctx, "nobody"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("reset unknown: %v", err)
	}
	// A password sign-in as an SSO-realm user has nothing to verify, so it
	// is refused rather than let through.
	if _, err := w.m.Required(ctx, kernel.Principal{Name: "sam"}); !errors.Is(err, accessapi.ErrMFARealm) {
		t.Fatalf("Required SSO realm: %v", err)
	}
	if _, err := w.m.Required(ctx, kernel.Principal{Name: "nobody"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Required unknown: %v", err)
	}

	w.enrol(t, "lena")
	if n, err := w.m.ClearWhenOff(ctx); err != nil || n != 0 {
		t.Fatalf("ClearWhenOff while on = %d, %v", n, err)
	}
	off := *w.m
	off.Enabled = false
	if s, err := off.Required(ctx, p); err != nil || s != model.MFANone {
		t.Fatalf("off Required = %s, %v", s, err)
	}
	if n, err := off.ClearWhenOff(ctx); err != nil || n != 1 {
		t.Fatalf("ClearWhenOff = %d, %v", n, err)
	}
	// Back on, the enrolment turning MFA off deleted is gone: ENROLL.
	if s := w.status(t, "lena"); s != model.MFAEnroll {
		t.Fatalf("off and on again: %s, want ENROLL", s)
	}
	for _, f := range []func() error{
		func() error { return off.Confirm(ctx, "alice", "1") },
		func() error { _, err := off.Verify(ctx, "alice", "1"); return err },
	} {
		if err := f(); !errors.Is(err, accessapi.ErrMFAOff) {
			t.Fatalf("MFA off: %v", err)
		}
	}
}

// TestUnitMFAReplay: a code verifies once, sequentially and when sixteen
// requests present it at once; the next step's code verifies after it.
func TestUnitMFAReplay(t *testing.T) {
	w := newMFAWorld(t)
	secret := w.enrol(t, "alice")
	ctx := t.Context()
	// Confirm used the current step, so its code cannot sign in again.
	if ok, err := w.m.Verify(ctx, "alice", w.code(t, secret, 0)); err != nil || ok {
		t.Fatalf("enrolment code reused = %v, %v", ok, err)
	}
	next := w.code(t, secret, 1)
	if ok, err := w.m.Verify(ctx, "alice", next); err != nil || !ok {
		t.Fatalf("next step = %v, %v", ok, err)
	}
	if ok, err := w.m.Verify(ctx, "alice", next); err != nil || ok {
		t.Fatalf("sequential replay = %v, %v", ok, err)
	}
	// An earlier step inside the window is refused once a later one passed.
	if ok, err := w.m.Verify(ctx, "alice", w.code(t, secret, -1)); err != nil || ok {
		t.Fatalf("earlier step = %v, %v", ok, err)
	}

	w.now = w.now.Add(time.Minute)
	code := w.code(t, secret, 0)
	var (
		wg   sync.WaitGroup
		wins atomic.Int64
		errs atomic.Int64
	)
	for range 16 {
		wg.Go(func() {
			ok, err := w.m.Verify(ctx, "alice", code)
			if err != nil {
				errs.Add(1)
			}
			if ok {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 || errs.Load() != 0 {
		t.Fatalf("concurrent: %d wins, %d errors", wins.Load(), errs.Load())
	}
	// No enrolment, or one never confirmed, verifies nothing.
	if ok, err := w.m.Verify(ctx, "lena", "123456"); err != nil || ok {
		t.Fatalf("not enrolled = %v, %v", ok, err)
	}
	if _, err := w.m.Begin(ctx, "cora"); err != nil {
		t.Fatal(err)
	}
	if ok, err := w.m.Verify(ctx, "cora", "123456"); err != nil || ok {
		t.Fatalf("unconfirmed = %v, %v", ok, err)
	}
	if w.failed.Load() != 0 {
		t.Fatalf("replays counted: %d", w.failed.Load())
	}
}

// TestUnitMFAFailedCount: a wrong code counts once, toward the lock policy
// (XR-20); a replay never counts.
func TestUnitMFAFailedCount(t *testing.T) {
	w := newMFAWorld(t)
	secret := w.enrol(t, "alice")
	ctx := t.Context()
	wrong := "000000"
	for _, off := range []int{-1, 0, 1} {
		if w.code(t, secret, off) == wrong {
			wrong = "999999"
		}
	}
	if ok, err := w.m.Verify(ctx, "alice", wrong); err != nil || ok {
		t.Fatalf("wrong = %v, %v", ok, err)
	}
	if w.failed.Load() != 1 {
		t.Fatalf("wrong code counted %d times", w.failed.Load())
	}
	code := w.code(t, secret, 1)
	if ok, _ := w.m.Verify(ctx, "alice", code); !ok {
		t.Fatal("right code refused")
	}
	if ok, _ := w.m.Verify(ctx, "alice", code); ok {
		t.Fatal("replay accepted")
	}
	if w.failed.Load() != 1 {
		t.Fatalf("replay counted: %d", w.failed.Load())
	}
	// A wrong code at enrolment counts too.
	e, err := w.m.Begin(ctx, "lena")
	if err != nil {
		t.Fatal(err)
	}
	bad := "000000"
	if w.code(t, e.Secret, 0) == bad || w.code(t, e.Secret, 1) == bad || w.code(t, e.Secret, -1) == bad {
		bad = "999999"
	}
	if err := w.m.Confirm(ctx, "lena", bad); !errors.Is(err, accessapi.ErrMFACode) {
		t.Fatalf("Confirm wrong = %v", err)
	}
	if w.failed.Load() != 2 {
		t.Fatalf("enrolment wrong code counted %d", w.failed.Load())
	}
}

// TestUnitMFAFailsClosed: a store that cannot be read refuses rather than
// answering NONE or passing a code.
func TestUnitMFAFailsClosed(t *testing.T) {
	w := newMFAWorld(t)
	w.enrol(t, "alice")
	broken := *w.m
	broken.Store = brokenMFAStore{w.db}
	ctx := t.Context()
	u, _ := w.db.Users().Get(ctx, "alice")
	if s, err := broken.Status(ctx, u); err == nil || s != "" {
		t.Fatalf("Status = %q, %v", s, err)
	}
	if s, err := broken.Required(ctx, kernel.Principal{Name: "alice"}); err == nil || s != "" {
		t.Fatalf("Required = %q, %v", s, err)
	}
	if ok, err := broken.Verify(ctx, "alice", "123456"); err == nil || ok {
		t.Fatalf("Verify = %v, %v", ok, err)
	}
	if _, err := broken.Begin(ctx, "lena"); err == nil {
		t.Fatal("Begin over a broken store")
	}
	if err := broken.Confirm(ctx, "lena", "123456"); err == nil {
		t.Fatal("Confirm over a broken store")
	}
	guard := *w.m
	guard.Guard = func(context.Context) error { return errRead }
	if ok, err := guard.Verify(ctx, "alice", "123456"); !errors.Is(err, errRead) || ok {
		t.Fatalf("Verify with a failing guard = %v, %v", ok, err)
	}
}

// brokenMFAStore is a store whose enrolments cannot be read or written.
type brokenMFAStore struct{ *inmem.Store }

func (brokenMFAStore) MFA() port.MFAStore { return failingMFA{} }

type failingMFA struct{}

func (failingMFA) Get(context.Context, string) (model.MFAEnrolment, error) {
	return model.MFAEnrolment{}, errRead
}
func (failingMFA) Put(context.Context, model.MFAEnrolment) error         { return errRead }
func (failingMFA) Delete(context.Context, string) error                  { return errRead }
func (failingMFA) DeleteAll(context.Context) (int64, error)              { return 0, errRead }
func (failingMFA) Advance(context.Context, string, uint64) (bool, error) { return false, errRead }

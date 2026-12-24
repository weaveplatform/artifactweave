package authn

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// txDepth runs the store's transactions and counts those open, so the log
// handler can tell a line written inside one.
type txDepth struct {
	tx.Runner
	mu   sync.Mutex
	open int
}

func (d *txDepth) Tx(ctx context.Context, fn func(context.Context) error) error {
	return d.Runner.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the store's error, unchanged
		d.mu.Lock()
		d.open++
		d.mu.Unlock()
		defer func() {
			d.mu.Lock()
			d.open--
			d.mu.Unlock()
		}()
		return fn(ctx)
	})
}

func (d *txDepth) depth() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.open
}

// pendingLine is one captured log record.
type pendingLine struct {
	level slog.Level
	msg   string
	attrs map[string]string
	inTx  bool
}

// pendingLog is a slog.Handler that keeps every record with whether a
// transaction was open when it was written.
type pendingLog struct {
	mu    sync.Mutex
	depth *txDepth
	lines []pendingLine
}

func (l *pendingLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *pendingLog) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *pendingLog) WithGroup(string) slog.Handler            { return l }

func (l *pendingLog) Handle(_ context.Context, r slog.Record) error {
	line := pendingLine{level: r.Level, msg: r.Message, attrs: map[string]string{}, inTx: l.depth.depth() > 0}
	r.Attrs(func(a slog.Attr) bool {
		line.attrs[a.Key] = a.Value.String()
		return true
	})
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, line)
	return nil
}

func (l *pendingLog) take() []pendingLine {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.lines
	l.lines = nil
	return out
}

const (
	pendingSubject = "subject-of-the-assertion"
	pendingEmail   = "asserted@idp.example"
	pendingSetting = "the-configured-setting"
)

// pendingWorld is an authenticator over one external provider and one LDAP
// directory, both of which accept "bob".
type pendingWorld struct {
	db  *inmem.Store
	ext *fakeExternal
	dir *fakeDirectory
	a   *Authenticator
	log *pendingLog
}

// pendingKind is one sign-in path: an external provider's kind, or ldap.
type pendingKind struct {
	name     string
	provider accessapi.ExternalProvider
	// basic paths sign in through Basic with a password; the others
	// through PublishExternal, as a browser sign-in and HTTP SSO do.
	basic bool
	// subject is what the provider asserts, "" for those with none.
	subject string
	realm   string
}

func pendingKinds() []pendingKind {
	return []pendingKind{
		{name: "saml", provider: samlCorp, subject: pendingSubject, realm: model.RealmSAML},
		{name: "oauth", provider: accessapi.ExternalProvider{Kind: accessapi.ExternalOAuth, Name: "github"}, subject: pendingSubject, realm: model.RealmOAuth},
		{name: "crowd", provider: accessapi.ExternalProvider{Kind: accessapi.ExternalCrowd, Name: "default"}, basic: true, realm: model.RealmCrowd},
		{name: "httpsso", provider: accessapi.ExternalProvider{Kind: accessapi.ExternalHTTPSSO, Name: "default"}, realm: model.RealmHTTPSSO},
		{name: "ldap", basic: true},
	}
}

func (k pendingKind) ldap() bool { return k.provider == accessapi.ExternalProvider{} }

func (k pendingKind) label() string {
	if k.ldap() {
		return "ldap"
	}
	return k.provider.String()
}

func newPendingWorld(t *testing.T, k pendingKind, designated bool) pendingWorld {
	t.Helper()
	db := inmem.New()
	if err := db.Groups().Create(t.Context(), model.Group{Name: "everyone", AutoJoin: true}); err != nil {
		t.Fatal(err)
	}
	depth := &txDepth{Runner: db}
	log := &pendingLog{depth: depth}
	o := Options{
		Tx: depth, Guard: db.Projects().Guard, Groups: db.Groups(), Log: slog.New(log), SCIMSignInProvider: pendingSetting,
	}
	w := pendingWorld{db: db, log: log}
	login := ExternalLogin{Proof: [32]byte{7}, Provider: k.provider, Subject: k.subject, Email: pendingEmail, Known: true}
	w.ext = &fakeExternal{proof: [32]byte{7}, current: ExternalLogin{
		Proof: [32]byte{7}, Provider: k.provider, AutoCreate: true, Realm: k.realm, Designated: designated && !k.ldap(),
		InternalEmail: true,
	}}
	o.External = w.ext
	switch {
	case k.ldap():
		w.dir = &fakeDirectory{login: DirectoryLogin{Proof: [32]byte{1}, Email: pendingEmail, AutoCreate: true, Fresh: true}}
		o.Directory, o.ProvisionedViaDirectory = w.dir, designated
	case k.basic:
		o.ExternalPasswords = &fakePasswords{login: login}
	}
	a, _ := newAuth(t, db, o)
	w.a = a
	return w
}

// signIn signs bob in through k.
func (w pendingWorld) signIn(t *testing.T, k pendingKind) (kernel.Principal, error) {
	t.Helper()
	if k.basic {
		return w.a.Basic(t.Context(), "Bob", "the-password")
	}
	return w.a.PublishExternal(t.Context(), "Bob", ExternalLogin{
		Proof: [32]byte{7}, Provider: k.provider, Subject: k.subject, Email: pendingEmail, Known: true,
	})
}

func (w pendingWorld) bob(t *testing.T) model.User {
	t.Helper()
	u, err := w.db.Users().Get(t.Context(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// provisioned is bob as SCIM stores a user: internal, no password, the
// internal password disabled, and pending as given.
func provisioned(pending bool) model.User {
	return model.User{
		Name: "bob", Email: "bob@scim.example", Realm: model.RealmInternal, Status: model.UserEnabled,
		InternalPasswordDisabled: true, Groups: []string{"everyone"}, SignInPending: pending,
	}
}

// TestUnitPendingUserGate: a user SCIM created who has never signed in is
// signed in only by the designated provider, on every sign-in path (P22
// owner decisions 47 and 53).
func TestUnitPendingUserGate(t *testing.T) {
	for _, k := range pendingKinds() {
		t.Run(k.name, func(t *testing.T) {
			for _, tc := range []struct {
				name                string
				pending, designated bool
				refused             bool
			}{
				{"pending_not_designated", true, false, true},
				{"pending_designated", true, true, false},
				{"signed_in_not_designated", false, false, false},
				{"signed_in_designated", false, true, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					w := newPendingWorld(t, k, tc.designated)
					addUser(t, w.db, provisioned(tc.pending), "")
					before := w.bob(t)
					p, err := w.signIn(t, k)
					after := w.bob(t)
					lines := w.log.take()
					if !tc.refused {
						if err != nil || p.Name != "bob" {
							t.Fatalf("sign-in = %+v, %v", p, err)
						}
						if after.SignInPending {
							t.Fatal("the user is still pending after signing in")
						}
						if after.LastLoggedIn.IsZero() {
							t.Fatal("the sign-in recorded no login")
						}
						if k.subject != "" && w.ext.subjects["bob"] != k.subject {
							t.Fatalf("subjects = %v, want bob bound", w.ext.subjects)
						}
						if len(lines) != 0 {
							t.Fatalf("an accepted sign-in logged %+v", lines)
						}
						return
					}
					if !errors.Is(err, kernel.ErrBadCredentials) {
						t.Fatalf("sign-in error = %v, want kernel.ErrBadCredentials", err)
					}
					if errors.Is(err, kernel.ErrAccountLocked) || p.Name != "" {
						t.Fatalf("refusal = %+v, %v", p, err)
					}
					// Nothing is stored: no subject, no login, no failure, and the
					// user as it was, still pending.
					if !after.SignInPending || !after.LastLoggedIn.IsZero() || after.FailedLogins != 0 || after.Email != before.Email {
						t.Fatalf("a refused sign-in changed the user: %+v", after)
					}
					if len(w.ext.subjects) != 0 {
						t.Fatalf("a refused sign-in bound a subject: %v", w.ext.subjects)
					}
					if len(w.ext.published) != 0 || (w.dir != nil && len(w.dir.published) != 0) {
						t.Fatal("a refused sign-in published groups")
					}
					if len(lines) != 1 {
						t.Fatalf("log lines = %+v, want exactly one", lines)
					}
					line := lines[0]
					if line.msg != "provisioned user refused before first sign-in" || line.level != slog.LevelWarn {
						t.Fatalf("log line = %+v", line)
					}
					if line.inTx {
						t.Fatal("the warning was written inside the publishing transaction")
					}
					want := map[string]string{"user": "bob", "provider": k.label(), "designated": pendingSetting}
					if len(line.attrs) != len(want) {
						t.Fatalf("log attributes = %v, want exactly %v", line.attrs, want)
					}
					for key, v := range want {
						if line.attrs[key] != v {
							t.Fatalf("log attribute %s = %q, want %q", key, line.attrs[key], v)
						}
					}
					for _, v := range line.attrs {
						if strings.Contains(v, pendingSubject) || strings.Contains(v, pendingEmail) {
							t.Fatalf("the warning holds assertion content: %v", line.attrs)
						}
					}
					// Each further attempt is refused and logged again, and
					// none counts toward the lock policy.
					if _, err := w.signIn(t, k); !errors.Is(err, kernel.ErrBadCredentials) {
						t.Fatal(err)
					}
					if n := len(w.log.take()); n != 1 {
						t.Fatalf("second refusal logged %d lines, want 1", n)
					}
					if u := w.bob(t); u.FailedLogins != 0 || u.Status != model.UserEnabled {
						t.Fatalf("refusals counted against the user: %+v", u)
					}
				})
			}
		})
	}
}

// TestUnitPendingUserGateSession: the session of the first sign-in survives
// the clearing at its recheck, and no session from before SCIM created the
// user passes for the pending user.
func TestUnitPendingUserGateSession(t *testing.T) {
	saml, ldap := pendingKinds()[0], pendingKinds()[4]
	t.Run("designated_session_survives", func(t *testing.T) {
		for _, k := range []pendingKind{saml, ldap} {
			w := newPendingWorld(t, k, true)
			addUser(t, w.db, provisioned(true), "")
			p, err := w.signIn(t, k)
			if err != nil {
				t.Fatal(err)
			}
			again, err := w.a.Current(t.Context(), p, w.db.Tokens())
			if err != nil || again.Name != "bob" {
				t.Fatalf("%s: recheck after the first sign-in = %+v, %v", k.name, again, err)
			}
		}
	})
	t.Run("earlier_session_is_not_the_provisioned_user", func(t *testing.T) {
		for _, k := range []pendingKind{saml, ldap} {
			// Auto-creation off: bob signs in as a transient user, stored nowhere.
			w := newPendingWorld(t, k, false)
			w.ext.current.AutoCreate = false
			if w.dir != nil {
				w.dir.login.AutoCreate = false
			}
			var p kernel.Principal
			var err error
			if k.basic {
				p, err = w.a.Basic(t.Context(), "bob", "the-password")
			} else {
				p, err = w.a.PublishExternal(t.Context(), "bob", ExternalLogin{Proof: [32]byte{7}, Provider: k.provider, Subject: k.subject})
			}
			if err != nil || p.Identity != kernel.IdentityTransient {
				t.Fatalf("%s: transient sign-in = %+v, %v", k.name, p, err)
			}
			if _, err := w.a.Current(t.Context(), p, w.db.Tokens()); err != nil {
				t.Fatalf("%s: transient recheck: %v", k.name, err)
			}
			// SCIM now creates bob. The session predates the user and came
			// through a provider that is not designated.
			addUser(t, w.db, provisioned(true), "")
			if _, err := w.a.Current(t.Context(), p, w.db.Tokens()); !errors.Is(err, kernel.ErrBadCredentials) {
				t.Fatalf("%s: an earlier session acts as the pending user: %v", k.name, err)
			}
			if w.bob(t).SignInPending != true {
				t.Fatalf("%s: the recheck cleared the mark", k.name)
			}
		}
	})
}

// TestUnitPendingUserGateEdges: the cases around the gate that a table of
// outcomes does not reach.
func TestUnitPendingUserGateEdges(t *testing.T) {
	saml, ldap := pendingKinds()[0], pendingKinds()[4]
	t.Run("created_while_the_provider_answered", func(t *testing.T) {
		// Known false: no user was stored when the assertion was checked.
		w := newPendingWorld(t, saml, false)
		addUser(t, w.db, provisioned(true), "")
		_, err := w.a.PublishExternal(t.Context(), "bob", ExternalLogin{Proof: [32]byte{7}, Provider: saml.provider, Subject: saml.subject})
		if !errors.Is(err, kernel.ErrBadCredentials) || !w.bob(t).SignInPending {
			t.Fatalf("a user created during the sign-in was linked: %v", err)
		}
	})
	t.Run("failed_publication_keeps_the_mark", func(t *testing.T) {
		// The designated provider clears the mark, then publication fails:
		// the transaction takes the clearing back with it.
		w := newPendingWorld(t, saml, true)
		addUser(t, w.db, provisioned(true), "")
		w.ext.subjects = map[string]string{"bob": "another-subject"}
		if _, err := w.signIn(t, saml); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatal(err)
		}
		if u := w.bob(t); !u.SignInPending || !u.LastLoggedIn.IsZero() {
			t.Fatalf("a failed publication left the user %+v", u)
		}
		if lines := w.log.take(); len(lines) != 0 {
			t.Fatalf("a subject mismatch logged the pending warning: %+v", lines)
		}
	})
	t.Run("remembered_directory_login", func(t *testing.T) {
		w := newPendingWorld(t, ldap, false)
		w.dir.login.Fresh = false
		addUser(t, w.db, provisioned(true), "")
		if _, err := w.signIn(t, ldap); !errors.Is(err, kernel.ErrBadCredentials) || !w.bob(t).SignInPending {
			t.Fatalf("a remembered directory login passed the gate: %v", err)
		}
		w = newPendingWorld(t, ldap, true)
		w.dir.login.Fresh = false
		addUser(t, w.db, provisioned(true), "")
		if _, err := w.signIn(t, ldap); err != nil || w.bob(t).SignInPending {
			t.Fatalf("the designated directory's remembered login: %v", err)
		}
	})
	t.Run("designated_still_passes_linkable", func(t *testing.T) {
		// The setting never lets a provider take an administrator of
		// another realm (XR-04), pending or not.
		w := newPendingWorld(t, saml, true)
		u := provisioned(true)
		u.Admin = true
		addUser(t, w.db, u, "")
		if _, err := w.signIn(t, saml); !errors.Is(err, kernel.ErrBadCredentials) || !w.bob(t).SignInPending {
			t.Fatalf("the designated provider linked an administrator: %v", err)
		}
		if lines := w.log.take(); len(lines) != 0 {
			t.Fatalf("an administrator refusal logged the pending warning: %+v", lines)
		}
	})
	t.Run("disabled_and_locked_come_first", func(t *testing.T) {
		for status, want := range map[model.UserStatus]error{
			model.UserDisabled: kernel.ErrBadCredentials, model.UserLocked: kernel.ErrAccountLocked,
		} {
			w := newPendingWorld(t, saml, true)
			u := provisioned(true)
			u.Status = status
			addUser(t, w.db, u, "")
			if _, err := w.signIn(t, saml); !errors.Is(err, want) || !w.bob(t).SignInPending {
				t.Fatalf("%s: %v", status, err)
			}
		}
	})
	t.Run("store_failure_is_not_a_refusal", func(t *testing.T) {
		w := newPendingWorld(t, saml, true)
		u := provisioned(true)
		err := w.a.admitPending(t.Context(), &u, saml.label(), true)
		if err == nil || errors.Is(err, kernel.ErrBadCredentials) || !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("clearing the mark of an unstored user = %v", err)
		}
	})
	t.Run("default_logger", func(t *testing.T) {
		db := inmem.New()
		a, _ := newAuth(t, db, Options{})
		if a.log != slog.Default() {
			t.Fatal("a nil Options.Log is not slog.Default()")
		}
		// An error that is no pending refusal logs nothing and does not panic.
		a.warnPending(t.Context(), kernel.ErrBadCredentials)
		if got := (&pendingSignInError{user: "bob", provider: "ldap"}).Error(); !strings.Contains(got, "bob") || !strings.Contains(got, "ldap") {
			t.Fatal(got)
		}
	})
}

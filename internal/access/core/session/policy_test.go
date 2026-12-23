package session

import (
	"context"
	"errors"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitLifetimes: a zero or negative lifetime is the default the
// configuration loader would have given, and a set one is kept.
func TestUnitLifetimes(t *testing.T) {
	for _, c := range []struct {
		name               string
		in                 accessapi.Settings
		wantIdle, wantLife time.Duration
	}{
		{"unset", accessapi.Settings{}, 30 * time.Minute, 8 * time.Hour},
		{"negative", accessapi.Settings{NativeLoginSessionIdle: -1, NativeLoginSessionLifetime: -1}, 30 * time.Minute, 8 * time.Hour},
		{"set", accessapi.Settings{NativeLoginSessionIdle: time.Minute, NativeLoginSessionLifetime: time.Hour}, time.Minute, time.Hour},
		{"idle alone", accessapi.Settings{NativeLoginSessionIdle: time.Minute}, time.Minute, 8 * time.Hour},
	} {
		if idle, life := Lifetimes(c.in); idle != c.wantIdle || life != c.wantLife {
			t.Errorf("%s: Lifetimes = %v, %v; want %v, %v", c.name, idle, life, c.wantIdle, c.wantLife)
		}
	}
}

// storedUsers is a user store holding users by folded name.
type storedUsers struct {
	port.UserStore
	users map[string]model.User
	err   error
}

func (s storedUsers) Users() port.UserStore { return s }

func (s storedUsers) Get(_ context.Context, name string) (model.User, error) {
	if s.err != nil {
		return model.User{}, s.err
	}
	u, ok := s.users[name]
	if !ok {
		return model.User{}, kernel.ErrNotFound
	}
	return u, nil
}

// TestUnitBrowserEligible: a browser sign-in is refused for a
// disable_ui_access user and for a user of a realm that may not approve
// (XR-07, XR-16), by the stored user and not by what the principal claims;
// a user that cannot be read is refused with the read's error.
func TestUnitBrowserEligible(t *testing.T) {
	ctx := t.Context()
	users := map[string]model.User{}
	for name, u := range map[string]model.User{
		"legacy": {}, "ann": {Realm: model.RealmInternal}, "lena": {Realm: model.RealmLDAP},
		"cora": {Realm: model.RealmCrowd}, "sam": {Realm: model.RealmSAML}, "otto": {Realm: model.RealmOAuth},
		"hugo": {Realm: model.RealmHTTPSSO}, "odd": {Realm: "elsewhere"},
		"noui": {Realm: model.RealmInternal, DisableUIAccess: true},
	} {
		u.Name = name
		users[name] = u
	}
	eligible := BrowserEligible(storedUsers{users: users})
	for name, want := range map[string]error{
		"legacy": nil, "ann": nil, "lena": nil, "cora": nil, "sam": nil, "otto": nil,
		// The name is folded before it is read.
		"ANN":  nil,
		"hugo": accessapi.ErrNativeLogin, "odd": accessapi.ErrNativeLogin, "noui": accessapi.ErrNativeLogin,
		"gone": kernel.ErrNotFound,
	} {
		// An administrator's principal is refused like any other.
		err := eligible(ctx, kernel.Principal{Name: name, Admin: true, Password: true})
		if !errors.Is(err, want) || (want == nil) != (err == nil) {
			t.Errorf("%s: eligible = %v, want %v", name, err, want)
		}
	}
	errRead := errors.New("users unreadable")
	err := BrowserEligible(storedUsers{err: errRead})(ctx, kernel.Principal{Name: "ann"})
	if !errors.Is(err, errRead) || err.Error() != "browser account: "+errRead.Error() {
		t.Errorf("eligible with a failing read = %v", err)
	}
}

// TestUnitMFAPolicy: the policy's status becomes the session's state, an
// unknown status asks for enrolment rather than letting the password
// suffice, and an error comes back as it is, for the session to refuse on.
func TestUnitMFAPolicy(t *testing.T) {
	ctx := t.Context()
	errPolicy := errors.New("policy unreadable")
	for _, c := range []struct {
		name   string
		status model.MFAStatus
		err    error
		want   MFAState
	}{
		{"none", model.MFANone, nil, MFAOff},
		{"verify", model.MFAVerify, nil, MFACode},
		{"enroll", model.MFAEnroll, nil, MFAEnrol},
		{"unknown", model.MFAStatus("LATER"), nil, MFAEnrol},
		{"empty", "", nil, MFAEnrol},
		{"error", model.MFAVerify, errPolicy, MFAOff},
	} {
		var asked kernel.Principal
		policy := MFAPolicy(func(_ context.Context, p kernel.Principal) (model.MFAStatus, error) {
			asked = p
			return c.status, c.err
		})
		got, err := policy(ctx, kernel.Principal{Name: "ann"})
		if got != c.want || err != c.err { //nolint:errorlint // the policy's error, returned as it is
			t.Errorf("%s: MFAPolicy = %v, %v; want %v, %v", c.name, got, err, c.want, c.err)
		}
		if asked.Name != "ann" {
			t.Errorf("%s: the policy was asked about %q", c.name, asked.Name)
		}
	}
}

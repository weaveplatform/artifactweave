package storetest

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// runUserMFA checks the TOTP enrolment store (access/core/federated.MFA):
// Advance is the replay guard, so it moves only forward and only once per
// step, and an enrolment lives exactly as long as its user.
func runUserMFA(t *testing.T, factory Factory) {
	t.Run("UserMFA", func(t *testing.T) { testUserMFA(t, factory(t)) })
}

func testUserMFA(t *testing.T, s port.Store) {
	ctx := t.Context()
	m := s.MFA()
	_, err := m.Get(ctx, "alice")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	secret := []byte("12345678901234567890")
	created := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	e := model.MFAEnrolment{User: "alice", Secret: secret, Created: created}
	storekit.WantErr(t, m.Put(ctx, e), kernel.ErrNotFound)
	storekit.Must(t, s.Users().Create(ctx, user(1, "alice")))
	storekit.Must(t, m.Put(ctx, e))

	got, err := m.Get(ctx, "alice")
	storekit.Must(t, err)
	if got.User != "alice" || !bytes.Equal(got.Secret, secret) || got.Confirmed || got.LastStep != 0 || !got.Created.Equal(created) {
		t.Fatalf("Get = %+v", got)
	}
	// An unconfirmed enrolment verifies nothing, so it never advances.
	if ok, err := m.Advance(ctx, "alice", 5); err != nil || ok {
		t.Fatalf("Advance unconfirmed = %v, %v", ok, err)
	}
	e.Confirmed, e.LastStep = true, 10
	storekit.Must(t, m.Put(ctx, e))
	advance := func(step uint64, want bool) {
		t.Helper()
		if ok, err := m.Advance(ctx, "alice", step); err != nil || ok != want {
			t.Fatalf("Advance(%d) = %v, %v; want %v", step, ok, err, want)
		}
	}
	advance(10, false)
	advance(9, false)
	advance(11, true)
	advance(11, false)
	advance(13, true)
	advance(12, false)
	if ok, err := m.Advance(ctx, "nobody", 99); err != nil || ok {
		t.Fatalf("Advance unknown = %v, %v", ok, err)
	}

	// Sixteen requests presenting one code: exactly one advances.
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
		errs []error
	)
	for range 16 {
		wg.Go(func() {
			ok, err := m.Advance(ctx, "alice", 20)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
			}
			if ok {
				wins++
			}
		})
	}
	wg.Wait()
	if len(errs) != 0 || wins != 1 {
		t.Fatalf("concurrent Advance: %d wins, errors %v", wins, errs)
	}
	if got, _ := m.Get(ctx, "alice"); got.LastStep != 20 {
		t.Fatalf("LastStep = %d, want 20", got.LastStep)
	}

	// A user update keeps the enrolment; deleting the user drops it, so a
	// user created again under the name starts with none.
	u, err := s.Users().Get(ctx, "alice")
	storekit.Must(t, err)
	u.Email = "alice@other.example"
	storekit.Must(t, s.Users().Update(ctx, u))
	if _, err := m.Get(ctx, "alice"); err != nil {
		t.Fatalf("enrolment lost on update: %v", err)
	}
	storekit.Must(t, s.Users().Delete(ctx, "alice"))
	storekit.Must(t, s.Users().Create(ctx, user(1, "alice")))
	_, err = m.Get(ctx, "alice")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	storekit.Must(t, m.Put(ctx, model.MFAEnrolment{User: "alice", Secret: secret, Created: created}))
	storekit.Must(t, m.Delete(ctx, "alice"))
	storekit.Must(t, m.Delete(ctx, "alice"))
	_, err = m.Get(ctx, "alice")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	storekit.Must(t, s.Users().Create(ctx, user(2, "bob")))
	storekit.Must(t, m.Put(ctx, model.MFAEnrolment{User: "alice", Secret: secret, Created: created}))
	storekit.Must(t, m.Put(ctx, model.MFAEnrolment{User: "bob", Secret: secret, Created: created}))
	if n, err := m.DeleteAll(ctx); err != nil || n != 2 {
		t.Fatalf("DeleteAll = %d, %v", n, err)
	}
	_, err = m.Get(ctx, "bob")
	storekit.WantErr(t, err, kernel.ErrNotFound)
}

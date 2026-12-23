package inmem

import (
	"context"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// MFA returns the store of users' TOTP enrolments.
func (s *Store) MFA() port.MFAStore { return userMFA{s} }

func (s *Store) mfaT() *memtx.Table[string, model.MFAEnrolment] {
	return memtx.TableOf[string, model.MFAEnrolment](s.Store, "user_mfa")
}

type userMFA struct{ s *Store }

func (m userMFA) Get(ctx context.Context, user string) (model.MFAEnrolment, error) {
	var out model.MFAEnrolment
	err := m.s.Do(ctx, func() error {
		e, ok := m.s.mfaT().Get(user)
		if !ok {
			return memtx.NotFound("mfa enrolment", user)
		}
		out = e
		out.Secret = slices.Clone(e.Secret)
		return nil
	})
	return out, err
}

func (m userMFA) Put(ctx context.Context, e model.MFAEnrolment) error {
	return m.s.Do(ctx, func() error {
		if !m.s.usersT().Has(e.User) {
			return memtx.NotFound("user", e.User)
		}
		e.Secret = slices.Clone(e.Secret)
		m.s.mfaT().Put(e.User, e)
		return nil
	})
}

func (m userMFA) Delete(ctx context.Context, user string) error {
	return m.s.Do(ctx, func() error {
		m.s.mfaT().Del(user)
		return nil
	})
}

func (m userMFA) DeleteAll(ctx context.Context) (int64, error) {
	var n int64
	err := m.s.Do(ctx, func() error {
		n = m.s.mfaT().DeleteWhere(func(string, model.MFAEnrolment) bool { return true })
		return nil
	})
	return n, err
}

// Advance compares and sets under the store's lock, as the SQL store's one
// conditional UPDATE does.
func (m userMFA) Advance(ctx context.Context, user string, step uint64) (bool, error) {
	var ok bool
	err := m.s.Do(ctx, func() error {
		e, found := m.s.mfaT().Get(user)
		if !found || !e.Confirmed || e.LastStep >= step {
			return nil
		}
		e.LastStep = step
		m.s.mfaT().Put(user, e)
		ok = true
		return nil
	})
	return ok, err
}

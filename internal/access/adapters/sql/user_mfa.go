package sql

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// purposeMFASecret seals user_mfa.secret under the user name (decision
// 0017); Module lists it, so key rotation re-seals it.
const purposeMFASecret = "user_mfa.secret"

// MFA returns the store of users' TOTP enrolments (migration 0014).
func (s *Store) MFA() port.MFAStore { return userMFA{s} }

type userMFA struct{ s *Store }

func (m userMFA) Get(ctx context.Context, user string) (model.MFAEnrolment, error) {
	var (
		e       model.MFAEnrolment
		secret  []byte
		step    int64
		created sql.NullInt64
	)
	err := m.s.Q(ctx).QueryRowContext(ctx, m.s.Dialect().Rebind(
		"SELECT user_name, secret, confirmed, last_step, created_at FROM user_mfa WHERE user_name = ?"), user).
		Scan(&e.User, &secret, &e.Confirmed, &step, &created)
	if err != nil {
		return model.MFAEnrolment{}, m.s.Wrap(fmt.Sprintf("get mfa enrolment %q", user), err) //nolint:wrapcheck // Wrap names it
	}
	plain, err := m.s.Unseal(purposeMFASecret, e.User, secret)
	if err != nil {
		return model.MFAEnrolment{}, err //nolint:wrapcheck // Unseal names the purpose and row
	}
	e.Secret, e.LastStep, e.Created = []byte(plain), uint64(step), dialect.FromMicros(created) //nolint:gosec // G115: Advance stores only steps it was given, never negative
	return e, nil
}

func (m userMFA) Put(ctx context.Context, e model.MFAEnrolment) error {
	// Checked first: on PostgreSQL a foreign key violation would abort the
	// caller's whole transaction instead of answering ErrNotFound.
	if err := m.s.requireRows(ctx, "users", "name", "user", []string{e.User}); err != nil {
		return err
	}
	secret, err := m.s.Seal(purposeMFASecret, e.User, string(e.Secret))
	if err != nil {
		return err //nolint:wrapcheck // Seal names the purpose and row
	}
	_, err = m.s.Exec(ctx, "put mfa enrolment "+e.User,
		dialect.Upsert("user_mfa", []string{"user_name", "secret", "confirmed", "last_step", "created_at"}, []string{"user_name"}),
		e.User, secret, e.Confirmed, int64(e.LastStep), dialect.Micros(e.Created)) //nolint:gosec // G115: a Unix time step fits int64
	return err //nolint:wrapcheck // Exec names the operation
}

func (m userMFA) Delete(ctx context.Context, user string) error {
	_, err := m.s.Exec(ctx, "delete mfa enrolment "+user, "DELETE FROM user_mfa WHERE user_name = ?", user)
	return err //nolint:wrapcheck // Exec names the operation
}

func (m userMFA) DeleteAll(ctx context.Context) (int64, error) {
	n, err := m.s.Exec(ctx, "delete every mfa enrolment", "DELETE FROM user_mfa")
	return n, err //nolint:wrapcheck // Exec names the operation
}

// Advance is one conditional UPDATE whose affected row count decides: a read
// followed by a write would let two concurrent requests both accept a code.
func (m userMFA) Advance(ctx context.Context, user string, step uint64) (bool, error) {
	n, err := m.s.Exec(ctx, "advance mfa step "+user,
		"UPDATE user_mfa SET last_step = ? WHERE user_name = ? AND confirmed AND last_step < ?",
		int64(step), user, int64(step)) //nolint:gosec // G115: a Unix time step fits int64
	return n == 1, err //nolint:wrapcheck // Exec names the operation
}

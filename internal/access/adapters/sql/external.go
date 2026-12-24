package sql

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// ExternalMemberships returns the store of the memberships external
// providers' sign-ins added (migration 0012).
func (s *Store) ExternalMemberships() port.ExternalMembershipStore { return externalMemberships{s} }

// ExternalSubjects returns the store of external providers' stable subjects
// for stored users (migration 0013).
func (s *Store) ExternalSubjects() port.ExternalSubjectStore { return externalSubjects{s} }

type externalMemberships struct{ s *Store }

func (e externalMemberships) Owned(ctx context.Context, provider, user string) ([]string, error) {
	out := []string{}
	err := e.s.Rows(ctx, "list external memberships",
		"SELECT group_name FROM external_memberships WHERE provider = ? AND user_name = ? ORDER BY group_name",
		[]any{provider, user},
		func(r *sql.Rows) error {
			var g string
			err := r.Scan(&g)
			out = append(out, g)
			return err //nolint:wrapcheck // wrapped by Rows
		})
	return out, err
}

func (e externalMemberships) Own(ctx context.Context, provider, user, group string) error {
	// Checked first: on PostgreSQL a foreign key violation would abort the
	// caller's whole transaction instead of answering ErrNotFound.
	ok, err := e.s.Exists(ctx, "find membership",
		"SELECT 1 FROM group_members WHERE group_name = ? AND user_name = ?", group, user)
	if err != nil {
		return err //nolint:wrapcheck // Exists names the operation
	}
	if !ok {
		return fmt.Errorf("membership of %q in %q: %w", user, group, kernel.ErrNotFound)
	}
	_, err = e.s.Exec(ctx, "own external membership",
		dialect.InsertIgnore("external_memberships", []string{"provider", "group_name", "user_name"},
			[]string{"provider", "user_name", "group_name"}),
		provider, group, user)
	return err //nolint:wrapcheck // Exec names the operation
}

func (e externalMemberships) Disown(ctx context.Context, provider, user, group string) error {
	_, err := e.s.Exec(ctx, "disown external membership",
		"DELETE FROM external_memberships WHERE provider = ? AND user_name = ? AND group_name = ?",
		provider, user, group)
	return err //nolint:wrapcheck // Exec names the operation
}

// Release deletes from external_memberships only: group_members is left, and
// removeMember relies on the cascade in the other direction.
func (e externalMemberships) Release(ctx context.Context, user, group string) error {
	_, err := e.s.Exec(ctx, "release external membership",
		"DELETE FROM external_memberships WHERE user_name = ? AND group_name = ?", user, group)
	return err //nolint:wrapcheck // Exec names the operation
}

type externalSubjects struct{ s *Store }

func (e externalSubjects) Subject(ctx context.Context, provider, user string) (string, error) {
	var subject string
	err := e.s.Q(ctx).QueryRowContext(ctx, e.s.Dialect().Rebind(
		"SELECT subject FROM external_subjects WHERE provider = ? AND user_name = ?"),
		provider, user).Scan(&subject)
	return subject, e.s.Wrap(fmt.Sprintf("get external subject %s %q", provider, user), err) //nolint:wrapcheck // Wrap names it
}

func (e externalSubjects) Bind(ctx context.Context, provider, user, subject string) (string, error) {
	if err := e.s.requireRows(ctx, "users", "name", "user", []string{user}); err != nil {
		return "", err
	}
	// Insert-or-keep, then read: of two sign-ins binding at once, both read
	// the subject that was first, and the loser is refused by its caller.
	if _, err := e.s.Exec(ctx, "bind external subject",
		dialect.InsertIgnore("external_subjects", []string{"provider", "user_name", "subject"},
			[]string{"provider", "user_name"}),
		provider, user, subject); err != nil {
		return "", err //nolint:wrapcheck // Exec names the operation
	}
	return e.Subject(ctx, provider, user)
}

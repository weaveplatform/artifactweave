package inmem

import (
	"context"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// ExternalMemberships returns the store of the memberships external
// providers' sign-ins added.
func (s *Store) ExternalMemberships() port.ExternalMembershipStore { return externalMemberships{s} }

// ExternalSubjects returns the store of external providers' stable subjects
// for stored users.
func (s *Store) ExternalSubjects() port.ExternalSubjectStore { return externalSubjects{s} }

// ownership is an external_memberships row.
type ownership struct{ Provider, Group, User string }

// subjectKey is an external_subjects row's key.
type subjectKey struct{ Provider, User string }

func (s *Store) ownershipT() *memtx.Table[ownership, struct{}] {
	return memtx.TableOf[ownership, struct{}](s.Store, "external_memberships")
}

func (s *Store) subjectsT() *memtx.Table[subjectKey, string] {
	return memtx.TableOf[subjectKey, string](s.Store, "external_subjects")
}

// pruneExternal drops the external and MFA rows whose membership or user is gone,
// which the SQL schema's cascades do; call it under the store's lock after
// any write that removes a membership or a user.
func (s *Store) pruneExternal() {
	s.ownershipT().DeleteWhere(func(o ownership, _ struct{}) bool {
		return !s.membersT().Has(membership{o.Group, o.User})
	})
	s.subjectsT().DeleteWhere(func(k subjectKey, _ string) bool { return !s.usersT().Has(k.User) })
	// The SQL schema cascades user_mfa from users too: without this a user
	// created again under a deleted user's name would inherit the secret.
	s.mfaT().DeleteWhere(func(user string, _ model.MFAEnrolment) bool { return !s.usersT().Has(user) })
}

type externalMemberships struct{ s *Store }

func (e externalMemberships) Owned(ctx context.Context, provider, user string) ([]string, error) {
	out := []string{}
	err := e.s.Do(ctx, func() error {
		for o := range e.s.ownershipT().Rows {
			if o.Provider == provider && o.User == user {
				out = append(out, o.Group)
			}
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}

func (e externalMemberships) Own(ctx context.Context, provider, user, group string) error {
	return e.s.Do(ctx, func() error {
		if !e.s.membersT().Has(membership{group, user}) {
			return memtx.NotFound("membership", user+" in "+group)
		}
		e.s.ownershipT().Put(ownership{provider, group, user}, struct{}{})
		return nil
	})
}

func (e externalMemberships) Disown(ctx context.Context, provider, user, group string) error {
	return e.s.Do(ctx, func() error {
		e.s.ownershipT().Del(ownership{provider, group, user})
		return nil
	})
}

func (e externalMemberships) Release(ctx context.Context, user, group string) error {
	return e.s.Do(ctx, func() error {
		e.s.ownershipT().DeleteWhere(func(o ownership, _ struct{}) bool { return o.User == user && o.Group == group })
		return nil
	})
}

type externalSubjects struct{ s *Store }

func (e externalSubjects) Subject(ctx context.Context, provider, user string) (string, error) {
	var out string
	err := e.s.Do(ctx, func() error {
		var ok bool
		if out, ok = e.s.subjectsT().Get(subjectKey{provider, user}); !ok {
			return memtx.NotFound("external subject", provider+" "+user)
		}
		return nil
	})
	return out, err
}

func (e externalSubjects) Bind(ctx context.Context, provider, user, subject string) (string, error) {
	var out string
	err := e.s.Do(ctx, func() error {
		if !e.s.usersT().Has(user) {
			return memtx.NotFound("user", user)
		}
		k := subjectKey{provider, user}
		var ok bool
		if out, ok = e.s.subjectsT().Get(k); !ok {
			e.s.subjectsT().Put(k, subject)
			out = subject
		}
		return nil
	})
	return out, err
}

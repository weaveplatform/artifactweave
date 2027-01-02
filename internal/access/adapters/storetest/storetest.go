package storetest

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/port"
)

// Factory returns a fresh, empty access store and registers the store's
// cleanup with t.
type Factory func(t *testing.T) port.Store

// Run runs the access contract on stores from newStore, one subtest per
// concern, each on a store of its own: IdentityPages, Users, UserLockout,
// Groups, Memberships, Permissions, Tokens, Keypairs, Certificates,
// TrustedKeys, TrustedKeyByAlias, SigningKeys, BundleSigningKeys, BundleKeysApartFromTokenKeys,
// Projects, Roles, Environments, ProjectMembers,
// Assignments, ProjectAuthorities, ProjectAuthoritySnapshots, APIRestrictions,
// APIRestrictionConcurrentAudit, PermissionPages, IdentityOrigins,
// IdentityChangeReports, ExternalMemberships, ExternalSubjects, UserMFA,
// LifecycleReports and ReadTransaction.
func Run(t *testing.T, newStore Factory) {
	t.Helper()
	runIdentity(t, newStore)
	runPermissionPages(t, newStore)
	runProjects(t, newStore)
	runAPIRestrictions(t, newStore)
	runIdentityFederation(t, newStore)
	runExternalMemberships(t, newStore)
	runUserMFA(t, newStore)
	runLifecycleReports(t, newStore)
	t.Run("ReadTransaction", func(t *testing.T) { testReadTransaction(t, newStore(t)) })
}

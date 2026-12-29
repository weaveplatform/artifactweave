package port

import (
	"context"
	"errors"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// FailedLoginResult distinguishes a new lock transition from an already locked user.
type FailedLoginResult struct {
	Locked      bool
	NewlyLocked bool
}

// UserStore persists users. A user's Groups are its memberships, kept in
// the group_members table shared with GroupStore.
type UserStore interface {
	// Create stores u and its memberships; kernel.ErrConflict when the name
	// exists, kernel.ErrNotFound when a named group does not.
	Create(ctx context.Context, u model.User) error
	// Get returns the user with Groups sorted.
	Get(ctx context.Context, name string) (model.User, error)
	// Update replaces the user's fields and memberships.
	Update(ctx context.Context, u model.User) error
	// Delete removes the user and its memberships.
	Delete(ctx context.Context, name string) error
	// List returns users ordered by name.
	List(ctx context.Context, p kernel.Page) ([]model.User, string, error)
	// ListSummaries filters and pages public fields without hydrating secrets
	// or memberships. The cursor is the last name, in the requested order.
	ListSummaries(ctx context.Context, f UserFilter, p kernel.Page) ([]UserSummary, string, error)
	// RecordLogin sets LastLoggedIn and resets FailedLogins.
	RecordLogin(ctx context.Context, name string, at time.Time) error
	// RecordFailedLogin adds one to FailedLogins in one atomic step and,
	// when lockAt is positive and the count reaches it, sets an enabled
	// user's Status to locked. It reports whether the user is locked
	// afterwards. kernel.ErrNotFound when the user does not exist.
	RecordFailedLogin(ctx context.Context, name string, lockAt int) (bool, error)
	// RecordFailedLoginResult captures both states under the same user guard.
	RecordFailedLoginResult(ctx context.Context, name string, lockAt int) (FailedLoginResult, error)
	// Unlock sets locked users among names back to enabled and resets
	// their FailedLogins; with no names it unlocks every locked user.
	// Unknown names are ignored.
	Unlock(ctx context.Context, names ...string) error
	// Locked returns the names of locked users, ordered.
	Locked(ctx context.Context) ([]string, error)
	// LockedPage pages the names of locked users in Locked's order, so a
	// caller can write the list as it reads it. The cursor is the last name.
	LockedPage(ctx context.Context, p kernel.Page) ([]string, string, error)
}

// GroupStore persists groups.
type GroupStore interface {
	// Create stores g and its members; kernel.ErrConflict when the name exists,
	// kernel.ErrNotFound when a member does not.
	Create(ctx context.Context, g model.Group) error
	// Get returns the group with Members sorted.
	Get(ctx context.Context, name string) (model.Group, error)
	// Update replaces the group's fields and members.
	Update(ctx context.Context, g model.Group) error
	// Delete removes the group and its memberships.
	Delete(ctx context.Context, name string) error
	// List returns groups ordered by name.
	List(ctx context.Context, p kernel.Page) ([]model.Group, string, error)
	// ListNames filters and pages group names without loading member lists.
	ListNames(ctx context.Context, f IdentityFilter, p kernel.Page) ([]string, string, error)
	// AddMembers adds users to the group; adding a member twice is not an
	// error. kernel.ErrNotFound when the group or a user does not exist.
	AddMembers(ctx context.Context, group string, users ...string) error
	// RemoveMembers removes users from the group; removing a non-member is
	// not an error.
	RemoveMembers(ctx context.Context, group string, users ...string) error
	// AutoJoin returns the names of groups new users join, ordered.
	AutoJoin(ctx context.Context) ([]string, error)
}

// ExternalMembershipStore records which group memberships an external
// identity provider's sign-ins added (docs/research/44-external-identity-sessions-mfa.md,
// XR-06), so a provider whose 7.x setting replaces its groups
// (Crowd's override_all_groups_upon_login) removes only memberships it gave.
// provider is accessapi.ExternalProvider.String(). A row lives only as long
// as its membership: removing the member, or deleting the group or the user,
// removes it.
type ExternalMembershipStore interface {
	// Owned returns the groups provider added user to, sorted.
	Owned(ctx context.Context, provider, user string) ([]string, error)
	// Own records that provider added user's membership in group; owning it
	// twice is not an error. kernel.ErrNotFound when user is not a member.
	Own(ctx context.Context, provider, user, group string) error
	// Disown forgets the record; forgetting a missing one is not an error.
	Disown(ctx context.Context, provider, user, group string) error
	// Release forgets every provider's record for user's membership in
	// group and keeps the membership itself, so that no provider's replace
	// setting removes a member another authority (SCIM, P22 ruling R11)
	// now lists. Releasing a membership nobody owns is not an error.
	Release(ctx context.Context, user, group string) error
}

// ExternalSubjectStore records each external provider's stable subject for
// the stored users its sign-ins created or linked (research 44, XR-03), so
// a later sign-in under the same name with another subject is refused. A
// record lives only as long as its user.
type ExternalSubjectStore interface {
	// Subject returns provider's recorded subject for user;
	// kernel.ErrNotFound when none is recorded.
	Subject(ctx context.Context, provider, user string) (string, error)
	// Bind records subject for provider and user unless one is recorded,
	// and returns the recorded one, which differs from subject when
	// another was there first. kernel.ErrNotFound when user is not stored.
	Bind(ctx context.Context, provider, user, subject string) (string, error)
}

// MFAStore holds each user's TOTP enrolment (research 44, XR-19 and XR-20).
// A row lives only as long as its user. The SQL store seals Secret; nothing
// replicates the rows (XR-24).
type MFAStore interface {
	// Get returns user's enrolment; kernel.ErrNotFound when there is none.
	Get(ctx context.Context, user string) (model.MFAEnrolment, error)
	// Put creates or replaces user's enrolment. kernel.ErrNotFound when the
	// user is not stored.
	Put(ctx context.Context, e model.MFAEnrolment) error
	// Delete removes user's enrolment; removing a missing one is not an
	// error.
	Delete(ctx context.Context, user string) error
	// DeleteAll removes every enrolment and reports how many it removed.
	DeleteAll(ctx context.Context) (int64, error)
	// Advance moves a confirmed enrolment's last accepted step to step if
	// step is later, in one conditional write, and reports whether it did.
	// It is the replay guard: of two calls for one step, exactly one
	// reports true.
	Advance(ctx context.Context, user string, step uint64) (bool, error)
}

// PermissionStore persists permissions in the Access v2 shape (decision
// 0006). Grants and targets are mirrored into their own tables so the
// authorizer looks permissions up by principal and by target.
type PermissionStore interface {
	// Create stores p; kernel.ErrConflict when the name exists.
	Create(ctx context.Context, p model.Permission) error
	// Get returns the permission.
	Get(ctx context.Context, name string) (model.Permission, error)
	// Update replaces the permission.
	Update(ctx context.Context, p model.Permission) error
	// Delete removes the permission.
	Delete(ctx context.Context, name string) error
	// List returns permissions ordered by name.
	List(ctx context.Context, p kernel.Page) ([]model.Permission, string, error)
	// ForPrincipal returns the permissions that grant any action to user or
	// to any of groups, ordered by name.
	ForPrincipal(ctx context.Context, user string, groups []string) ([]model.Permission, error)
	// WithTarget returns the permissions naming target (a repository key, a
	// build repository, or an ANY target) in any resource, ordered by name.
	WithTarget(ctx context.Context, target string) ([]model.Permission, error)
	// Page returns, ordered by name, up to q.Limit permissions named after
	// q.After, and whether more follow: the store reads one past the page.
	// Unlike List it neither encodes its position nor caps Limit, because
	// Access v2's cursor is a bare permission name and its limit reaches
	// 99,999 (getpermissions).
	Page(ctx context.Context, q PermissionQuery) ([]model.Permission, bool, error)
}

// PermissionQuery asks PermissionStore.Page for one page of permissions.
type PermissionQuery struct {
	// After is the name the page starts after; "" starts at the first.
	After string
	// Limit is the page's size, at least 1.
	Limit int
	// Granting, when set, keeps only the permissions that grant some action
	// to one of Users or one of Groups, as ForPrincipal does for one user.
	Granting bool
	// Users and Groups are the principals Granting matches, by their
	// stored names: a user's folded name, a group's exact one.
	Users  []string
	Groups []string
}

// DigestKind selects which token digest ByDigest matches.
type DigestKind int

// Token digests.
const (
	DigestAccess DigestKind = iota + 1
	DigestRefresh
	DigestReference
)

// TokenFilter narrows token listings.
type TokenFilter struct {
	Subject string
	// Subjects, when set, lists only tokens of one of these subjects: a
	// clone's user owns the tokens issued under its own issuer and under
	// the issuer of the instance it was cloned from (CLONE-01).
	Subjects []string
	// Purpose, when set, lists only tokens of that purpose.
	Purpose string
}

// TokenStore persists access token records. The tokens themselves are never
// stored, except a purposed token's Secret, which stores seal.
type TokenStore interface {
	// Create stores t; kernel.ErrConflict when the ID or a digest exists, or
	// when the subject already has a token of t's purpose.
	Create(ctx context.Context, t model.Token) error
	// Get returns the token with id.
	Get(ctx context.Context, id string) (model.Token, error)
	// ByDigest returns the token whose digest of the given kind is digest,
	// which is how revocation by value and refresh find the record.
	ByDigest(ctx context.Context, kind DigestKind, digest []byte) (model.Token, error)
	// List returns tokens ordered by (IssuedAt, ID).
	List(ctx context.Context, f TokenFilter, p kernel.Page) ([]model.Token, string, error)
	// Delete removes the token, revoking it.
	Delete(ctx context.Context, id string) error
	// Touch sets LastUsed.
	Touch(ctx context.Context, id string, at time.Time) error
	// DeleteExpired removes tokens that expired before t and returns how
	// many; tokens that never expire are kept.
	DeleteExpired(ctx context.Context, before time.Time) (int64, error)
	// ExpiringUnnotified returns at most limit tokens issued here (no
	// Origin) that expire after after and no later than until and whose
	// expiry has not been announced (ExpiryNotified is zero), ordered by
	// expiry and id. The expiry sweep reads its batches with it (HOOK-08).
	ExpiringUnnotified(ctx context.Context, after, until time.Time, limit int) ([]model.Token, error)
	// MarkExpiryNotified sets ExpiryNotified on the token with id to at,
	// unless it is set already; false when the token is gone or was
	// marked, so of two sweeps that read the same token only one
	// announces it.
	MarkExpiryNotified(ctx context.Context, id string, at time.Time) (bool, error)
}

// KeypairField is one field of a key pair that SetKeypairField writes on
// its own.
type KeypairField int

// ErrUnknownKeypairField is SetKeypairField's error for a field it does not
// know.
var ErrUnknownKeypairField = errors.New("unknown key pair field")

// The fields SetKeypairField writes.
const (
	KeypairPublicKey KeypairField = iota + 1
	KeypairPrivateKey
	KeypairPassphrase
)

// KeyStore persists key material: repository key pairs, trusted CA
// certificates, trusted release-bundle keys and access token signing keys.
// Private keys and passphrases are sealed. Release bundle signing keys are
// BundleKeyStore's.
type KeyStore interface {
	// CreateKeypair stores k; kernel.ErrConflict when the name exists.
	CreateKeypair(ctx context.Context, k api.Keypair) error
	// Keypair returns the key pair called name.
	Keypair(ctx context.Context, name string) (api.Keypair, error)
	// Keypairs returns every key pair ordered by name.
	Keypairs(ctx context.Context) ([]api.Keypair, error)
	// UpdateKeypair replaces a key pair.
	UpdateKeypair(ctx context.Context, k api.Keypair) error
	// DeleteKeypair removes a key pair. Refusing to remove one a repository
	// still uses (RepoStore.UsingKeypair) is the caller's decision.
	DeleteKeypair(ctx context.Context, name string) error
	// SetKeypairField sets one field of the key pair called name to value
	// and keeps the others, creating a GPG pair aliased name that holds that
	// field alone when there is none. It is one statement: the instance GPG
	// key's halves and passphrase are written independently, and two
	// writers of different fields must both keep theirs.
	SetKeypairField(ctx context.Context, name string, field KeypairField, value string) error

	// PutCertificate creates or replaces the certificate with c.Alias.
	PutCertificate(ctx context.Context, c api.Certificate) error
	// Certificate returns the certificate with alias.
	Certificate(ctx context.Context, alias string) (api.Certificate, error)
	// Certificates returns every certificate ordered by alias.
	Certificates(ctx context.Context) ([]api.Certificate, error)
	// DeleteCertificate removes a certificate.
	DeleteCertificate(ctx context.Context, alias string) error

	// CreateTrustedKey stores k; kernel.ErrConflict when the kid or alias
	// exists.
	CreateTrustedKey(ctx context.Context, k model.TrustedKey) error
	// EnsureTrustedKey stores k unless a key already holds k.Alias, and
	// returns the key under the alias with whether it is k, just stored. A
	// taken alias is not an error: inside a PostgreSQL transaction a unique
	// violation aborts the whole transaction, so a concurrent writer of the
	// alias must not make the caller's transaction fail (#2130).
	// kernel.ErrConflict only when k.Kid is taken; k.Alias must be set.
	EnsureTrustedKey(ctx context.Context, k model.TrustedKey) (model.TrustedKey, bool, error)
	// TrustedKey returns the trusted key with kid.
	TrustedKey(ctx context.Context, kid string) (model.TrustedKey, error)
	// TrustedKeyByAlias returns the trusted key stored under exactly alias,
	// compared with regard to case; kernel.ErrNotFound when there is none.
	// A key stored without an alias is never found, by any alias.
	TrustedKeyByAlias(ctx context.Context, alias string) (model.TrustedKey, error)
	// TrustedKeys returns every trusted key ordered by kid.
	TrustedKeys(ctx context.Context) ([]model.TrustedKey, error)
	// DeleteTrustedKey removes a trusted key.
	DeleteTrustedKey(ctx context.Context, kid string) error

	// PutSigningKey creates or replaces the token signing key with k.Alias.
	PutSigningKey(ctx context.Context, k model.SigningKey) error
	// SigningKey returns the token signing key with alias.
	SigningKey(ctx context.Context, alias string) (model.SigningKey, error)
	// SigningKeys returns every token signing key ordered by alias.
	SigningKeys(ctx context.Context) ([]model.SigningKey, error)
	// DeleteSigningKey removes a token signing key.
	DeleteSigningKey(ctx context.Context, alias string) error
}

// BundleKeyStore persists the release bundle signing keys (decision 0023)
// in a table of their own, so the default flag is single among bundle keys
// alone and never touches a token signing key. The private key and
// passphrase are sealed.
type BundleKeyStore interface {
	// Create stores k as given; kernel.ErrConflict when the alias exists,
	// or when k.IsDefault and another key is already the default.
	Create(ctx context.Context, k model.BundleSigningKey) error
	// Get returns the key with alias.
	Get(ctx context.Context, alias string) (model.BundleSigningKey, error)
	// List returns every key ordered by alias.
	List(ctx context.Context) ([]model.BundleSigningKey, error)
	// Default returns the default key; kernel.ErrNotFound when none is.
	Default(ctx context.Context) (model.BundleSigningKey, error)
	// SetDefault makes the key with alias the default and clears the flag
	// on every other bundle key in the same transaction, in this store
	// only; kernel.ErrNotFound when there is no such key.
	SetDefault(ctx context.Context, alias string) error
	// Rename moves the key at oldAlias to newAlias with its material and
	// default flag; kernel.ErrNotFound when oldAlias is unknown and
	// kernel.ErrConflict when newAlias is another key's.
	Rename(ctx context.Context, oldAlias, newAlias string) error
	// Delete removes the key with alias.
	Delete(ctx context.Context, alias string) error
}

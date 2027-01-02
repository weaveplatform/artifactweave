package app

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	accessmodule "github.com/weaveplatform/artifactweave/internal/access"
	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/oidc"
	"github.com/weaveplatform/artifactweave/internal/access/core/roles"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/multipart"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	dockerhttp "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker/http"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// The route × principal matrix (#84, the verification decision 0006 asks
// for): every implemented route, called by each of a fixed set of
// principals. A row names who may make its request with a rule written from
// the permission model (administrators, signedIn, holds, ...), and each
// principal's expected status follows from that rule and what the principal
// holds, never from what the handlers answer today.
// TestAccMatrixCoversImplemented fails while an implemented route has no row.

// matrixGrant is content a principal holds: actions on the paths of a
// repository under a prefix ("" is all of it; repo "*" is every repository).
type matrixGrant struct {
	repo, under string
	actions     api.Actions
}

// matrixPrincipal is one caller, and what the permission model says it is.
type matrixPrincipal struct {
	// name is the subtest name and a row's {p}.
	name string
	// user is the user it acts as, a row's {u}.
	user string
	// anonymous: no credentials; anonymousOn: anonymous access is on.
	anonymous, anonymousOn bool
	// bad: credentials that do not verify, which every route answers 401.
	bad bool
	// token: an access token with scope, as a Bearer credential,
	// authenticates it.
	token bool
	scope string
	// narrowed: a token scope narrower than the user's identity, which must
	// not become a broader credential (decision 0005: scopes only narrow).
	narrowed bool
	// registry: a registry token, which only the registry's routes accept
	// (decision 0005).
	registry bool
	// identity: the token's identity when its user need not be stored: an
	// OIDC exchange's, which a registry token keeps, or a transient user's
	// an administrator minted for a name that is no stored user.
	identity kernel.TokenIdentity
	// admin: acts as an administrator.
	admin bool
	// resources: holds the Manage Resources role, which reads every
	// repository's configuration and reaches nothing else (decision 0006).
	resources bool
	grants    []matrixGrant
	// excludes are the path suffixes its grants leave out, as a permission
	// target's exclude pattern **/*<suffix> does.
	excludes []string
	// system: the system areas a token scope lets it read
	// (system:<area>:r), which grant no content.
	system []string
	// systemWrite and systemDelete: the areas its scope lets it write
	// (system:<area>:w) and delete in (system:<area>:d). Each action is its
	// own letter: writing an area does not read it.
	systemWrite, systemDelete []string
}

const (
	rwd        = api.ActionRead | api.ActionWrite | api.ActionDelete
	rawd       = rwd | api.ActionAnnotate
	allContent = rawd | api.ActionManage
)

// matrixPrincipals are the callers. The fixture gives each what its grants
// say: libs-local is repository A and libs-b repository B.
var matrixPrincipals = []matrixPrincipal{
	// An administrator holds every action everywhere.
	{name: "admin", user: "admin", admin: true, grants: []matrixGrant{{"*", "", allContent}}},
	// An administrator through a group with admin privileges, not the flag.
	{name: "gadmin", user: "gadmin", admin: true, grants: []matrixGrant{{"*", "", allContent}}},
	{name: "nobody", user: "nobody"},
	// Manage Resources holders, through the user's flag and through a
	// group's: they read every repository's configuration, and hold no
	// content and no admin route.
	{name: "resmgr", user: "resmgr", resources: true},
	{name: "gresmgr", user: "gresmgr", resources: true},
	// resmgr's token scoped to A, where it holds nothing: a scope of
	// resource entries alone keeps no role.
	{
		name: "tok-resmgr-repo", user: "resmgr", token: true, scope: "artifact:libs-local:*",
		narrowed: true,
	},
	// Grants on artifactory-build-info are the build resource's (#165).
	{name: "reader", user: "reader", grants: slices.Concat([]matrixGrant{
		{"libs-local", "", api.ActionRead},
		{api.BuildInfoRepository, "", api.ActionRead},
	}, formatGrants("", api.ActionRead))},
	{name: "writer", user: "writer", grants: slices.Concat([]matrixGrant{
		{"libs-local", "work/", rwd},
		{api.BuildInfoRepository, "", api.ActionRead | api.ActionWrite},
	}, formatGrants("work/", rwd))},
	// charter reads, deploys and deletes Helm charts in helm-local but not
	// their .prov files, which its permission excludes (helmMatrixPart's
	// seed): a chart's delete, copy or move that takes its .prov along is
	// refused it (decision 0039).
	{
		name: "charter", user: "charter", grants: []matrixGrant{{"helm-local", "", rwd}},
		excludes: []string{".prov"},
	},
	// deployer reads and deploys under A's work/ but may not delete there:
	// the CI user whose jf rt u, run again, replaces files with their own
	// content (#400).
	{name: "deployer", user: "deployer", grants: []matrixGrant{
		{"libs-local", "work/", api.ActionRead | api.ActionWrite},
	}},
	// member holds A and every build through its group, and reads B through
	// a direct grant.
	{name: "member", user: "member", grants: slices.Concat([]matrixGrant{
		{
			"libs-local",
			"",
			rawd,
		},
		{"libs-b", "", api.ActionRead},
		{api.BuildInfoRepository, "", rwd},
	}, formatGrants("", rawd))},
	// Anonymous with anonymous access on holds nothing: since 7.84.3
	// neither seeded permission grants it, Any Remote included (#383).
	{name: "anon-on", user: kernel.AnonymousUser, anonymous: true, anonymousOn: true},
	{name: "anon-off", user: kernel.AnonymousUser, anonymous: true},
	// member's token scoped to A: what member holds in A, nothing in B.
	{
		name: "tok-repo", user: "member", token: true, scope: "artifact:libs-local:*",
		narrowed: true, grants: []matrixGrant{{"libs-local", "", rawd}},
	},
	// member's token scoped to its group, which drops member's direct grant
	// on B.
	{
		name: "tok-groups", user: "member", token: true, scope: "applied-permissions/groups:team",
		narrowed: true, grants: slices.Concat([]matrixGrant{
			{"libs-local", "", rawd}, {api.BuildInfoRepository, "", rwd},
		}, formatGrants("", rawd)),
	},
	// admin's token scoped to A: every action there, but no admin endpoint.
	{
		name: "tok-admin-repo", user: "admin", token: true, scope: "artifact:libs-local:*",
		narrowed: true, grants: []matrixGrant{{"libs-local", "", allContent}},
	},
	// A token an administrator minted for ghost, a name that is no stored
	// user, scoped to member's group: a transient user acting through team
	// alone, as tok-groups does (#406).
	{
		name: "tok-transient", user: "ghost", token: true, scope: "applied-permissions/groups:team",
		narrowed: true, identity: kernel.IdentityTransient, grants: slices.Concat([]matrixGrant{
			{"libs-local", "", rawd}, {api.BuildInfoRepository, "", rwd},
		}, formatGrants("", rawd)),
	},
	// applied-permissions/admin for a name that is no stored user: an
	// administrator all the same (#406).
	{
		name: "tok-admin-scope", user: "ghost-admin", token: true,
		scope: "applied-permissions/admin", identity: kernel.IdentityTransient, admin: true,
		grants: []matrixGrant{{"*", "", allContent}},
	},
	// member's token scoped to the storage summary alone, which 7.x lets
	// read it (getstoragesummaryinfo): no content and no other system area.
	{
		name: "tok-metrics", user: "member", token: true, scope: "system:metrics:r",
		narrowed: true, system: []string{"metrics"},
	},
	{
		name: "tok-storage", user: "member", token: true, scope: "system:info/storage:r",
		narrowed: true, system: []string{"info/storage"},
	},
	// member's tokens scoped to one action each on the identities area, which
	// admits a caller to SCIM (research 45 SR-02): each reaches the routes of
	// its own action and nothing else.
	{
		name: "tok-identities-r", user: "member", token: true, scope: "system:identities:r",
		narrowed: true, system: []string{"identities"},
	},
	{
		name: "tok-identities-w", user: "member", token: true, scope: "system:identities:w",
		narrowed: true, systemWrite: []string{"identities"},
	},
	{
		name: "tok-identities-d", user: "member", token: true, scope: "system:identities:d",
		narrowed: true, systemDelete: []string{"identities"},
	},
	// Issued an hour and a half ago for an hour (seedMatrixTokens).
	{name: "tok-expired", user: "admin", token: true, scope: "applied-permissions/user", bad: true},
	// Revoked once issued (seedMatrixTokens).
	{
		name: "tok-revoked", user: "member", token: true, scope: "applied-permissions/user",
		bad: true,
	},
	// member's registry token, granting nothing (seedMatrixTokens): every
	// route outside the registry answers it 401.
	{name: "tok-registry", user: "member", token: true, registry: true, narrowed: true},
	// The registry token of a transient user from an OIDC exchange, who is
	// not stored (#248): it answers exactly as tok-registry does.
	{
		name: "tok-registry-oidc", user: "ci-oidc", token: true, registry: true, narrowed: true,
		identity: kernel.IdentityTransient,
	},
	// A transient user from an OIDC exchange whose mapping names it and
	// member's group: it acts through team, as tok-transient does, but its
	// scope keeps its identity (#456).
	{
		name: "tok-transient-user", user: "ci-user", token: true,
		scope:    "applied-permissions/groups:team applied-permissions/user",
		identity: kernel.IdentityTransient, grants: slices.Concat([]matrixGrant{
			{"libs-local", "", rawd}, {api.BuildInfoRepository, "", rwd},
		}, formatGrants("", rawd)),
	},
}

// holds reports whether p holds every action in want at path in repo.
func (p matrixPrincipal) holds(repoKey, path string, want api.Actions) bool {
	if slices.ContainsFunc(p.excludes, func(s string) bool { return strings.HasSuffix(path, s) }) {
		return false
	}
	var have api.Actions
	for _, g := range p.grants {
		if (g.repo == "*" || g.repo == repoKey) && strings.HasPrefix(path, g.under) {
			have |= g.actions
		}
	}
	return have.Has(want)
}

// sees reports whether p sees repoKey in listings and reads its
// configuration: it may read somewhere in it.
func (p matrixPrincipal) sees(repoKey string) bool {
	return slices.ContainsFunc(p.grants, func(g matrixGrant) bool {
		return (g.repo == "*" || g.repo == repoKey) && g.actions.Has(api.ActionRead)
	})
}

// A rule answers whether p may make a row's request: 0 when it may, or the
// status of the refusal.
type rule func(p matrixPrincipal) int

// refuse is a refusal: anonymous is told to authenticate, anyone else that
// it may not.
func refuse(p matrixPrincipal) int {
	if p.anonymous {
		return http.StatusUnauthorized
	}
	return http.StatusForbidden
}

// noCredentials: anyone, credentials or not, as the public routes list
// (accesshttp.PublicRoutes and configurationhttp.PublicRoutes).
func noCredentials(matrixPrincipal) int { return 0 }

// anyone: any caller, anonymous only while anonymous access is on; what it
// sees may be filtered.
func anyone(p matrixPrincipal) int {
	if p.anonymous && !p.anonymousOn {
		return http.StatusUnauthorized
	}
	return 0
}

// signedIn: any caller but anonymous, acting on itself or on what it may
// see.
func signedIn(p matrixPrincipal) int {
	if p.anonymous {
		return http.StatusUnauthorized
	}
	return 0
}

// aqlCaller: a signed-in caller. Anonymous is told to authenticate while
// anonymous access is off and refused while it is on, as Artifactory refuses
// anonymous AQL (research 22 §1.3).
func aqlCaller(p matrixPrincipal) int {
	if p.anonymous && p.anonymousOn {
		return http.StatusForbidden
	}
	return signedIn(p)
}

// wholeIdentity: a signed-in caller with its whole identity, a password or an
// identity-scoped token, for requests that mint a credential.
func wholeIdentity(p matrixPrincipal) int {
	if p.narrowed {
		return http.StatusForbidden
	}
	return signedIn(p)
}

// accessMinter: wholeIdentity through a token. A password creates no token
// through the Access token API while token.allow_basic_auth is off, its
// default, which the fixture keeps (#385); the legacy route takes one.
func accessMinter(p matrixPrincipal) int {
	if !p.token && !p.anonymous {
		return http.StatusUnauthorized
	}
	return wholeIdentity(p)
}

// ownRecord is r for a request on the caller's own user record, which a
// transient user does not have: nothing is stored for it, so the request
// finds no user (404).
func ownRecord(r rule) rule {
	return func(p matrixPrincipal) int {
		if s := r(p); s != 0 || p.identity != kernel.IdentityTransient {
			return s
		}
		return http.StatusNotFound
	}
}

// namesSelf is r for a request whose body grants the caller as a user, which
// a transient user is not: no such user is stored, so the request names an
// unknown user (400).
func namesSelf(r rule) rule {
	return func(p matrixPrincipal) int {
		if s := r(p); s != 0 || p.identity != kernel.IdentityTransient {
			return s
		}
		return http.StatusBadRequest
	}
}

// passwordLogin: a caller signed in with a password; the encrypted password
// stands for one, which a token does not prove (400).
func passwordLogin(p matrixPrincipal) int {
	if p.token {
		return http.StatusBadRequest
	}
	return signedIn(p)
}

func administrators(p matrixPrincipal) int {
	if p.admin {
		return 0
	}
	return refuse(p)
}

// systemReaders: an administrator, or a token whose scope lets it read the
// system area.
func systemReaders(area string) rule { return systemHolders(area, kernel.ScopeRead) }

// systemHolders: an administrator, or a token whose scope covers want on the
// system area. want is one action, as each route asks for one.
func systemHolders(area string, want kernel.ScopeActions) rule {
	return func(p matrixPrincipal) int {
		areas := p.system
		switch want {
		case kernel.ScopeWrite:
			areas = p.systemWrite
		case kernel.ScopeDelete:
			areas = p.systemDelete
		}
		if p.admin || slices.Contains(areas, area) {
			return 0
		}
		return refuse(p)
	}
}

// readsConfiguration: a caller that sees the repository, or a holder of the
// Manage Resources role, which JFrog 7.184.0 gives this read alone
// (decision 0006).
func readsConfiguration(repoKey string) rule {
	return func(p matrixPrincipal) int {
		if p.resources {
			return 0
		}
		return sees(repoKey)(p)
	}
}

// namedRefusal is r for the storage API's item info and statistics, which
// refuse an anonymous caller as they refuse a user while anonymous access is
// on: 403 naming the path and the caller (#1600).
func namedRefusal(r rule) rule {
	return func(p matrixPrincipal) int {
		if s := r(p); s != http.StatusUnauthorized || !p.anonymousOn {
			return s
		}
		return http.StatusForbidden
	}
}

// propertiesRefusal is r for the storage API's properties view, which
// answers a caller it refuses 404 "No properties could be found.", anonymous
// too while anonymous access is on (#1600).
func propertiesRefusal(r rule) rule {
	return func(p matrixPrincipal) int {
		if s := r(
			p,
		); s != http.StatusForbidden &&
			(s != http.StatusUnauthorized || !p.anonymousOn) {
			return s
		}
		return http.StatusNotFound
	}
}

// listRefusal is r for the storage API's file list, which refuses an
// anonymous caller with 403 before anything else while anonymous access is
// on (#1573).
func listRefusal(r rule) rule {
	return func(p matrixPrincipal) int {
		if p.anonymous && p.anonymousOn {
			return http.StatusForbidden
		}
		return r(p)
	}
}

// holds: a caller holding every action in want at path in repoKey.
func holds(repoKey, path string, want api.Actions) rule {
	return func(p matrixPrincipal) int {
		if p.holds(repoKey, path, want) {
			return 0
		}
		return refuse(p)
	}
}

// holdsEither: a caller holding a or b at path in repoKey.
func holdsEither(repoKey, path string, a, b api.Actions) rule {
	return func(p matrixPrincipal) int {
		if p.holds(repoKey, path, a) || p.holds(repoKey, path, b) {
			return 0
		}
		return refuse(p)
	}
}

// sees: a caller that may read repoKey's configuration.
func sees(repoKey string) rule {
	return func(p matrixPrincipal) int {
		if p.sees(repoKey) {
			return 0
		}
		return refuse(p)
	}
}

// restoring: a caller that may restore an item trashed from work/ in from
// into the same path in to: read, deploy or manage, and delete where it was,
// and delete where it lands (TrashServiceImpl.restoreBulk's flat move).
func restoring(from, to string) rule {
	return allOf(
		holdsEither(from, "work/", api.ActionWrite, api.ActionManage),
		holds(from, "work/", api.ActionRead|api.ActionDelete),
		holds(to, "work/", api.ActionDelete),
	)
}

// trashRule is r with Artifactory's trash refusal: 400, not 403, for a
// signed-in caller.
func trashRule(r rule) rule {
	return func(p matrixPrincipal) int {
		s := r(p)
		if s == http.StatusForbidden {
			return http.StatusBadRequest
		}
		return s
	}
}

// reusing: a checksum deploy, which needs deploy, and then reuses the
// content only for a caller that read allows to read a file holding it;
// any other caller gets the 404 of content the server lacks (#379).
func reusing(deploy, read rule) rule {
	return func(p matrixPrincipal) int {
		if s := deploy(p); s != 0 {
			return s
		}
		if read(p) != 0 {
			return http.StatusNotFound
		}
		return 0
	}
}

// uploadToken: the multipart calls after create carry an upload token or a
// part signature, which no principal has.
func uploadToken(matrixPrincipal) int { return http.StatusUnauthorized }

// imageOperation reports whether a registry path is an operation a
// registry token must grant: one on an image, or a catalog, which needs
// registry:catalog:*.
func imageOperation(path string) bool {
	return slices.ContainsFunc(
		[]string{"/blobs/", "/manifests/", "/tags/list", "/referrers/", "/_catalog"},
		func(op string) bool { return strings.Contains(path, op) },
	)
}

// matrixRow is one request each principal makes. {p} in its path or body is
// the principal's name, so state-changing rows touch only what the fixture
// seeded for that principal, such as its victim user v-{p}; {u} is the
// principal's user, and {token} an access token of v-{p}.
type matrixRow struct {
	route      string
	path, body string
	who        rule
	// ok is the answer to a principal the rule allows.
	ok int
	// fresh runs each principal against a new fixture, for a request that
	// changes what every principal's later requests see.
	fresh bool
	// seed adds what the row acts on for one principal.
	seed seeder
	// open: credentials that fail count as none, as on npm's login and
	// logout (decision 0034), rather than answering 401.
	open bool
}

// A seeder adds what a row acts on for the principal named p.
type seeder func(t *testing.T, f *matrixFixture, p string)

func row(route, path, body string, who rule, ok int) matrixRow {
	return matrixRow{route: route, path: path, body: body, who: who, ok: ok}
}

// at is a row whose path is its route's, for a route without parameters.
func at(route, body string, who rule, ok int) matrixRow {
	_, path, _ := strings.Cut(route, " ")
	return row(route, path, body, who, ok)
}

func (r matrixRow) alone() matrixRow { r.fresh = true; return r }

func (r matrixRow) seeding(seed seeder) matrixRow { r.seed = seed; return r }

// deployed seeds a file at path in libs-local, {p} the principal's name.
func deployed(path string) seeder {
	return func(t *testing.T, f *matrixFixture, p string) {
		t.Helper()
		f.deploy(t, "libs-local", strings.ReplaceAll(path, "{p}", p), []byte(p))
	}
}

// holding seeds a file at path in libs-local, {p} the principal's name,
// that holds content.
func holding(path, content string) seeder {
	return func(t *testing.T, f *matrixFixture, p string) {
		t.Helper()
		f.deploy(t, "libs-local", strings.ReplaceAll(path, "{p}", p), []byte(content))
	}
}

// onlyInB seeds content no repository but libs-b holds.
func onlyInB(t *testing.T, f *matrixFixture, _ string) {
	t.Helper()
	f.deploy(t, "libs-b", "b/only.txt", []byte("only in b"))
}

// trashed seeds a file at path in the trash can, deleted from repoKey.
func trashed(repoKey, path string) seeder {
	return func(t *testing.T, f *matrixFixture, p string) {
		t.Helper()
		path := strings.ReplaceAll(path, "{p}", p)
		c := f.deploy(t, repoKey, path, []byte(p))
		if _, err := f.items.Delete(
			context.Background(),
			item.Target{Repo: c, Path: path},
			"admin",
		); err != nil {
			t.Fatal(err)
		}
	}
}

// published seeds run 1 of the build name, {p} the principal's name.
func published(name string) seeder {
	return func(t *testing.T, f *matrixFixture, p string) {
		t.Helper()
		seedBuild(t, f.db, f.items.Blobs, strings.ReplaceAll(name, "{p}", p))
	}
}

// want is the status p must get. A registry token granting nothing is
// good for the registry alone, and an image operation there that would
// have answered it, or refused its user, tells it to fetch a token that
// grants the operation; one that answers everybody the same, as a blob
// delete's 405, still does.
func (r matrixRow) want(p matrixPrincipal) int {
	path, _, _ := strings.Cut(r.path, "?")
	if !r.open && (p.bad || p.registry && !dockerhttp.IsRegistryPath(path)) {
		return http.StatusUnauthorized
	}
	s := r.who(p)
	if p.registry && imageOperation(path) && (s != 0 || r.ok < 300) {
		return http.StatusUnauthorized
	}
	if s != 0 {
		return s
	}
	return r.ok
}

func matrixTable() []matrixRow {
	return slices.Concat(
		systemMatrix(),
		repositoryMatrix(),
		contentMatrix(),
		storageMatrix(),
		trashMatrix(),
		keypairMatrix(),
		repositoryKeyPairMatrix(),
		trustedKeyMatrix(),
		roleMatrix(),
		projectMatrix(),
		webhookMatrix(),
		replicationMatrix(),
		federatedMatrix(),
		federationMonitorMatrix(),
		cleanupPolicyMatrix(),
		archivePolicyMatrix(),
		archiveNamespaceMatrix(),
		archiveSearchMatrix(),
		archivePreviewMatrix(),
		archiveRestoreMatrix(),
		legacyArchiveRunMatrix(),
		smartArchiveRunMatrix(),
		projectRepositoryMatrix(),
		permissionMatrix(),
		tokenMatrix(),
		securityMatrix(),
		accessIdentityMatrix(),
		oidcMatrix(),
		ldapMatrix(),
		crowdMatrix(),
		scimMatrix(),
		ldapGroupMatrix(),
		samlMatrix(),
		httpSSOMatrix(),
		buildMatrix(),
		searchMatrix(),
		webServerMatrixRows(),
		debianSnapshotMatrixRows(),
		vcsMatrixRows(),
		distributionMatrixRows(),
		distributionSecurityMatrixRows(),
		distributeMatrixRows(),
		maintenanceMatrixRows(),
		releaseBundleMatrixRows(),
		releaseBundleSignMatrixRows(),
		releaseBundleViewMatrixRows(),
		releaseBundleExportMatrixRows(),
		lifecycleMatrixRows(),
		lifecycleReadMatrixRows(),
		lifecycleDraftMatrixRows(),
		lifecycleDeleteMatrixRows(),
		lifecyclePromotionMatrixRows(),
		bundleRetentionMatrixRows(),
		bundleSigningKeyMatrixRows(),
		partMatrixRows(),
	)
}

func debianSnapshotMatrixRows() []matrixRow {
	return []matrixRow{row(
		"POST /artifactory/api/deb/{repoKey}/snapshot",
		"/artifactory/api/deb/missing/snapshot",
		`{"tag":"first","targetRepo":"target","distribution":"stable"}`,
		anyone, http.StatusNotFound,
	)}
}

// buildMatrix covers the Builds API (#165, #166). Builds are the build resource
// on artifactory-build-info: reader reads them, writer also deploys, and
// member's group team holds read, deploy and delete. A token scoped to
// artifacts alone reaches no build.
func buildMatrix() []matrixRow {
	const (
		b    = "/artifactory/api/build"
		arts = "GET /artifactory/api/builds/buildArtifacts/{buildName}/{buildNumber}/{buildRepo}"
		bi   = api.BuildInfoRepository
	)
	read, write, del := api.ActionRead, api.ActionWrite, api.ActionDelete
	mine := published("b-{p}")
	return []matrixRow{
		at("GET "+b, "", anyone, 200),
		at("PUT "+b, buildDoc("new-{p}", "1", testStarted), holds(bi, "", write), 204),
		row("GET "+b+"/{buildName}", b+"/b-{p}", "", holds(bi, "", read), 200).seeding(mine),
		row(
			"GET "+b+"/{buildName}/{buildNumber}", b+"/b-{p}/1", "", holds(bi, "", read), 200,
		).seeding(mine),
		row(
			"POST "+b+"/append/{buildName}/{buildNumber}", b+"/append/b-{p}/1", `[{"id":"m"}]`,
			holds(bi, "", write|del), 204,
		).seeding(mine),
		row(
			"POST "+b+"/rename/{buildName}", b+"/rename/b-{p}?to=renamed-{p}", "",
			holds(bi, "", write|del), 200,
		).seeding(mine),
		row(
			"DELETE "+b+"/{buildName}", b+"/b-{p}?buildNumbers=1", "", holds(bi, "", del), 200,
		).seeding(mine),
		at(
			"POST "+b+"/delete",
			`{"buildName":"b-{p}","buildNumbers":["1"]}`,
			holds(bi, "", del),
			200,
		).seeding(mine),
		row(
			arts,
			"/artifactory/api/builds/buildArtifacts/b-{p}/1/"+bi,
			"",
			holds(bi, "", read),
			200,
		).seeding(mine),
		row(
			"POST "+b+"/promote/{buildName}/{buildNumber}", b+"/promote/b-{p}/1",
			`{"status":"released"}`, holds(bi, "", write), 200,
		).seeding(mine),
		row(
			"POST "+b+"/retention/{buildName}", b+"/retention/b-{p}?async=false", `{"count":"1"}`,
			holds(bi, "", del), 204,
		).seeding(mine),
		// Any signed-in caller may include a related domain's fields; the
		// nested runs are the ones it may read (#410).
		row(
			"POST /artifactory/api/search/aql",
			"/artifactory/api/search/aql",
			`items.find({"repo":"libs-local"}).include("repo","path","name","artifact.module.build.name")`,
			aqlCaller,
			200,
		).seeding(mine),
		// The builds domain answers the same callers, with the runs each may
		// read (#2878).
		row(
			"POST /artifactory/api/search/aql",
			"/artifactory/api/search/aql",
			`builds.find().include("name","number","repo")`,
			aqlCaller,
			200,
		).seeding(mine),
		// So may the properties and statistics of related rows (#494).
		row(
			"POST /artifactory/api/search/aql",
			"/artifactory/api/search/aql",
			`items.find({"repo":"libs-local"}).include("repo","path","name",`+
				`"artifact.module.build.property.*","artifact.item.stat")`,
			aqlCaller,
			200,
		).seeding(mine),
	}
}

// oidcMatrix covers the OIDC integration (#83): providers and mappings are
// administrators' alone; the exchange answers anyone, and a request without
// a subject token is a bad request whoever makes it. The fixture seeded each
// principal's provider pv-{p} with its mapping m-{p}.
func oidcMatrix() []matrixRow {
	const (
		cfg  = "/access/api/v1/oidc"
		maps = cfg + "/{provider_name}/identity_mappings"
		one  = maps + "/{mapping_name}"
		mine = cfg + "/pv-{p}/identity_mappings"
		spec = `"token_spec":{"username":"ci","scope":"applied-permissions/user"}`
	)
	return []matrixRow{
		at("GET "+cfg, "", administrators, 200),
		at("POST "+cfg, `{"name":"np-{p}","issuer_url":"https://ci.example"}`, administrators, 200),
		row("GET "+cfg+"/{name}", cfg+"/pv-{p}", "", administrators, 200),
		row(
			"PUT "+cfg+"/{name}",
			cfg+"/pv-{p}",
			`{"name":"pv-{p}","issuer_url":"https://ci2.example"}`,
			administrators,
			200,
		),
		row("DELETE "+cfg+"/{name}", cfg+"/pv-{p}", "", administrators, 204),
		row("GET "+maps, mine, "", administrators, 200),
		row("POST "+maps, mine, `{"name":"nm-{p}",`+spec+`}`, administrators, 200),
		// A user with every dynamic mapping beside it (IDZ-60, IDZ-63).
		row("POST "+maps, mine, `{"name":"nd-{p}","token_spec":{"username":"ci",`+
			`"groups_pattern":"{{g}}","resource_scope_pattern":"{{r}}"}}`, administrators, 200),
		row("GET "+one, mine+"/m-{p}", "", administrators, 200),
		row("PUT "+one, mine+"/m-{p}", `{"name":"m-{p}",`+spec+`}`, administrators, 200),
		row("DELETE "+one, mine+"/m-{p}", "", administrators, 204),
		at("POST "+cfg+"/token", `{}`, noCredentials, 400),
	}
}

// ldapMatrix covers the LDAP connections (#1832) and their connection test
// (#1833), administrators' alone. The
// fixture seeded each principal's connection lc-{p}.
func ldapMatrix() []matrixRow {
	const (
		cfg  = "/access/api/v1/ldap/settings"
		conn = `"ldap_url":"ldap://ldap.example.com","user_dn_pattern":"uid={0}"}`
	)
	return []matrixRow{
		at("GET "+cfg, "", administrators, 200),
		at("POST "+cfg+"/reorder", `[]`, administrators, 400),
		at("POST "+cfg, `{"key":"ln-{p}",`+conn, administrators, 201),
		at("PUT "+cfg, `{"key":"lc-{p}",`+conn, administrators, 200),
		row("GET "+cfg+"/{key}", cfg+"/lc-{p}", "", administrators, 200),
		row("DELETE "+cfg+"/{key}", cfg+"/lc-{p}", "", administrators, 204),
		// Nothing listens on port 1: an administrator's test reaches the
		// directory and reports the connect failure.
		at("POST "+cfg+"/test", `{"key":"lt-{p}","ldap_url":"ldap://127.0.0.1:1","user_dn_pattern":"uid={0}"}`,
			administrators, 400),
	}
}

// scimMatrix covers the SCIM operations that are served (research 45 SR-02):
// each admits an administrator or a token whose scope covers its action on
// the identities area. The discovery reads need system:identities:r, as 7.x
// documents (P22 ruling R16).
func scimMatrix() []matrixRow {
	const (
		scim   = "/access/api/v1/scim/v2"
		users  = scim + "/Users"
		one    = users + "/sv-{p}"
		groups = scim + "/Groups"
		group  = groups + "/sg-{p}"
	)
	readers := systemReaders("identities")
	writers := systemHolders("identities", kernel.ScopeWrite)
	deleters := systemHolders("identities", kernel.ScopeDelete)
	return []matrixRow{
		at("GET "+scim+"/ServiceProviderConfig", "", readers, 200),
		at("GET "+scim+"/ResourceTypes", "", readers, 200),
		at("GET "+scim+"/Schemas", "", readers, 200),
		row("GET "+scim+"/Schemas/{schemaId}", scim+"/Schemas/urn:ietf:params:scim:schemas:core:2.0:User", "", readers, 200),
		// The user operations (SCIM-04). Each principal acts on its own user,
		// so no row changes what another principal's request sees.
		at("GET "+users, "", readers, 200),
		at("POST "+users, `{"userName":"sn-{p}","emails":[{"value":"sn@example.com"}]}`, writers, 201),
		row("GET "+users+"/{username}", one, "", readers, 200).seeding(scimUser),
		row("PUT "+users+"/{username}", one, `{"userName":"sv-{p}","active":true}`, writers, 200).seeding(scimUser),
		row(
			"PATCH "+users+"/{username}", one,
			`{"Operations":[{"op":"replace","path":"active","value":false}]}`, writers, 200,
		).seeding(scimUser),
		row("DELETE "+users+"/{username}", one, "", deleters, 204).seeding(scimUser),
		// The group operations (SCIM-05), each principal on its own group.
		at("GET "+groups, "", readers, 200),
		at("POST "+groups, `{"displayName":"sm-{p}"}`, writers, 201),
		row("GET "+groups+"/{groupName}", group, "", readers, 200).seeding(scimGroup),
		row("PUT "+groups+"/{groupName}", group, `{"displayName":"sg-{p}","members":[]}`, writers, 200).seeding(scimGroup),
		row(
			"PATCH "+groups+"/{groupName}", group,
			`{"Operations":[{"op":"replace","path":"description","value":"changed"}]}`, writers, 204,
		).seeding(scimGroup),
		row("DELETE "+groups+"/{groupName}", group, "", deleters, 204).seeding(scimGroup),
	}
}

// crowdMatrix covers the Crowd settings (CRWD-01), administrators' alone. The
// PUT replaces a singleton, so it runs alone.
func crowdMatrix() []matrixRow {
	const crowd = "/access/api/v1/crowd"
	return []matrixRow{
		at("GET "+crowd, "", administrators, 200),
		at("PUT "+crowd, `{"server_url":"https://crowd.example.com/crowd","application_name":"aw"}`, administrators, 200).alone(),
	}
}

// samlMatrix covers the SAML settings (#2624), administrators' alone. The
// fixture seeded each principal's setting sc-{p}. The general switch is one
// instance-wide value, so its write runs alone.
func samlMatrix() []matrixRow {
	const cfg = "/access/api/v1/saml"
	body := `,"login_url":"https://idp.example/sso","logout_url":"https://idp.example/slo",` +
		`"service_provider_name":"sp","certificate":` + samlCertificateJSON + `}`
	return []matrixRow{
		at("GET "+cfg, "", administrators, 200),
		at("POST "+cfg, `{"name":"sn-{p}"`+body, administrators, 201),
		at("GET "+cfg+"/general_settings", "", administrators, 200),
		at("PUT "+cfg+"/general_settings", `{"enable":true}`, administrators, 204).alone(),
		row("GET "+cfg+"/{name}", cfg+"/sc-{p}", "", administrators, 200),
		row("PUT "+cfg+"/{name}", cfg+"/sc-{p}", `{"name":"sc-{p}"`+body, administrators, 200),
		row("DELETE "+cfg+"/{name}", cfg+"/sc-{p}", "", administrators, 204),
	}
}

// ldapGroupMatrix covers the LDAP group settings (#1834), administrators'
// alone. The fixture seeded each principal's group setting lg-{p}, which
// reads through lx-{p}, a connection to a closed port.
func ldapGroupMatrix() []matrixRow {
	const groups = "/access/api/v1/ldap/groups"
	return []matrixRow{
		at("GET "+groups, "", administrators, 200),
		at("POST "+groups, `{"name":"gn-{p}","enabled_ldap":"lx-{p}"}`, administrators, 201),
		at("PUT "+groups, `{"name":"lg-{p}","enabled_ldap":"lx-{p}","sub_tree":true}`, administrators, 200),
		row("GET "+groups+"/{name}", groups+"/lg-{p}", "", administrators, 200),
		row("DELETE "+groups+"/{name}", groups+"/lg-{p}", "", administrators, 204),
		at("GET "+groups+"/strategy", "", administrators, 200),
		// A search through no connection is refused before any directory.
		at("POST "+groups+"/search", `{"name":"s-{p}","enabled_ldap":"none"}`, administrators, 400),
		at("POST "+groups+"/import", `{"import_groups":[{"group_name":"ig-{p}","group_dn":"cn=ig-{p},ou=groups"}]}`,
			administrators, 204),
		// The refresh reaches the directory, which nothing answers.
		row("POST "+groups+"/{name}/refresh", groups+"/lg-{p}/refresh", "", administrators, 400),
	}
}

// httpSSOMatrix covers the HTTP SSO settings (HSSO-01), administrators' alone.
// Both operations act on one singleton, so the write runs alone.
func httpSSOMatrix() []matrixRow {
	const path = "/access/api/v1/httpsso"
	return []matrixRow{
		at("GET "+path, "", administrators, 200),
		at("PUT "+path, `{"http_sso_proxied":false}`, administrators, 200).alone(),
	}
}

func systemMatrix() []matrixRow {
	return []matrixRow{
		at("GET /artifactory/api/system/configuration", "", administrators, 200),
		at("GET /artifactory/api/system/ping", "", noCredentials, 200),
		at("GET /artifactory/api/system/version", "", anyone, 200),
		at("GET /artifactory/api/system/license", "", administrators, 200),
		at("GET /artifactory/api/system/service_id", "", noCredentials, 200),
		at("POST /artifactory/api/system/debug/loggers", `{"classes":{"artifactweave.http":"debug"},"timer":60}`, administrators, 200).alone(),
		at("DELETE /artifactory/api/system/debug/loggers", "", administrators, 200),
		row("GET /artifactory/api/system/debug/loggers/{className}", "/artifactory/api/system/debug/loggers/artifactweave.http", "", administrators, 200),
		at("GET /artifactory/api/v1/system/readiness", "", noCredentials, 200),
		at("GET /artifactory/api/v1/system/liveness", "", noCredentials, 200),
		at("GET /access/api/v1/system/ping", "", noCredentials, 200),
		at("GET /access/api/v1/system/readiness", "", noCredentials, 200),
		at("GET /access/api/v1/system/liveness", "", noCredentials, 200),
		at("GET /router/api/v1/system/health", "", noCredentials, 200),
		at("GET /router/api/v1/system/readiness", "", noCredentials, 200),
		at("GET /router/api/v1/system/liveness", "", noCredentials, 200),
		at("GET /access/api/v1/system/version", "", noCredentials, 200),
		at(
			"PATCH /artifactory/api/system/configuration",
			"localRepositories:\n  patch-{p}:\n    type: generic\n", administrators, 200,
		),
		at("GET /artifactory/api/v1/uploads/config", "", anyone, 200),
		at("POST /artifactory/api/system/usage", `{"features":[]}`, noCredentials, 200),
		at("POST /jfconnect/api/v1/backoffice/metrics/log", `{"metrics":[]}`, noCredentials, 200),
	}
}

func repositoryMatrix() []matrixRow {
	const (
		r  = "/artifactory/api/repositories"
		v2 = "/artifactory/api/v2/repositories"
	)
	return []matrixRow{
		at("GET "+r, "", anyone, 200),
		at("GET "+r+"/configurations", "", administrators, 200),
		row("GET "+r+"/existence", r+"/existence?type=local", "", administrators, 200),
		// Anonymous too while anonymous access is on: 7.161.26's
		// RestAuthenticationFilter gives it ROLE_USER (#1509).
		row(
			"GET "+r+"/{remoteRepoName}/configuration", r+"/remote-shared/configuration", "",
			anyone, 200,
		),
		row("GET "+r+"/{repoKey}", r+"/libs-local", "", readsConfiguration("libs-local"), 200),
		row("GET "+r+"/{repoKey}", r+"/libs-b", "", readsConfiguration("libs-b"), 200),
		// Covered by the seeded Any Remote alone, which grants no one.
		row("GET "+r+"/{repoKey}", r+"/remote-private", "", readsConfiguration("remote-private"), 200),
		row("PUT "+r+"/{repoKey}", r+"/new-{p}", `{"rclass":"local"}`, administrators, 200),
		// A virtual repository without members (#394).
		row("PUT "+r+"/{repoKey}", r+"/nv-{p}", `{"rclass":"virtual"}`, administrators, 200),
		row("POST "+r+"/{repoKey}", r+"/libs-local", `{"description":"{p}"}`, administrators, 200),
		// The seeded build-info repository takes updates (#472).
		row(
			"POST "+r+"/{repoKey}", r+"/artifactory-build-info", `{"description":"{p}"}`,
			administrators, 200,
		),
		row("DELETE "+r+"/{repoKey}", r+"/r-{p}", "", administrators, 200),
		row("GET "+v2+"/{repoKey}", v2+"/libs-local", "", readsConfiguration("libs-local"), 200),
		row("GET "+v2+"/batch", v2+"/batch?names=libs-local,libs-b", "", anyone, 200),
		at("PUT "+v2+"/batch", `[{"key":"nb-{p}","rclass":"local"}]`, administrators, 201),
		at("POST "+v2+"/batch", `[{"key":"libs-local","description":"{p}"}]`, administrators, 200),
		at("DELETE "+v2+"/batch", `["r-{p}"]`, administrators, 200),
	}
}

// contentMatrix covers items, copy and move, archives, AQL and multipart.
// writer's grant covers work/ only, so the fixture/ and libs-b rows show the
// path pattern and the repository boundary.
func contentMatrix() []matrixRow {
	const (
		put    = "PUT /artifactory/{repoKey}/{filePath}"
		get    = "GET /artifactory/{repoKey}/{filePath}"
		lib    = "/artifactory/libs-local/"
		cp     = "POST /artifactory/api/copy/{srcRepoKey}/{srcFilePath}"
		mv     = "POST /artifactory/api/move/{srcRepoKey}/{srcFilePath}"
		aql    = "POST /artifactory/api/search/aql"
		create = "POST " + uploadsCreate
	)
	read, write, del := api.ActionRead, api.ActionWrite, api.ActionDelete
	return []matrixRow{
		row(put, lib+"work/new-{p}.txt", "a", holds("libs-local", "work/", write), 201),
		row(put, lib+"other/new-{p}.txt", "a", holds("libs-local", "other/", write), 201),
		row(put, "/artifactory/libs-b/new-{p}.txt", "a", holds("libs-b", "", write), 201),
		// Checksum deploys into libs-local: of content libs-local's
		// work/get.txt holds, which every caller that may deploy there may
		// read; and of content only libs-b holds. Each caller gets a fixture
		// of its own for the second, or one caller's copy in libs-local would
		// make the content readable to the next.
		row(checksumDeployRoute, lib+"work/cs-{p}.bin", "checksum:"+sha1Hex("matrix"),
			holds("libs-local", "work/", write), 201),
		row(checksumDeployRoute, lib+"work/cs-{p}.bin", "checksum:"+sha1Hex("only in b"),
			reusing(holds("libs-local", "work/", write), holds("libs-b", "b/", read)), 201,
		).alone().seeding(onlyInB),
		// Replacing a file needs delete too, except with the file's own
		// content (#400). deployed gives a file the content {p}; the checksum
		// deploys reuse work/get.txt's "matrix", which every caller that may
		// deploy under work/ may read.
		row(put, lib+"work/same-{p}.txt", "declared:{p}", holds("libs-local", "work/", write), 201).
			seeding(deployed("work/same-{p}.txt")),
		row(
			put, lib+"work/diff-{p}.txt", "declared:changed",
			holds("libs-local", "work/", write|del), 201,
		).seeding(deployed("work/diff-{p}.txt")),
		row(
			checksumDeployRoute, lib+"work/same-cs-{p}.bin", "checksum:"+sha1Hex("matrix"),
			holds("libs-local", "work/", write), 201,
		).seeding(holding("work/same-cs-{p}.bin", "matrix")),
		row(
			checksumDeployRoute, lib+"work/diff-cs-{p}.bin", "checksum:"+sha1Hex("matrix"),
			holds("libs-local", "work/", write|del), 201,
		).seeding(deployed("work/diff-cs-{p}.bin")),
		row(get, lib+"work/get.txt", "", holds("libs-local", "work/", read), 200),
		// Sidecars: work/get.txt was deployed with no checksum, so under
		// client-checksums a reader finds only the SHA-256 the deploy
		// recorded as the client's (#399).
		row(get, lib+"work/get.txt.sha256", "", holds("libs-local", "work/", read), 200),
		row(get, lib+"work/get.txt.sha1", "", holds("libs-local", "work/", read), 404),
		row(get, lib+"fixture/get.txt", "", holds("libs-local", "fixture/", read), 200),
		row(get, "/artifactory/libs-b/b/get.txt", "", holds("libs-b", "b/", read), 200),
		// A trace answers 200 to every caller that authenticates; a caller
		// that may not read the file finds the refusal inside it.
		row(get, lib+"work/get.txt?trace", "", anyone, 200),
		row(
			"HEAD /artifactory/{repoKey}/{filePath}", lib+"work/get.txt", "",
			holds("libs-local", "work/", read), 200,
		),
		row(
			"DELETE /artifactory/{repoKey}/{filePath}", lib+"work/del-{p}.txt", "",
			holds("libs-local", "work/", del), 204,
		).seeding(deployed("work/del-{p}.txt")),
		row(
			cp, "/artifactory/api/copy/libs-local/work/get.txt?to=/libs-local/work/copy-{p}.txt",
			"", holds("libs-local", "work/", read|write), 200,
		),
		row(
			mv,
			"/artifactory/api/move/libs-local/work/move-{p}.txt?to=/libs-local/work/moved-{p}.txt",
			"", holds("libs-local", "work/", read|del|write), 200,
		).seeding(deployed("work/move-{p}.txt")),
		// A missing source is a 400 for a caller with the rights (#400).
		row(
			cp, "/artifactory/api/copy/libs-local/work/absent?to=/libs-local/work/copy-{p}.txt",
			"", holds("libs-local", "work/", read|write), 400,
		),
		row(
			"GET /artifactory/api/archive/download/{repoKey}/{path}",
			"/artifactory/api/archive/download/libs-local/work?archiveType=zip", "",
			holds("libs-local", "work/", read), 200,
		),
		row(
			"GET /artifactory/{repoKey}/{archivePath}!/{entryPath}",
			lib+"work/archive.zip!/inner.txt", "", holds("libs-local", "work/", read), 200,
		),
		row(
			aql, "/artifactory/api/search/aql",
			`items.find({"repo":"libs-local"}).include("repo","path","name")`, aqlCaller, 200,
		),
		// jf rt s --offset's shape: .offset() beside "property".
		row(
			aql, "/artifactory/api/search/aql",
			`items.find({"repo":"libs-local"}).include("repo","path","name","property").offset(1)`,
			aqlCaller, 200,
		),
		row(
			create, uploadsCreate+"?repoKey=libs-local&repoPath=work/big-{p}.bin&partSizeMB=1", "",
			holds("libs-local", "work/", write), 200,
		),
		row("POST "+uploadsURLPart, uploadsURLPart+"?partNumber=1", "", uploadToken, 0),
		row(
			"PUT "+uploadsPart, uploadsPart+"?upload=x&partNumber=1&signature=y", "part",
			uploadToken, 0,
		),
		row("POST "+uploadsComplete, uploadsComplete+"?sha1=abc", "", uploadToken, 0),
		at("POST "+uploadsStatus, "", uploadToken, 0),
		at("POST "+uploadsAbort, "", uploadToken, 0),
	}
}

func storageMatrix() []matrixRow {
	const (
		get  = "GET /artifactory/api/storage/{repoKey}/{itemPath}"
		file = "/artifactory/api/storage/libs-local/work/get.txt"
		meta = "/artifactory/api/metadata/libs-local/work/get.txt"
		root = "/artifactory/api/storage/libs-local"

		rootMeta = "/artifactory/api/metadata/libs-local"
	)
	read, annotate := api.ActionRead, api.ActionAnnotate
	return []matrixRow{
		row(get, file, "", namedRefusal(holds("libs-local", "work/", read)), 200),
		row(get, file+"?lastModified", "", holds("libs-local", "work/", read), 200),
		// The effective permissions view needs Manage on the path, with Read.
		row(get, file+"?permissions", "", holds("libs-local", "work/", read|api.ActionManage), 200),
		row(
			"PUT /artifactory/api/storage/{repoKey}/{itemPath}", file+"?properties=k={p}", "",
			holds("libs-local", "work/", annotate), 204,
		),
		row(
			"DELETE /artifactory/api/storage/{repoKey}/{itemPath}", file+"?properties=k", "",
			holds("libs-local", "work/", annotate), 204,
		),
		row(
			"PATCH /artifactory/api/metadata/{repoKey}/{itemPath}", meta, `{"props":{"k":"{p}"}}`,
			holds("libs-local", "work/", annotate), 204,
		),
		// Download statistics need annotate too (updateitemproperties).
		row(
			"PATCH /artifactory/api/metadata/{repoKey}/{itemPath}", meta,
			`{"stats":{"downloadCount":3}}`, holds("libs-local", "work/", annotate), 204,
		),
		// The repository root's own properties need annotate on all of it.
		row(
			"PUT /artifactory/api/storage/{repoKey}/{itemPath}",
			root+"?properties=k={p}&recursive=0", "", holds("libs-local", "", annotate), 204,
		),
		row(
			"DELETE /artifactory/api/storage/{repoKey}/{itemPath}",
			root+"?properties=k&recursive=0",
			"",
			holds("libs-local", "", annotate),
			204,
		),
		row(
			"PATCH /artifactory/api/metadata/{repoKey}/{itemPath}",
			rootMeta+"?recursiveProperties=0", `{"props":{"k":"{p}"}}`,
			holds("libs-local", "", annotate), 204,
		),
		at("GET /artifactory/api/v1/metrics", "", systemReaders("metrics"), 200),
		at("GET /artifactory/api/storageinfo", "", systemReaders("info/storage"), 200),
		at("POST /artifactory/api/storageinfo/calculate", "", administrators, 202),
		at("POST /artifactory/api/system/storage/optimize", "", administrators, 200),
		at("POST /artifactory/api/system/storage/gc", "", administrators, 200),
		row(
			"POST /artifactory/api/zap/{repoPath}", "/artifactory/api/zap/remote-private-cache", "",
			holdsEither("remote-private", "", api.ActionDelete, api.ActionManage), 200,
		),
	}
}

// trashViewer: a signed-in caller holding deploy or manage in some
// repository, whom 7.x shows the trash can (#439). Grants on
// artifactory-build-info are the build resource's, which shows nothing.
func trashViewer(p matrixPrincipal) int {
	if !p.anonymous && slices.ContainsFunc(p.grants, func(g matrixGrant) bool {
		return g.repo != api.BuildInfoRepository &&
			(g.actions.Has(api.ActionWrite) || g.actions.Has(api.ActionManage))
	}) {
		return 0
	}
	return refuse(p)
}

// trashMatrix covers the trash can.
func trashMatrix() []matrixRow {
	const (
		list = "GET /artifactory/api/storage/auto-trashcan"
		tc   = "/artifactory/api/storage/auto-trashcan"
	)
	write, manage := api.ActionRead|api.ActionWrite, api.ActionRead|api.ActionManage
	return []matrixRow{
		at(list, "", namedRefusal(trashViewer), 200),
		// What was trashed from A shows to its readers that deploy or
		// manage, and B's to no one but administrators (#439).
		row(
			list, tc+"/libs-local/work", "",
			namedRefusal(holdsEither("libs-local", "work/", write, manage)), 200,
		).seeding(trashed("libs-local", "work/listed-{p}.txt")),
		row(
			list, tc+"/libs-local/work/listed-file-{p}.txt", "",
			namedRefusal(holdsEither("libs-local", "work/", write, manage)), 200,
		).seeding(trashed("libs-local", "work/listed-file-{p}.txt")),
		row(
			list, tc+"/libs-b/work", "",
			namedRefusal(holdsEither("libs-b", "work/", write, manage)), 200,
		).seeding(trashed("libs-b", "work/b-listed-{p}.txt")),
		// Every storage view the trash can serves holds the same filter: A's
		// trash to A's deploy and manage holders, B's to B's (#455).
		at(list+"?list&deep=1&listFolders=1", "", listRefusal(trashViewer), 200),
		row(
			list, tc+"/libs-local/work?list&deep=1&listFolders=1&mdTimestamps=1", "",
			listRefusal(holdsEither("libs-local", "work/", write, manage)), 200,
		).seeding(trashed("libs-local", "work/view-{p}.txt")),
		row(
			list, tc+"/libs-b/work?list&deep=1", "",
			listRefusal(holdsEither("libs-b", "work/", write, manage)), 200,
		).seeding(trashed("libs-b", "work/b-view-{p}.txt")),
		row(
			list, tc+"/libs-local/work/view-{p}.txt?properties", "",
			propertiesRefusal(holdsEither("libs-local", "work/", write, manage)), 200,
		).seeding(trashed("libs-local", "work/view-{p}.txt")),
		row(
			list, tc+"/libs-b/work/b-view-{p}.txt?properties", "",
			propertiesRefusal(holdsEither("libs-b", "work/", write, manage)), 200,
		).seeding(trashed("libs-b", "work/b-view-{p}.txt")),
		row(
			list, tc+"/libs-local/work/view-{p}.txt?stats", "",
			namedRefusal(holdsEither("libs-local", "work/", write, manage)), 200,
		).seeding(trashed("libs-local", "work/view-{p}.txt")),
		row(
			list, tc+"/libs-b/work/b-view-{p}.txt?stats", "",
			namedRefusal(holdsEither("libs-b", "work/", write, manage)), 200,
		).seeding(trashed("libs-b", "work/b-view-{p}.txt")),
		row(
			list, tc+"/libs-local/work?lastModified", "",
			holdsEither("libs-local", "work/", write, manage), 200,
		).seeding(trashed("libs-local", "work/view-{p}.txt")),
		row(
			list, tc+"/libs-b/work?lastModified", "",
			holdsEither("libs-b", "work/", write, manage), 200,
		).seeding(trashed("libs-b", "work/b-view-{p}.txt")),
		// The permissions view does not apply to the trash can, which says so
		// to administrators alone: Manage opens it in a repository only
		// (#2878).
		row(
			list, tc+"/libs-b/work/b-view-{p}.txt?permissions", "",
			allOf(holdsEither("libs-b", "work/", write, manage), administrators), 400,
		).seeding(trashed("libs-b", "work/b-view-{p}.txt")),
		// While the trash can is off every view answers 404 to every caller,
		// administrators included, and what it holds can still be restored
		// (#490).
		row(list, tc, "", anyone, 404).seeding(trashedThenOff("libs-local", "work/off-{p}.txt")),
		row(list, tc+"/libs-local/work/off-{p}.txt?properties", "", anyone, 404).
			seeding(trashedThenOff("libs-local", "work/off-{p}.txt")),
		row(list, tc+"/libs-b/work?list&deep=1", "", anyone, 404).
			seeding(trashedThenOff("libs-b", "work/b-off-{p}.txt")),
		row(
			"POST /artifactory/api/trash/restore/{fromPath}",
			"/artifactory/api/trash/restore/libs-local/work/off-{p}.txt?to=libs-local", "",
			trashRule(restoring("libs-local", "libs-local")), 202,
		).seeding(trashedThenOff("libs-local", "work/off-{p}.txt")),
		row(
			"DELETE /artifactory/api/trash/clean/{repoPath}",
			"/artifactory/api/trash/clean/libs-local/work/trash-{p}.txt", "",
			trashRule(holdsEither("libs-local", "work/", api.ActionDelete, api.ActionManage)),
			204,
		).seeding(trashed("libs-local", "work/trash-{p}.txt")),
		// Restoring needs, where the item was trashed from, deploy or
		// manage and delete, and delete where it lands (#380, #2496).
		row(
			"POST /artifactory/api/trash/restore/{fromPath}",
			"/artifactory/api/trash/restore/libs-local/work/trash-{p}.txt?to=libs-local", "",
			trashRule(restoring("libs-local", "libs-local")), 202,
		).seeding(trashed("libs-local", "work/trash-{p}.txt")),
		// From B into A: tok-admin-repo holds everything in A but nothing
		// in B.
		row(
			"POST /artifactory/api/trash/restore/{fromPath}",
			"/artifactory/api/trash/restore/libs-b/work/b-trash-{p}.txt?to=libs-local", "",
			trashRule(restoring("libs-b", "libs-local")), 202,
		).seeding(trashed("libs-b", "work/b-trash-{p}.txt")),
		// A deleted repository's content stays in the trash can under its
		// key, where only administrators see, clean or restore it, into a
		// repository that exists (#504).
		row(list, tc+"/gone-{p}", "", namedRefusal(administrators), 200).
			seeding(repositoryTrashed("gone-{p}")),
		row(
			"POST /artifactory/api/trash/restore/{fromPath}",
			"/artifactory/api/trash/restore/gone-{p}?to=libs-local/from-gone-{p}", "",
			trashRule(administrators), 202,
		).seeding(repositoryTrashed("gone-{p}")),
		row(
			"DELETE /artifactory/api/trash/clean/{repoPath}",
			"/artifactory/api/trash/clean/gone-{p}", "", trashRule(administrators), 204,
		).seeding(repositoryTrashed("gone-{p}")),
		at("POST /artifactory/api/trash/empty", "", trashRule(administrators), 202),
	}
}

func keypairMatrix() []matrixRow {
	const (
		kp   = "/artifactory/api/security/keypair"
		cert = "/artifactory/api/system/security/certificates"
	)
	k := testKeys()
	return []matrixRow{
		at("GET "+kp, "", administrators, 200),
		at("POST "+kp, keypairBody("kp-new-{p}", "new-{p}", k.public), administrators, 201),
		at("PUT "+kp, keypairBody("kp-{p}", "renamed-{p}", k.public), administrators, 200),
		at("POST "+kp+"/verify", keypairBody("kp-{p}", "a-{p}", k.public), administrators, 200),
		// Creating over a name in use is refused, and keeps the pair
		// (captured on JFrog 7.184.0).
		at("POST "+kp, keypairBody("kp-{p}", "again-{p}", k.public), administrators, 409),
		// One pair's public projection, and the public key of a repository
		// whether or not the caller reads it, answer any caller (getkeypair,
		// getkeypairpublickeyperrepository).
		row("GET "+kp+"/{keyPairName}", kp+"/kp-used", "", anyone, 200),
		// Its public half by name, which jf setup apt --import-key reads
		// (#2514).
		row("GET "+kp+"/{keyPairName}/public", kp+"/kp-used/public", "", anyone, 200),
		row("DELETE "+kp+"/{keyPairName}", kp+"/kp-{p}", "", administrators, 200),
		row(
			"GET "+kp+"/public/repositories/{repoKey}", kp+"/public/repositories/libs-local", "",
			anyone, 200,
		),
		at("GET "+cert, "", administrators, 200),
		row(
			"POST "+cert+"/{certificateAlias}", cert+"/cert-new-{p}",
			k.bundle, administrators, 200,
		),
		row("DELETE "+cert+"/{certificateAlias}", cert+"/cert-{p}", "", administrators, 200),
		// The instance GPG key (#1654): admin-only writes of one field each,
		// and its public half, which any caller reads once it is set
		// (getgpgpublickey). passphrase: sends the header (checksumDeploy).
		at("PUT /artifactory/api/gpg/key/private", k.gpgPrivate, administrators, 200),
		at("PUT /artifactory/api/gpg/key/public", k.gpgPublic, administrators, 200),
		at("PUT /artifactory/api/gpg/passphrase", "passphrase:secret", administrators, 200),
		at("GET /artifactory/api/gpg/key/public", "", anyone, 200).seeding(
			func(t *testing.T, f *matrixFixture, _ string) {
				t.Helper()
				// The first principal's seed sets it for the rest.
				if _, err := f.db.Keys().Keypair(t.Context(), api.DefaultGPGKey); err == nil {
					return
				}
				if err := f.db.Keys().CreateKeypair(t.Context(), api.Keypair{
					Name: api.DefaultGPGKey, Alias: api.DefaultGPGKey, Type: api.KeypairGPG,
					PrivateKey: k.gpgPrivate, PublicKey: k.gpgPublic,
				}); err != nil {
					t.Fatal(err)
				}
			},
		),
	}
}

func roleMatrix() []matrixRow {
	const (
		envs  = "/access/api/v1/environments"
		roles = "/access/api/v1/roles"
	)
	return []matrixRow{
		at("GET "+envs, "", administrators, 200),
		at("POST "+envs, `{"name":"N-{p}"}`, administrators, 201),
		row(
			"POST "+envs+"/{environmentName}/rename", envs+"/E-{p}/rename", `{"new_name":"R-{p}"}`,
			administrators, 200,
		),
		row("DELETE "+envs+"/{environmentName}", envs+"/E-{p}", "", administrators, 204),
		at("GET "+roles, "", administrators, 200),
		// The fixture's role-{p} per principal nearly fills the limit of thirty
		// custom global roles; this row's fixture drops them so that every
		// administrator's create has room.
		at(
			"POST "+roles, `{"name":"nr-{p}","type":"CUSTOM_GLOBAL","actions":["READ_REPOSITORY"]}`,
			administrators, 201,
		).seeding(func(t *testing.T, f *matrixFixture, p string) {
			t.Helper()
			if err := matrixRoles(f.db).DeleteRole(t.Context(), "role-"+p); err != nil {
				t.Fatal(err)
			}
		}),
		row("GET "+roles+"/{role}", roles+"/Viewer", "", administrators, 200),
		row(
			"PUT "+roles+"/{role}", roles+"/role-{p}",
			`{"name":"role-{p}","type":"CUSTOM_GLOBAL","actions":["READ_BUILD"]}`, administrators,
			200,
		),
		row("DELETE "+roles+"/{role}", roles+"/role-{p}", "", administrators, 204),
	}
}

// permissionMatrix covers the three permission APIs. Administrators alone
// manage every permission through each of them. No other principal holds
// MANAGE, so the v2 views that also answer a
// manager list nothing for the others, and the details refuse them.
func permissionMatrix() []matrixRow {
	const (
		v2Body = `{"repo":{"repositories":["perm-local"],"actions":{"users":{"v-{p}":["read"]}}}}`
		v2Self = `{"repo":{"repositories":["perm-local"],"actions":{"users":{` +
			`"v-{p}":["read"],"{u}":["read"]}}}}`
		access = `{"name":"np-{p}","resources":{"artifact":{"actions":{"users":{"v-{p}":["READ"]}},` +
			`"targets":{"perm-local":{"include_patterns":["**"]}}}}}`
		section = `{"actions":{"users":{"v-{p}":["READ"]}},"targets":{"perm-local":{}}}`
	)
	return []matrixRow{
		at("GET "+permV1, "", administrators, 200),
		row(
			"GET "+permV1+"/{permissionTargetName}",
			permV1+"/Anything",
			"",
			administrators,
			200,
		),
		row(
			"PUT "+permV1+"/{permissionTargetName}", permV1+"/np-{p}",
			`{"repositories":["perm-local"],"principals":{"users":{"v-{p}":["r"]}}}`,
			administrators, 200,
		),
		row(
			"DELETE "+permV1+"/{permissionTargetName}", permV1+"/perm-{p}",
			"", administrators, 200,
		),

		at("GET "+permV2, "", signedIn, 200),
		row("GET "+permV2+"/groups/{groupName}", permV2+"/groups/team", "", signedIn, 200),
		row("GET "+permV2+"/users/{userName}", permV2+"/users/v-{p}", "", signedIn, 200),
		row(
			"GET "+permV2+"/{permissionTargetName}",
			permV2+"/Anything",
			"",
			administrators,
			200,
		),
		row(
			"HEAD "+permV2+"/{permissionTargetName}",
			permV2+"/Anything",
			"",
			administrators,
			200,
		),
		row(
			"POST "+permV2+"/{permissionTargetName}", permV2+"/np-{p}",
			v2Body, administrators, 201,
		),
		row(
			"PUT "+permV2+"/{permissionTargetName}", permV2+"/perm-{p}", v2Body, administrators,
			200,
		),
		// A caller granting itself: an administrator may change its own
		// entry, which a holder of MANAGE may not (decision 0006).
		row(
			"PUT "+permV2+"/{permissionTargetName}", permV2+"/perm-{p}", v2Self,
			namesSelf(administrators), 200,
		),
		row(
			"DELETE "+permV2+"/{permissionTargetName}", permV2+"/perm-{p}",
			"", administrators, 200,
		),

		at("GET "+permAcc, "", administrators, 200),
		at("POST "+permAcc, access, administrators, 201),
		row("GET "+permAcc+"/{permissionName}", permAcc+"/Anything", "", administrators, 200),
		row(
			"DELETE "+permAcc+"/{permissionName}",
			permAcc+"/perm-{p}",
			"",
			administrators,
			204,
		),
		row(
			"GET "+permAcc+"/{permissionName}/{resourceType}", permAcc+"/Anything/artifact", "",
			administrators, 200,
		),
		row(
			"PUT "+permAcc+"/{permissionName}/{resourceType}", permAcc+"/perm-{p}/artifact",
			section, administrators, 200,
		),
		row(
			"PATCH "+permAcc+"/{permissionName}/{resourceType}", permAcc+"/perm-{p}/artifact",
			section, administrators, 200,
		),
		row(
			"DELETE "+permAcc+"/{permissionName}/{resourceType}", permAcc+"/perm-{p}/artifact", "",
			administrators, 204,
		),
	}
}

// forItself is r for a request for a token acting as its caller, which a
// caller that is no stored user is refused before its scope is read, an
// administrator by scope included: the token would name a user that does
// not exist.
func forItself(r rule) rule {
	return func(p matrixPrincipal) int {
		if p.identity == kernel.IdentityTransient && !p.registry {
			return http.StatusBadRequest
		}
		return r(p)
	}
}

// tokenMatrix covers access tokens. The fixture seeded t-{p}, a token record
// of the principal's own user, and o-{p}, one of its victim v-{p}.
func tokenMatrix() []matrixRow {
	const (
		tokens = "/access/api/v1/tokens"
		expiry = "/access/api/v1/config/token/default_expiry"
		legacy = "/artifactory/api/security/token"
	)
	return []matrixRow{
		at("POST "+tokens, `{}`, forItself(accessMinter), 200),
		at("POST "+tokens, `{"refreshable":true}`, forItself(accessMinter), 200),
		at("GET "+tokens, "", signedIn, 200),
		at("DELETE "+tokens+"/revoke", `{"token":"{token}"}`, administrators, 200),
		row("GET "+tokens+"/{tokenId}", tokens+"/t-{p}", "", signedIn, 200),
		row("GET "+tokens+"/{tokenId}", tokens+"/o-{p}", "", administrators, 200),
		row("DELETE "+tokens+"/{tokenId}", tokens+"/t-{p}", "", signedIn, 200),
		row("DELETE "+tokens+"/{tokenId}", tokens+"/o-{p}", "", administrators, 200),
		at("GET "+expiry, "", administrators, 200),
		at("PUT "+expiry, `{"default_token_expiration":7200}`, administrators, 200),
		// The legacy list and revoke are admin only, even for the caller's
		// own token (#382).
		at("GET "+legacy, "", administrators, 200),
		at("POST "+legacy, "form:username={u}", forItself(wholeIdentity), 200),
		at("POST "+legacy+"/revoke", "form:token_id=t-{p}", administrators, 200),
		at("POST "+legacy+"/revoke", "form:token_id=o-{p}", administrators, 200),
		at("GET /artifactory/api/security/encryptedPassword", "", passwordLogin, 200),
	}
}

// securityMatrix covers the legacy security API, administrators' alone but
// for a caller's own API key, now retired.
func securityMatrix() []matrixRow {
	const newUser = `{"name":"n-{p}","email":"n@example.com","password":"Matrix-pass-1"}`
	return []matrixRow{
		at("GET "+secUsers, "", administrators, 200),
		row("GET "+secUsers+"/{userName}", secUsers+"/v-{p}", "", administrators, 200),
		row("PUT "+secUsers+"/{userName}", secUsers+"/n-{p}", newUser, administrators, 201),
		row(
			"POST "+secUsers+"/{userName}", secUsers+"/v-{p}", `{"email":"t@example.com"}`,
			administrators, 200,
		),
		row("DELETE "+secUsers+"/{userName}", secUsers+"/v-{p}", "", administrators, 200),
		at("GET "+secGroups, "", administrators, 200),
		row("GET "+secGroups+"/{groupName}", secGroups+"/team", "", administrators, 200),
		row(
			"PUT "+secGroups+"/{groupName}", secGroups+"/ng-{p}", `{"name":"ng-{p}"}`,
			administrators, 201,
		),
		row(
			"POST "+secGroups+"/{groupName}", secGroups+"/g-{p}", `{"description":"d"}`,
			administrators, 200,
		),
		row("DELETE "+secGroups+"/{groupName}", secGroups+"/g-{p}", "", administrators, 200),
		at("GET /artifactory/api/security/lockedUsers", "", administrators, 200),
		at("POST /artifactory/api/security/unlockAllUsers", "", administrators, 200),
		at("POST "+sysEncrypt, "", administrators, 200),
		at("POST "+sysDecrypt, "", administrators, 200),
		at("POST /artifactory/api/security/unlockUsers", `["v-{p}"]`, administrators, 200),
		row(
			"POST /artifactory/api/security/unlockUsers/{userName}",
			"/artifactory/api/security/unlockUsers/v-{p}", "", administrators, 200,
		),
		at("GET "+secLockPol, "", administrators, 200),
		at("PUT "+secLockPol, `{"enabled":"false","loginAttempts":"3"}`, administrators, 200),
		at("GET "+secExpiry, "", administrators, 200),
		at("GET "+secConfig, "", administrators, 200),
		at("GET "+oauthPath, "", administrators, 200),
		// On, as the expiry rows below need.
		at("PUT "+secExpiry, `{"enabled":"true","passwordMaxAge":"30"}`, administrators, 200),
		at("POST "+secExpire, `["v-{p}"]`, administrators, 200),
		row("POST "+secUnexpire+"{userName}", secUnexpire+"v-{p}", "", administrators, 200),
		row(
			"POST "+secExpire+"/{userName}", secExpire+"/v-{p}", "", administrators, 200,
		),
		// Expiring every password locks out every later principal.
		at("POST "+secExpire+"ForAllUsers", "", administrators, 200).alone(),
		// One's own password, proven by the old one, with the whole identity
		// as the Access change asks; anyone's for an administrator. A
		// transient user has no stored password to change.
		at(
			"POST "+secChangePw,
			changeBody("{u}", "pw", "Matrix-{p}-1"),
			ownRecord(wholeIdentity),
			200,
		),
		at("POST "+secChangePw, changeBody("v-{p}", "pw", "Matrix-{p}-2"), administrators, 200),
		// API keys are retired: creating one is refused, and there is none
		// to read; revoking one's own succeeds.
		at("POST "+secAPIKey, "", signedIn, 400),
		at("PUT "+secAPIKey, "", signedIn, 400),
		at("GET "+secAPIKey, "", signedIn, 404),
		at("DELETE "+secAPIKey, "", signedIn, 200),
		row("DELETE "+secAPIKey+"/{username}", secAPIKey+"/v-{p}", "", administrators, 200),
	}
}

func accessIdentityMatrix() []matrixRow {
	const (
		users   = "/access/api/v2/users"
		groups  = "/access/api/v2/groups"
		basicSw = "/access/api/v1/config/security/authentication/basic_authentication_enabled"
		policy  = "/access/api/v1/config/security/password_policy"
		lockPol = "/access/api/v1/config/security/user_lock_policy"
		newUser = `{"username":"n-{p}","email":"n@example.com","password":"Matrix-pass-1"}`
	)
	return []matrixRow{
		at("GET "+users, "", systemReaders("identities"), 200),
		at("POST "+users, newUser, administrators, 201),
		// Expiring every password locks out every later principal.
		at("POST "+users+"/expire_password_for_all_users", "", administrators, 200).alone(),
		at("POST "+users+"/unexpire_password_for_all_users", "", administrators, 200),
		row("GET "+users+"/{username}", users+"/{u}", "", ownRecord(signedIn), 200),
		row("GET "+users+"/{username}", users+"/v-{p}", "", systemReaders("identities"), 200),
		row(
			"PATCH "+users+"/{username}", users+"/v-{p}", `{"email":"new@example.com"}`,
			administrators, 200,
		),
		row("DELETE "+users+"/{username}", users+"/v-{p}", "", administrators, 204),
		row(
			"PATCH "+users+"/{username}/groups", users+"/v-{p}/groups", `{"add":["g-{p}"]}`,
			administrators, 200,
		),
		// Setting one's own password turns any credential into a password.
		row(
			"PUT "+users+"/{username}/password", users+"/{u}/password",
			`{"password":"Matrix-{p}-1"}`, ownRecord(wholeIdentity), 204,
		),
		row(
			"PUT "+users+"/{username}/password", users+"/v-{p}/password",
			`{"password":"Matrix-{p}-2"}`, administrators, 204,
		),
		row(
			"POST "+users+"/{username}/password/expire", users+"/v-{p}/password/expire", "",
			administrators, 204,
		),
		row("POST "+users+"/{username}/unlock", users+"/v-{p}/unlock", "", administrators, 204),
		row("DELETE /access/api/v1/auth/mfa/{username}/status", "/access/api/v1/auth/mfa/v-{p}/status", "", administrators, 204),
		at("GET "+groups, "", systemReaders("identities"), 200),
		at("POST "+groups, `{"name":"ng-{p}"}`, administrators, 201),
		row("GET "+groups+"/{name}", groups+"/team", "", systemReaders("identities"), 200),
		row("PATCH "+groups+"/{name}", groups+"/g-{p}", `{"description":"d"}`, administrators, 200),
		row("PUT "+groups+"/{name}", groups+"/g-{p}", `{"description":"d"}`, administrators, 200),
		row("DELETE "+groups+"/{name}", groups+"/g-{p}", "", administrators, 204),
		row(
			"PATCH "+groups+"/{name}/members", groups+"/g-{p}/members", `{"add":["v-{p}"]}`,
			administrators, 200,
		),
		at("GET "+basicSw, "", administrators, 200),
		at("PUT "+basicSw, `{"enabled":true}`, administrators, 200),
		at("PUT "+policy, `{}`, administrators, 204),
		at("PATCH "+policy, `{}`, administrators, 204),
		at("GET "+lockPol, "", administrators, 200),
		// Everything off, as the defaults are, so later principals are
		// neither locked nor expired.
		at("PUT "+lockPol, `{}`, administrators, 200),
	}
}

func TestAccRoutePrincipalMatrix(t *testing.T) {
	for _, r := range matrixTable() {
		t.Run(r.route, func(t *testing.T) {
			t.Parallel()
			var f *matrixFixture
			for _, p := range matrixPrincipals {
				if f == nil || r.fresh {
					f = newMatrixFixture(t)
					for _, q := range matrixPrincipals {
						if r.seed != nil {
							r.seed(t, f, q.name)
						}
					}
				}
				if got, body := f.call(t, r, p); got != r.want(p) {
					t.Errorf("%s %s as %s: status %d, want %d: %s",
						r.method(), r.path, p.name, got, r.want(p), body)
				}
			}
		})
	}
}

func (r matrixRow) method() string { m, _, _ := strings.Cut(r.route, " "); return m }

// TestAccMatrixCoversImplemented is the matrix's guard, as
// TestAccStatusTableCoversImplemented is the status table's.
func TestAccMatrixCoversImplemented(t *testing.T) {
	// NuGet, npm, Go, Maven, PyPI, Helm and Docker principal rows run in independent packages.
	covered := routeUnion(
		support.NuGetRoutes(),
		support.NPMRoutes(),
		support.GoRoutes(),
		support.MavenRoutes(),
		support.PyPIRoutes(),
		support.HelmRoutes(),
		support.TerraformRoutes(),
		support.TerraformBackendRoutes(),
		support.DockerRoutes(),
	)
	for _, r := range matrixTable() {
		covered[r.route] = true
	}
	for route := range implementedHandwritten {
		if !covered[route] {
			t.Errorf("%s is implemented but has no row in the route × principal matrix", route)
		}
	}
	for route := range implemented {
		if !covered[route] {
			t.Errorf("%s is implemented but has no row in the route × principal matrix", route)
		}
	}
}

// matrixFixture is a seeded server for one row: the principals' users,
// groups, grants and tokens, and for each principal name p the things the
// state-changing rows act on, so that no principal's request changes what
// another's finds.
type matrixFixture struct {
	h     http.Handler
	db    *inmem.Store
	items *item.Service
	// secrets holds each token principal's Bearer token, and under
	// "v-"+p an access token of v-{p}.
	secrets map[string]string
}

// call makes r's request as p, with anonymous access on or off as p needs.
func (f *matrixFixture) call(t *testing.T, r matrixRow, p matrixPrincipal) (int, string) {
	t.Helper()
	ctx := context.Background()
	if err := f.db.Settings().Put(ctx, settings.SettingAnonymousAccess, p.anonymousOn); err != nil {
		t.Fatal(err)
	}
	fill := strings.NewReplacer(
		"{p}", p.name, "{u}", p.user, "{token}", f.secrets["v-"+p.name],
	)
	headers := map[string]string{}
	switch {
	case p.token:
		headers = bearerAuth(f.secrets[p.name])
	case !p.anonymous:
		headers = basic(p.user, "pw")
	}
	headers, body := checksumDeploy(headers, fill.Replace(r.body))
	if body != "" {
		headers["Content-Type"], body = contentTypeOf(body)
	}
	rec := do(t, f.h, r.method(), fill.Replace(r.path), headers, body)
	return rec.Code, rec.Body.String()
}

// deploy deploys body at path in the repository key and returns its
// configuration.
func (f *matrixFixture) deploy(t *testing.T, key, path string, body []byte) repo.Config {
	t.Helper()
	ctx := context.Background()
	c, err := f.db.Repos().Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.items.Deploy(ctx, item.Deploy{
		Target: item.Target{Repo: c, Path: path}, Body: bytes.NewReader(body),
	}); err != nil {
		t.Fatal(err)
	}
	return c
}

// matrixEnvironmentLimit is the fixture's global environment limit: room
// for each principal's E-{p} and the N-{p} the administrators create.
const matrixEnvironmentLimit = 1000

// matrixRoles is the roles service the fixture creates the principals'
// environments and roles with, over db and the artifacts module's
// repositories in db.
func matrixRoles(db *inmem.Store) roles.Service {
	return roles.Service{
		Store: db,
		Repositories: repos.NewRepositories(
			db,
			accessmodule.KeysOf(db),
			accessmodule.ProjectsOf(db),
		),
		GlobalLimit: matrixEnvironmentLimit,
	}
}

func newMatrixFixture(t *testing.T) *matrixFixture {
	t.Helper()
	ctx := context.Background()
	db := inmem.New()
	cheapSeed(t, db)
	seedFixtureIdentity(t, db)
	seedKeys(t, db)
	// The LDAP rows enable connections, which would turn internal password
	// login off for every later row; an explicit choice is never overwritten.
	if err := db.Settings().Put(ctx, settings.SettingBasicAuthEnabled, true); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(matrixPrincipals))
	for _, p := range matrixPrincipals {
		names = append(names, p.name)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []string{"nobody", "reader", "writer", "deployer", "member", "gadmin", "gresmgr"} {
		must(db.Users().Create(ctx, accesstest.User{Name: u, PasswordHash: cheapHash}))
	}
	must(db.Users().Create(ctx, accesstest.User{
		Name:         "resmgr",
		PasswordHash: cheapHash,
		Roles:        accesstest.RoleFlags{ResourcesManager: true},
	}))
	must(db.Groups().Create(ctx, accesstest.Group{
		Name: "res-managers", Roles: accesstest.RoleFlags{ResourcesManager: true},
		Members: []string{"gresmgr"},
	}))
	for _, p := range names {
		must(db.Users().Create(ctx, accesstest.User{Name: "v-" + p, PasswordHash: cheapHash}))
		must(db.Groups().Create(ctx, accesstest.Group{Name: "g-" + p}))
	}
	must(db.Groups().Create(ctx, accesstest.Group{Name: "team", Members: []string{"member"}}))
	must(db.Groups().Create(ctx, accesstest.Group{
		Name: "ops", AdminPrivileges: true, Members: []string{"gadmin"},
	}))

	shared := true
	repos := []repo.Config{
		{Key: "libs-local", Class: repo.Local, PrimaryKeyPairRef: "kp-used"},
		{Key: "libs-b", Class: repo.Local},
		{Key: "perm-local", Class: repo.Local},
		{
			Key:                "remote-shared",
			Class:              repo.Remote,
			URL:                "https://up.example",
			ShareConfiguration: &shared,
		},
		{Key: "remote-private", Class: repo.Remote, URL: "https://up.example"},
	}
	for _, p := range names {
		repos = append(repos, repo.Config{Key: "r-" + p, Class: repo.Local})
	}
	repos = append(repos, formatRepos()...)
	for _, c := range repos {
		must(db.Repos().Create(ctx, *repo.Defaults(&c)))
	}

	grant := func(name string, g accesstest.Grants, target string, include ...string) {
		must(db.Permissions().Create(ctx, accesstest.Permission{
			Name: name,
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: g, Targets: map[string]accesstest.Target{target: {Include: include}},
			}},
		}))
	}
	users := func(name string, a api.Actions) accesstest.Grants {
		return accesstest.Grants{Users: map[string]api.Actions{name: a}}
	}
	// The permissions behind matrixPrincipals' grants.
	grant("matrix-reader", users("reader", api.ActionRead), "libs-local", "**")
	grant("matrix-writer", users("writer", rwd), "libs-local", "work/**")
	grant(
		"matrix-deployer",
		users("deployer", api.ActionRead|api.ActionWrite),
		"libs-local",
		"work/**",
	)
	grant(
		"matrix-team",
		accesstest.Grants{Groups: map[string]api.Actions{"team": rawd}},
		"libs-local",
		"**",
	)
	grant("matrix-member", users("member", api.ActionRead), "libs-b", "**")
	for _, p := range names {
		grant("perm-"+p, users("v-"+p, api.ActionRead), "perm-local", "**")
	}
	// The formats' repositories have one permission per principal, so
	// their grants follow the same pattern as libs-local's.
	formatGrant := func(name string, g accesstest.Grants, under string) {
		must(db.Permissions().Create(ctx, accesstest.Permission{
			Name: name,
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: g, Targets: formatTargets(under),
			}},
		}))
	}
	formatGrant("matrix-formats-reader", users("reader", api.ActionRead), "")
	formatGrant("matrix-formats-writer", users("writer", rwd), "work/")
	formatGrant(
		"matrix-formats-team",
		accesstest.Grants{Groups: map[string]api.Actions{"team": rawd}},
		"",
	)
	buildGrant := func(name string, g accesstest.Grants) {
		must(db.Permissions().Create(ctx, accesstest.Permission{
			Name: name,
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceBuild: {
				Actions: g, Targets: map[string]accesstest.Target{
					api.BuildInfoRepository: {Include: []string{"**"}},
				},
			}},
		}))
	}
	buildGrant("matrix-build-reader", users("reader", api.ActionRead))
	buildGrant("matrix-build-writer", users("writer", api.ActionRead|api.ActionWrite))
	buildGrant("matrix-build-team", accesstest.Grants{Groups: map[string]api.Actions{"team": rwd}})

	blobs, err := fs.New(t.TempDir())
	must(err)
	f := &matrixFixture{
		db: db, items: &item.Service{Store: db, Blobs: blobs, Formats: ecosystem.For},
	}
	f.deploy(t, "libs-local", "work/get.txt", []byte("matrix"))
	f.deploy(t, "libs-local", "fixture/get.txt", []byte("matrix"))
	f.deploy(
		t,
		"libs-local",
		"work/archive.zip",
		zipBytes(t, map[string]string{"inner.txt": "inner"}),
	)
	f.deploy(t, "libs-b", "b/get.txt", []byte("matrix"))
	for _, p := range matrixParts {
		if p.seed != nil {
			p.seed(t, f)
		}
	}
	// The charter principal remains in the shared matrix even though its Helm
	// route rows now live in test/server/artifacts/helm.
	grantCharter(t, db)
	k := testKeys()
	// Every principal has a global environment of its own, more than the
	// default limit of 30 may allow; matrixEnvironmentLimit lifts it.
	rs := matrixRoles(db)
	for _, p := range names {
		must(db.Keys().CreateKeypair(ctx, api.Keypair{
			Name: "kp-" + p, Type: api.KeypairRSA, Alias: "a-" + p,
			PrivateKey: k.private, PublicKey: k.public,
		}))
		must(db.Keys().PutCertificate(ctx, api.Certificate{Alias: "cert-" + p, PEM: k.bundle}))
		must(rs.CreateEnvironment(ctx, "E-"+p))
		must(rs.CreateRole(ctx, accesstest.Role{
			Name:    "role-" + p,
			Type:    accesstest.RoleCustomGlobal,
			Actions: []string{"READ_REPOSITORY"},
		}))
	}
	must(
		db.Settings().
			Put(ctx, settings.SettingFolderDownload, artmodel.FolderDownloadSettings{Enabled: true}),
	)
	// The legacy expiry operations answer only while the policy is on.
	must(db.Settings().Put(ctx, settings.SettingPasswordExpirationPolicy,
		map[string]any{"enabled": true, "max_age_days": 30}))
	idp := oidc.Service{Store: db}
	for _, p := range names {
		name, issuer, mapping, user, scope := "pv-"+p, "https://ci.example", "m-"+p, "ci",
			"applied-permissions/user"
		_, err := idp.CreateProvider(ctx, oidc.Provider{Name: &name, IssuerURL: &issuer})
		must(err)
		_, err = idp.CreateMapping(ctx, name, oidc.Mapping{
			Name: &mapping, TokenSpec: &oidc.TokenSpec{Username: &user, Scope: &scope},
		})
		must(err)
	}

	url, pattern := "ldap://ldap.example.com", "uid={0}"
	url2 := "https://idp.example/sso"
	// Nothing listens on port 1, so a refresh through lx-{p} reaches the
	// directory client and fails at once rather than waiting on a name.
	closed := "ldap://127.0.0.1:1"
	var connections []api.LDAPChange
	var groupSettings []api.LDAPGroupChange
	for _, p := range names {
		connections = append(connections,
			api.LDAPChange{Key: "lc-" + p, URL: &url, UserDNPattern: &pattern},
			api.LDAPChange{Key: "lx-" + p, URL: &closed, UserDNPattern: &pattern})
		key := "lx-" + p
		groupSettings = append(groupSettings, api.LDAPGroupChange{Name: "lg-" + p, EnabledLDAP: &key})
	}
	_, err = accessmodule.LDAPSettingsOf(db, nil).Apply(ctx, connections)
	must(err)
	var saml []api.SAMLChange
	cert := samlTestCertificate
	for _, p := range names {
		saml = append(saml, api.SAMLChange{
			Name: "sc-" + p, LoginURL: &url2, LogoutURL: &url2, Certificate: &cert,
			ServiceProviderName: &url2,
		})
	}
	_, err = accessmodule.SAMLSettingsOf(db).Apply(ctx, saml)
	must(err)
	_, err = accessmodule.LDAPGroupSettingsOf(db, nil).ApplyGroups(ctx, groupSettings)
	must(err)

	tokens, secrets := seedMatrixTokens(t, db)
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{
		Hash: testHash, Tokens: tokens,
	})
	must(err)
	cfg := RouterConfig{
		CompatVersion: "7.155.0", Store: db, Blobs: blobs, Auth: a, PasswordHash: testHash, OnClose: t.Cleanup,
		Keys:     support.TerraformBackendKeys(t),
		Tokens:   tokens,
		Releases: releasesFor(t, db, tokens),
		Multipart: &multipart.Service{
			Store: db, Blobs: blobs, Dir: t.TempDir(), Restrictions: restrictionsOver(t, db),
		},
		GlobalEnvironmentLimit: matrixEnvironmentLimit,
	}
	for _, p := range matrixParts {
		if p.tune != nil {
			p.tune(&cfg)
		}
	}
	withStreams(t, &cfg, blobs)
	f.h = NewRouter(cfg)
	f.secrets = secrets
	return f
}

// seedMatrixTokens issues the token principals' tokens, and for each
// principal an access token of v-{p} and the token records t-{p}, its own
// user's, and o-{p}, v-{p}'s.
func seedMatrixTokens(t *testing.T, db *inmem.Store) (*token.Service, map[string]string) {
	t.Helper()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	seedFixtureIdentity(t, db)
	tokens, err := token.New(ctx, db, token.Options{KeyBits: 1024})
	must(err)
	// A service an hour and a half behind, over the same key, issues
	// hour-long tokens that have expired by now.
	past, err := token.New(ctx, db, token.Options{
		KeyBits: 1024, Now: func() time.Time { return time.Now().Add(-90 * time.Minute) },
	})
	must(err)
	issue := func(svc *token.Service, user, scope string, id kernel.TokenIdentity) token.Issued {
		t.Helper()
		s, err := kernel.ParseScope(scope)
		must(err)
		hour := time.Hour
		issued, err := svc.Issue(ctx, token.Request{
			Username: user, Scope: s, ExpiresIn: &hour, ByAdmin: true, ForceRevocable: true,
			Identity: id,
		})
		must(err)
		return issued
	}
	secrets := map[string]string{}
	now := time.Now().Truncate(time.Second)
	for _, p := range matrixPrincipals {
		switch {
		case p.name == "tok-expired":
			secrets[p.name] = issue(past, p.user, p.scope, p.identity).AccessToken
		case p.registry:
			issued, err := tokens.IssueRegistry(ctx, token.RegistryRequest{
				Username: p.user, ExpiresIn: time.Hour, Identity: p.identity,
			})
			must(err)
			secrets[p.name] = issued.AccessToken
		case p.name == "tok-revoked":
			revoked := issue(tokens, p.user, p.scope, p.identity)
			must(tokens.Revoke(ctx, revoked.Record.ID))
			secrets[p.name] = revoked.AccessToken
		case p.token:
			secrets[p.name] = issue(tokens, p.user, p.scope, p.identity).AccessToken
		}
		secrets["v-"+p.name] = issue(
			tokens, "v-"+p.name, "applied-permissions/user", kernel.IdentityStored,
		).AccessToken
		for id, user := range map[string]string{"t-" + p.name: p.user, "o-" + p.name: "v-" + p.name} {
			must(db.Tokens().Create(ctx, accesstest.Token{
				ID: id, Subject: subjectOf(tokens, user), Revocable: true,
				Scope: kernel.UserScope(), IssuedAt: now, AccessDigest: []byte(id),
			}))
		}
	}
	return tokens, secrets
}

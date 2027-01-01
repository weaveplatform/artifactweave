package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/trash"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func badRequestf(format string, a ...any) error {
	return apierror.New(http.StatusBadRequest, fmt.Sprintf(format, a...))
}

// protected cannot be deleted: Artifactory's trash can and support
// bundle repositories, the built-in build-info repository, which the
// repositories API cannot create again (its package type is in no allowed
// list), and the release bundles repository, which it cannot create again
// because its key is reserved. That the last answers 400, as the trash can
// does, is [I]. jfrog-support-bundle is singular, as JFrog's reserved names
// list and 7.x's own logs in its Jira (RTFACT-22258, RTFACT-21053) spell it;
// the delete page's example key JFrog-Support-Bundles is the odd one out.
var protected = []string{
	"auto-trashcan", "jfrog-support-bundle", accessapi.BuildInfoRepository, accessapi.ReleaseBundlesRepository,
}

// Protected reports whether key names a repository that may not be deleted:
// a blank key, or one of the protected keys in any case (auto-trashcan,
// jfrog-support-bundle, the build-info repository and the release bundles
// repository). The first two are Artifactory's own trash can and support
// bundle repositories, and the repositories API could not create the last
// two again: no allowed list holds build-info's package type, and the
// release bundles key is reserved.
func Protected(key string) bool {
	return strings.TrimSpace(key) == "" ||
		slices.ContainsFunc(
			protected,
			func(p string) bool { return strings.EqualFold(p, key) },
		)
}

// PrepareCreate applies defaults and validates c for creation against the
// keys already taken (stored and earlier in the same batch). A remote's URL
// then gives up a user name and password written into it
// (moveURLCredentials), and the settings 7.x gives a repository only on
// create follow from it (repo.CreateDefaults).
func PrepareCreate(c repo.Config, existing []repo.Config) (repo.Config, error) {
	repo.Defaults(&c)
	if err := checkProjectPrefix(c); err != nil {
		return c, err
	}
	if err := repo.Validate(&c); err != nil {
		return c, badRequestf("%s", err.Error())
	}
	if slices.ContainsFunc(
		existing,
		func(e repo.Config) bool { return strings.EqualFold(e.Key, c.Key) },
	) {
		return c, badRequestf(artifactsapi.MsgKeyExists)
	}
	moveURLCredentials(&c)
	repo.CreateDefaults(&c)
	return c, nil
}

// checkProjectPrefix validates newly created project resources. Existing
// arbitrary keys may be attached or reassigned without renaming them.
func checkProjectPrefix(c repo.Config) error {
	if c.ProjectKey != "" && !strings.HasPrefix(c.Key, c.ProjectKey+"-") {
		return badRequestf("A repository created in project '%s' must use the '%s-' key prefix", c.ProjectKey, c.ProjectKey)
	}
	return nil
}

// moveURLCredentials moves a user name and password written into a remote's
// URL into its username and password, as 7.161.26's
// RemoteRepoConfig.processUrlCredentials does on every create and update
// (RepositoryConfigServiceImpl's insertRepoConfig, upsertRepoConfig,
// updateRepoConfig and bulkUpsertRepoConfigs, the last of which the YAML
// configuration patch uses). The store then seals the password as it seals
// one sent in the password field, and the upstream still gets the pair, as
// basic credentials, where the URL's own would have been refused
// (remote.BaseURL). Validation runs first, as 7.x's does, so a refused URL
// is refused as it was sent.
//
// The URL keeps only its scheme, host, port and path, dropping the query and
// fragment with the credentials, as processUrlCredentials rebuilds it and
// RemoteRepoConfigTest.provideUrlsForTesting expects. A URL with a user name
// and no password, or an empty one, stays as sent: processUrlCredentials
// needs two parts from splitting the user information on ":". Unlike that
// split, which cuts a password at its own ":", the password here is all of
// the user information after the first ":".
func moveURLCredentials(c *repo.Config) {
	if c.Class != repo.Remote {
		return
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.User == nil {
		return
	}
	password, _ := u.User.Password()
	if password == "" {
		return
	}
	c.Username, c.Password = u.User.Username(), password
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	c.URL = u.String()
}

// CheckMembers applies 7.x's save rules for a virtual repository's members
// (repositories) and defaultDeploymentRepo to c, a create when stored is
// nil and otherwise an update of stored. known holds every repository the
// save may name: those stored and those the same request creates. c's own
// key counts as existing, as 7.x counts every key a request saves, so a
// virtual repository may list itself; resolution skips it (decision 0008,
// R2), and no cycle is refused. Other classes pass.
//
// The rules are 7.161.26's configuration interceptors, which run on every
// save through the repositories API and the YAML configuration patch:
//
//   - RepoConfigReferencesInterceptor: a member or deployment repository
//     that does not exist is refused with "Cannot create or update repo
//     '<key>': repo reference '<ref>' does not exist in the config
//     descriptor." when the save adds it. A stored member that no longer
//     exists is dropped from c instead, and a stored deployment repository
//     the update keeps is cleared.
//   - DefaultDeploymentRepoInterceptor: a create or a change of the
//     deployment repository naming one that is not a member is refused, and
//     so is an update that takes the deployment repository's member away.
//     An update that changes neither is accepted, however the stored
//     configuration stands.
//   - VirtualRepoConfigChangeInterceptor: when the save changes the members,
//     each must have a package type the virtual repository aggregates
//     (repo.AcceptsMember), and when it changes the deployment repository,
//     so must it. The message names the types as 7.x's RepoType does
//     (repo.PackageTypeName).
//
// A deployment repository must also be local or federated (decision 0008,
// R6); a remote one fails 7.161.26's save with a ClassCastException
// (VirtualRepoDescriptor) and a virtual one is dropped silently, neither of
// which is meant, so both are refused with a message of the interceptor's
// form [I]. A P2 virtual repository's members of another type than P2 must
// be local, as the P2 format serves only those.
//
// Every refusal is a 400 apierror, as 7.x's ConfigurationExceptionMapper
// and IllegalArgumentExceptionMapper answer the interceptors' exceptions.
// 7.x runs its interceptors in no set order, so which message a save with
// several faults gets is [I]; this order follows the list above.
func CheckMembers(c *repo.Config, stored *repo.Config, known []repo.Config) error {
	if c.Class != repo.Virtual {
		return nil
	}
	find := func(key string) (repo.Config, bool) {
		if key == c.Key {
			return *c, true
		}
		i := slices.IndexFunc(known, func(k repo.Config) bool { return k.Key == key })
		if i < 0 {
			return repo.Config{}, false
		}
		return known[i], true
	}
	// What the request changed, judged before stale references are dropped,
	// so an update that sends neither field checks neither.
	membersChanged := len(c.Repositories) > 0
	ddrChanged := c.DefaultDeploymentRepo != ""
	if stored != nil {
		membersChanged = !slices.Equal(stored.Repositories, c.Repositories)
		ddrChanged = stored.DefaultDeploymentRepo != c.DefaultDeploymentRepo
	}
	if err := checkReferences(c, stored, find); err != nil {
		return err
	}
	if c.PackageType == repo.NuGet && c.EnableNormalizedVersion != nil && *c.EnableNormalizedVersion {
		for _, key := range c.Repositories {
			member, _ := find(key)
			if member.EnableNormalizedVersion == nil || !*member.EnableNormalizedVersion {
				return badRequestf("Nuget Repository %s must have only normalized repositories", c.Key)
			}
		}
	}
	ddr := c.DefaultDeploymentRepo
	if ddr == "" {
		return checkMemberTypes(c, membersChanged, find)
	}
	if ddrChanged && !slices.Contains(c.Repositories, ddr) {
		return badRequestf("Cannot set repository reference '%s' as the default deployment "+
			"repository for virtual repository '%s' since it is not included in the "+
			"repository references", ddr, c.Key)
	}
	if stored != nil && slices.Contains(stored.Repositories, ddr) &&
		!slices.Contains(c.Repositories, ddr) {
		return badRequestf("Cannot remove repository reference '%s' since it is defined as "+
			"the default deployment repository for the virtual repository '%s'", ddr, c.Key)
	}
	if !ddrChanged {
		return checkMemberTypes(c, membersChanged, find)
	}
	target, _ := find(ddr)
	if target.Class != repo.Local && target.Class != repo.Federated {
		return badRequestf("Cannot set repository reference '%s' as the default deployment "+
			"repository for virtual repository '%s' since it is not a local repository",
			ddr, c.Key)
	}
	if err := checkMemberTypes(c, membersChanged, find); err != nil {
		return err
	}
	return checkMemberType(c, target)
}

// checkReferences refuses a member or deployment repository of c that does
// not exist and that the save adds, and drops from c those stored before,
// as RepoConfigReferencesInterceptor's handleNonFederatedRepositoryRefs and
// handleDefaultDeploymentRepoRef do. In artifactweave a stored reference
// can outlive its repository only within one YAML configuration patch,
// which deletes it before the update is written, since Remove takes a
// deleted repository out of every virtual repository.
func checkReferences(
	c *repo.Config,
	stored *repo.Config,
	find func(string) (repo.Config, bool),
) error {
	missing := func(ref string) error {
		return badRequestf("Cannot create or update repo '%s': repo reference '%s' does not "+
			"exist in the config descriptor.", c.Key, ref)
	}
	var kept []string
	dropped := false
	for _, m := range c.Repositories {
		if _, ok := find(m); ok {
			kept = append(kept, m)
			continue
		}
		if stored == nil || !slices.Contains(stored.Repositories, m) {
			return missing(m)
		}
		dropped = true
	}
	if dropped {
		c.Repositories = kept
	}
	ddr := c.DefaultDeploymentRepo
	if _, ok := find(ddr); ddr == "" || ok {
		return nil
	}
	if stored == nil || stored.DefaultDeploymentRepo != ddr {
		return missing(ddr)
	}
	c.DefaultDeploymentRepo = ""
	return nil
}

// checkMemberTypes checks the type of each member of c when the save
// changed the members, and that a P2 virtual repository's members of
// another type are local.
func checkMemberTypes(c *repo.Config, changed bool, find func(string) (repo.Config, bool)) error {
	if !changed {
		return nil
	}
	for _, key := range c.Repositories {
		m, _ := find(key)
		if err := checkMemberType(c, m); err != nil {
			return err
		}
		if c.PackageType == repo.P2 && m.PackageType != repo.P2 && m.Class != repo.Local {
			return badRequestf(
				"P2 virtual repository member '%s' with package type '%s' must be local",
				m.Key, m.PackageType)
		}
	}
	return nil
}

// checkMemberType refuses m as a member or deployment repository of c when
// c cannot aggregate its package type, with
// VirtualRepoConfigChangeInterceptor.validatePackageTypeCompatibility's
// message.
func checkMemberType(c *repo.Config, m repo.Config) error {
	if repo.AcceptsMember(c.PackageType, m.PackageType) {
		return nil
	}
	return badRequestf("Virtual repository '%s' has package type '%s' but includes "+
		"non-matching repository '%s' with package type '%s'",
		c.Key, repo.PackageTypeName(string(c.PackageType)),
		m.Key, repo.PackageTypeName(string(m.PackageType)))
}

// CheckKeypairs rejects signing key references (primaryKeyPairRef,
// secondaryKeyPairRef, and keyPair on an Alpine or Debian virtual
// repository) to key pairs that do not exist, or whose type the repository
// cannot use (repo.ValidateKeyPair): a repository would otherwise fail only
// when it first signs or verifies. It reads each named pair through keys,
// with ctx, so inside a store transaction the reads take part in it. A
// missing pair answers 400 "Key pair '<name>' does not exist" and an
// unusable one 400 with repo.ValidateKeyPair's message; an error reading a
// pair is wrapped as "repos: key pair <name>: %w".
func CheckKeypairs(ctx context.Context, keys accessapi.Keys, c repo.Config) error {
	refs := [][2]string{
		{"primaryKeyPairRef", c.PrimaryKeyPairRef}, {"secondaryKeyPairRef", c.SecondaryKeyPairRef},
	}
	if c.Class == repo.Virtual &&
		(c.PackageType == repo.Alpine || c.PackageType == repo.Debian) {
		refs = append(refs, [2]string{"keyPair", c.KeyPair})
	}
	for _, f := range refs {
		field, ref := f[0], f[1]
		if ref == "" {
			continue
		}
		k, err := keys.Keypair(ctx, ref)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return badRequestf("Key pair '%s' does not exist", ref)
		case err != nil:
			return fmt.Errorf("repos: key pair %s: %w", ref, err)
		}
		if err := repo.ValidateKeyPair(&c, field, ref, string(k.Type)); err != nil {
			return badRequestf("%s", err.Error())
		}
	}
	return nil
}

// OwedReindex is the kind of work an update of stored to updated owes the
// repository, "" when it owes none. It is a reindex (format.KindReindex) for
// one that gives a Terraform repository the terraformType it lacked, so the
// files it stored before are indexed as that type says (decision 0040), and
// for one that changes the primary key pair of an npm local or federated
// repository, so every version is signed with the new pair, as 7.x reindexes
// a repository and signs all its packages when its ECDSA key is saved
// (decision 0034, "Signatures"). It is the index alone
// (format.KindAlpineIndex) for one that changes the include or exclude
// patterns of an Alpine local or federated repository, whose index leaves out
// what they reject (decision 0032, R3): its packages' properties do not change.
func OwedReindex(stored, updated repo.Config) string {
	derives := updated.Class == repo.Local || updated.Class == repo.Federated
	switch {
	case updated.PackageType == repo.NPM && derives &&
		stored.PrimaryKeyPairRef != updated.PrimaryKeyPairRef,
		updated.PackageType == repo.Terraform && stored.TerraformType == "" &&
			updated.TerraformType != "":
		return format.KindReindex
	case updated.PackageType == repo.Alpine && derives &&
		(!samePattern(stored.IncludesPattern, updated.IncludesPattern) ||
			!samePattern(stored.ExcludesPattern, updated.ExcludesPattern)):
		return format.KindAlpineIndex
	}
	return ""
}

// samePattern reports whether two pattern settings are equal, an unset one
// being the empty one.
func samePattern(a, b *string) bool { return deref(a) == deref(b) }

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// noProject is how the captured refusal names the project of a repository
// that belongs to none.
const noProject = "default"

// CheckEnvironments applies Artifactory's rule for a repository's
// environments (decision 0013). Every entry must be DEV, PROD or a global
// environment, and in a project it may also be one of the project's own
// environments, which are named "<projectKey>-<name>". In a project an empty
// list becomes DEV; outside one it stores none, so a repository gets a stage
// there only when it is given one. Names compare without regard to case and
// are stored in the environment's own spelling, because renaming or deleting
// an environment finds its repositories by that spelling.
//
// It reads the global and the project's environment names through projects,
// with ctx, so inside a store transaction the reads take part in it; an
// unknown project is refused before it can acquire a binding. An unknown
// name answers 400 "Undefined environment '<name>' in the project '<key>'",
// the key being "default" outside a project (captured, research 47); an
// error reading the names is wrapped as "repos: global environments: %w" or
// "repos: environments of project <key>: %w".
func CheckEnvironments(ctx context.Context, projects accessapi.Projects, c *repo.Config) error {
	label := c.ProjectKey
	if c.ProjectKey == "" {
		if len(c.Environments) == 0 {
			c.Environments = nil
			return nil
		}
		label = noProject
	} else {
		if err := projects.Exists(ctx, c.ProjectKey); errors.Is(err, kernel.ErrNotFound) {
			return badRequestf("Project '%s' does not exist", c.ProjectKey)
		} else if err != nil {
			return fmt.Errorf("repos: project %s: %w", c.ProjectKey, err)
		}
		if len(c.Environments) == 0 {
			c.Environments = []string{accessapi.EnvironmentDev}
		}
	}
	known, err := globalEnvironments(ctx, projects)
	if err != nil {
		return err
	}
	if c.ProjectKey != "" {
		scoped, err := projects.Environments(ctx, c.ProjectKey)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("repos: environments of project %s: %w", c.ProjectKey, err)
		}
		for _, name := range scoped {
			known = append(known, projectEnvironment(c.ProjectKey, name))
		}
	}
	out := make([]string, 0, len(c.Environments))
	for _, name := range c.Environments {
		i := slices.IndexFunc(known, func(k string) bool { return strings.EqualFold(k, name) })
		if i < 0 {
			return badRequestf("Undefined environment '%s' in the project '%s'", name, label)
		}
		if !slices.Contains(out, known[i]) {
			out = append(out, known[i])
		}
	}
	c.Environments = out
	return nil
}

// globalEnvironments is DEV, PROD and the custom global environments. A
// process without the projects port knows the two built-in ones alone.
func globalEnvironments(ctx context.Context, projects accessapi.Projects) ([]string, error) {
	known := slices.Clone(accessapi.BuiltinEnvironments)
	if projects == nil {
		return known, nil
	}
	global, err := projects.Environments(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("repos: global environments: %w", err)
	}
	return append(known, global...), nil
}

// LeaveProject prepares the update c of stored for CheckEnvironments when it
// takes the repository out of its project: the environments the repository
// had that are not global, the project's own, are dropped, since outside the
// project they name nothing, and the global ones stay. JFrog keeps an
// internal name in their place, a fault that is not copied. Any other update
// is left as it is, so a name the update itself adds is still checked.
func LeaveProject(ctx context.Context, projects accessapi.Projects, stored repo.Config, c *repo.Config) error {
	if stored.ProjectKey == "" || c.ProjectKey != "" || len(c.Environments) == 0 {
		return nil
	}
	global, err := globalEnvironments(ctx, projects)
	if err != nil {
		return err
	}
	had := func(name string) bool {
		return slices.ContainsFunc(stored.Environments, func(s string) bool { return strings.EqualFold(s, name) })
	}
	isGlobal := func(name string) bool {
		return slices.ContainsFunc(global, func(g string) bool { return strings.EqualFold(g, name) })
	}
	c.Environments = slices.DeleteFunc(slices.Clone(c.Environments), func(name string) bool {
		return had(name) && !isGlobal(name)
	})
	return nil
}

// projectEnvironment is the name a repository uses for a project
// environment: "<projectKey>-<name>", as JFrog names them (the platform
// provider's resource_project_environment). A stored name that already
// carries the prefix is used as it is.
func projectEnvironment(projectKey, name string) string {
	if strings.HasPrefix(strings.ToLower(name), strings.ToLower(projectKey)+"-") {
		return name
	}
	return projectKey + "-" + name
}

// Merge merges an update body into the stored configuration with
// Artifactory's rules: a field present replaces the stored value, a field
// left out keeps it, and null resets it to its default. The key, class and
// package type cannot change, nor can a field the package type takes only
// when the repository is created (repo.ValidateUpdate), nor can an AI Editor
// Extensions remote turn bypassHeadRequests off (repo.ValidateBypassHead).
// A key that differs from the stored one only in case is a change too: the
// store finds a repository by its exact key, so accepting the respelling
// would fail the write after validation (#472).
//
// A class or package type that differs only in case names the stored one,
// which keeps its spelling (#492): 6.20 reads a package type without regard
// to case (RepoType.fromType), and taking the respelling would store a type
// no class allows, which validation then refuses as "not allowed".
//
// A remote's merged URL gives up a user name and password written into it,
// as on create (moveURLCredentials).
func Merge(stored repo.Config, patch map[string]json.RawMessage) (repo.Config, error) {
	for field, current := range map[string]string{
		"key": stored.Key, "rclass": string(stored.Class), "packageType": string(stored.PackageType),
	} {
		raw, ok := patch[field]
		if !ok || artifactsapi.IsNull(raw) {
			delete(patch, field)
			continue
		}
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return stored, badRequestf("The repository %s cannot be changed", field)
		}
		// Empty is no key, class or package type, so it changes nothing; a
		// re-encoded config carries rclass this way when it was left out.
		if v == "" {
			delete(patch, field)
			continue
		}
		same := strings.EqualFold(v, current)
		if field == "key" {
			same = v == current
		}
		if !same {
			return stored, badRequestf("The repository %s cannot be changed", field)
		}
		// The stored value stays, in its own spelling.
		delete(patch, field)
	}
	base, err := json.Marshal(stored)
	if err != nil {
		return stored, fmt.Errorf("encode repository: %w", err)
	}
	doc := map[string]json.RawMessage{}
	if err := json.Unmarshal(base, &doc); err != nil {
		return stored, fmt.Errorf("decode repository: %w", err)
	}
	for field, raw := range patch {
		if artifactsapi.IsNull(raw) {
			delete(doc, field)
		} else {
			doc[field] = raw
		}
	}
	merged, err := json.Marshal(doc)
	if err != nil {
		return stored, fmt.Errorf("encode update: %w", err)
	}
	var out repo.Config
	if err := json.Unmarshal(merged, &out); err != nil {
		return stored, badRequestf("Invalid repository configuration: %s", err.Error())
	}
	repo.RestoreSecrets(stored, &out)
	// Before Defaults, which turns the field back on whatever was sent.
	if err := repo.ValidateBypassHead(&stored, &out); err != nil {
		return stored, badRequestf("%s", err.Error())
	}
	repo.Defaults(&out)
	// An update cannot choose a key, so the key rules would only refuse
	// names the server took for itself, such as artifactory-build-info.
	if err := repo.ValidateStored(&out); err != nil {
		return stored, badRequestf("%s", err.Error())
	}
	if err := repo.ValidateUpdate(&stored, &out); err != nil {
		return stored, badRequestf("%s", err.Error())
	}
	moveURLCredentials(&out)
	return out, nil
}

// Remove deletes key with its content, in one transaction: the items of the
// repository and, for a remote, its cache, the root records that hold their
// own properties, its package index, its place in the virtual repositories
// that list it, and its configuration. by is who deletes it. found is false
// when no configuration exists.
//
// While the trash can is on, the repository's own content moves to it under
// key, as a delete of its root does, and each file's entry keeps its blob
// reference until a restore takes it over or a purge releases it. A
// remote's cache is released for garbage collection, as the trash can holds
// only what was deleted from local repositories; so is everything while the
// trash can is off. The root's own properties stay with the trashed
// repository, apart from its items': 7.x fixed a restore of a deleted
// repository's root copying them onto what it restored (RTDEV-84660).
//
// The whole delete is one transaction, however large the repository, so a
// failure part of the way leaves it whole, its content where it was and the
// trash can as it was.
func Remove(ctx context.Context, st Store, key, by string) (int64, bool, error) {
	c, err := st.Repos().Get(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, true, fmt.Errorf("get repository: %w", err)
	}
	bin, err := trash.Settings(ctx, st)
	if err != nil {
		return 0, true, fmt.Errorf("delete repository %s: %w", key, err)
	}
	var files int64
	err = st.Tx(ctx, func(ctx context.Context) error {
		if c.Class == repo.Remote {
			if err := stageRawRepositoryDeletion(ctx, st, key, by); err != nil {
				return err
			}
		}
		caches := []bool{false}
		if c.Class == repo.Remote {
			caches = append(caches, true)
		}
		for _, cached := range caches {
			var held map[string]int64
			if bin.Enabled && !cached {
				kept, err := (&trash.Service{Store: st}).Keep(ctx, c, by)
				if err != nil {
					return fmt.Errorf("move content to the trash can: %w", err)
				}
				held = kept
			}
			res, err := st.Items().Delete(ctx, key, cached, "")
			if err != nil {
				return fmt.Errorf("delete content: %w", err)
			}
			for _, it := range res.Removed {
				if it.Folder {
					continue
				}
				if err := artifactevents.EmitArtifact(ctx, st, artifactsapi.ArtifactDeleted, it, nil, by, time.Now().UTC()); err != nil {
					return fmt.Errorf("stage repository deletion event: %w", err)
				}
			}
			files += res.Files
			if err := release(ctx, st, res.BlobRefs, held); err != nil {
				return err
			}
			// A content delete keeps the root's record, so it goes here: a
			// repository created later under the same key must not inherit
			// the old one's properties.
			if err := st.Items().DeleteRoot(ctx, key, cached); err != nil {
				return fmt.Errorf("delete root: %w", err)
			}
		}
		for {
			pkgs, _, err := st.Packages().List(ctx, key, kernel.Page{Limit: 100})
			if err != nil {
				return fmt.Errorf("list packages: %w", err)
			}
			if len(pkgs) == 0 {
				break
			}
			for _, p := range pkgs {
				if err := st.Packages().Delete(ctx, p.ID); err != nil {
					return fmt.Errorf("delete package %s: %w", p.Name, err)
				}
			}
		}
		including, err := st.Repos().Including(ctx, key)
		if err != nil {
			return fmt.Errorf("virtual repositories including %s: %w", key, err)
		}
		for _, vk := range including {
			v, err := st.Repos().Get(ctx, vk)
			if err != nil {
				return fmt.Errorf("get %s: %w", vk, err)
			}
			v.Repositories = slices.DeleteFunc(
				v.Repositories,
				func(m string) bool { return m == key },
			)
			if v.DefaultDeploymentRepo == key {
				v.DefaultDeploymentRepo = ""
			}
			if err := st.Repos().Update(ctx, v); err != nil {
				return fmt.Errorf("update %s: %w", vk, err)
			}
		}
		if err := st.Repos().Delete(ctx, key); err != nil {
			return fmt.Errorf("delete configuration: %w", err)
		}
		return nil
	})
	if err != nil {
		return files, true, fmt.Errorf("delete repository %s: %w", key, err)
	}
	return files, true, nil
}

// release drops the blob references a content delete removed that no trash
// entry took over (held, from trash.Keep), so each reference is either
// released here or held by exactly one entry. The listing Keep reads and
// the delete are separate statements, which a concurrent writer can come
// between on PostgreSQL's read committed. A file it added is deleted
// without an entry, and its reference is released here. A file it removed
// would leave an entry holding a reference the delete never removed, which
// purging the entry would release a second time, so that refuses the whole
// delete as artifactsapi.ErrChanged instead.
func release(ctx context.Context, st Store, removed, held map[string]int64) error {
	for sha, n := range held {
		if removed[sha] < n {
			return fmt.Errorf("%w: blob %s", artifactsapi.ErrChanged, sha)
		}
	}
	for sha, n := range removed {
		if n -= held[sha]; n == 0 {
			continue
		}
		if _, err := st.Blobs().Unref(ctx, sha, n); err != nil {
			return fmt.Errorf("release blob %s: %w", sha, err)
		}
	}
	return nil
}

func stageRawRepositoryDeletion(ctx context.Context, store Store, key, by string) error {
	raw, err := artifactevents.RawCache(ctx, store, key, "")
	if err != nil {
		return fmt.Errorf("capture repository cache deletion: %w", err)
	}
	now := time.Now().UTC()
	for _, entry := range raw {
		if err := artifactevents.EmitRawCache(ctx, store, artifactsapi.ArtifactDeleted, entry, by, now); err != nil {
			return fmt.Errorf("stage repository cache deletion: %w", err)
		}
	}
	return nil
}

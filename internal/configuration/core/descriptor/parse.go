package descriptor

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

// ErrInvalid is configapi.ErrInvalid, the same value, which every refusal of
// a descriptor wraps: errors.Is matches it under either name, and the
// refusal's message names the first problem.
var ErrInvalid = configapi.ErrInvalid

// Sections artifactweave applies. Any other top-level section is refused, so
// a pipeline never takes a 200 for settings that changed nothing.
const (
	SectionLocal        = "localRepositories"
	SectionRemote       = "remoteRepositories"
	SectionVirtual      = "virtualRepositories"
	SectionFederated    = "federatedRepositories"
	SectionProxies      = "proxies"
	SectionPropertySets = "propertySets"
	SectionLayouts      = "repoLayouts"
	SectionSecurity     = "security"
)

// repoSections maps the repository sections to their class, in the order
// they are applied: a virtual repository may list members created by the
// same patch.
var repoSections = []struct {
	name  string
	class repo.Class
}{
	{SectionLocal, repo.Local},
	{SectionRemote, repo.Remote},
	{SectionVirtual, repo.Virtual},
	{SectionFederated, repo.Federated},
}

// configSections are the named sections stored as configuration documents,
// with the fields each accepts and which of them are secrets (sealed at rest
// and never part of the stored document).
var configSections = []struct {
	name    string
	kind    configdoc.ConfigKind
	fields  []string
	secrets []string
}{
	{SectionProxies, configdoc.ConfigProxy, []string{
		"host", "port", "username", "password", "domain", "ntHost", "redirectedToHosts",
		"platformDefault", "services",
	}, []string{"password"}},
	{SectionPropertySets, configdoc.ConfigPropertySet, []string{"properties", "visible"}, nil},
	{SectionLayouts, configdoc.ConfigLayout, []string{
		"artifactPathPattern", "distinctiveDescriptorPathPattern", "descriptorPathPattern",
		"folderIntegrationRevisionRegExp", "fileIntegrationRevisionRegExp",
	}, nil},
}

// ownNames are the fields in which an entry repeats its own key: the
// artifactory_repository_layout resource sends name inside
// repoLayouts.<name> on every create and update. The key already is the
// name, so the field is checked and dropped rather than stored twice; a
// stored copy would make the same layout written with and without it
// compare as changed.
var ownNames = map[string]string{SectionLayouts: "name"}

// Patch is a parsed descriptor: the configapi.Plan that Parse returns
// through the Descriptor NewAPI binds, and that Apply takes.
type Patch struct {
	Repos   []RepoChange
	Configs []ConfigChange
	// AnonymousAccess, when present, updates the instance's anonymous access
	// switch. Permissions still determine which repositories it can read.
	AnonymousAccess *bool
	// LDAP are the security.ldapSettings connections, written through
	// access's LDAPSettings.
	LDAP []accessapi.LDAPChange
	// OAuth is the security.oauthSettings section, written through access's
	// OAuthSettings; nil when the document does not name it.
	OAuth *accessapi.OAuthChange
	// LDAPGroups are the security.ldapGroupSettings entries, written through
	// access's LDAPGroupSettings; LDAPGroupsCleared is the whole section set
	// to null, which deletes every group setting.
	LDAPGroups        []accessapi.LDAPGroupChange
	LDAPGroupsCleared bool
	// Crowd is security.crowdSettings, written through access's CrowdSettings;
	// nil when the document has no such section.
	Crowd *accessapi.CrowdChange
	// SAML is the security.samlSettings block, written through access's
	// SAMLSettings as the setting named Default.
	SAML []accessapi.SAMLChange
	// HTTPSSO is security.httpSsoSettings, written through access's
	// HTTPSSOSettings; nil when the document has none.
	HTTPSSO *accessapi.HTTPSSOChange
	// Security is hideUnauthorizedResources and the userLockPolicy and
	// passwordSettings blocks, written through access's SecurityPolicies.
	Security *SecurityChange
	// Storage is the gcConfig and trashcanConfig sections, written through
	// artifacts' StoragePolicies; nil when the document has neither.
	Storage *StorageChange
	// Changes is the number Artifactory reports as "<n> changes to config
	// merged successfully": every value in the document, whether or not it
	// differs from what is stored (see values).
	Changes int
}

// RepoChange is one entry of a repository section.
type RepoChange struct {
	Section string
	Class   repo.Class
	Key     string
	Delete  bool
	// Fields uses the JSON API's names, so updates go through the same
	// merge as the repositories API; a JSON null, which Parse lets through
	// only on a string field, clears it.
	Fields map[string]json.RawMessage
}

// ConfigChange is one entry of a proxies, propertySets or repoLayouts
// section.
type ConfigChange struct {
	Section string
	Kind    configdoc.ConfigKind
	Key     string
	Delete  bool
	// Fields are the descriptor's own names; a nil value removes the field,
	// or with keepNulls stores it as null.
	Fields  map[string]any
	secrets []string
	// keepNulls stores a cleared field as null, for a section whose reader
	// tells a cleared field from one never written.
	keepNulls bool
}

// Lookup resolves an environment variable, as os.LookupEnv does.
type Lookup func(name string) (string, bool)

// Parse reads a descriptor. String values of the form ${NAME} are resolved
// through env; an unset variable is an error rather than an empty value,
// which would silently clear a password.
func Parse(doc []byte, env Lookup) (*Patch, error) {
	var top map[string]any
	if err := yaml.Unmarshal(doc, &top); err != nil {
		return nil, fmt.Errorf("%w: not a yaml mapping: %w", ErrInvalid, err)
	}
	// Artifactory treats an empty document as "delete every repository".
	if len(top) == 0 {
		return nil, fmt.Errorf(
			"%w: the document is empty; delete entries one by one with a null value",
			ErrInvalid,
		)
	}
	if err := unapplied(top); err != nil {
		return nil, err
	}
	changes := values(top)
	resolved, err := resolveEnv(top, env)
	if err != nil {
		return nil, err
	}
	top, _ = resolved.(map[string]any)
	p := &Patch{Changes: changes}
	for _, rs := range repoSections {
		entries, err := section(top, rs.name)
		if err != nil {
			return nil, err
		}
		for _, key := range slices.Sorted(maps.Keys(entries)) {
			c, err := repoChange(rs.name, rs.class, key, entries[key])
			if err != nil {
				return nil, err
			}
			p.Repos = append(p.Repos, c)
		}
	}
	for _, cs := range configSections {
		entries, err := section(top, cs.name)
		if err != nil {
			return nil, err
		}
		for _, key := range slices.Sorted(maps.Keys(entries)) {
			c := ConfigChange{Section: cs.name, Kind: cs.kind, Key: key, secrets: cs.secrets}
			switch v := entries[key].(type) {
			case nil:
				c.Delete = true
			case map[string]any:
				if err := dropOwnName(cs.name, key, v); err != nil {
					return nil, err
				}
				if bad := unknown(v, cs.fields); bad != "" {
					return nil, fmt.Errorf(
						"%w: %s.%s: unknown field %s",
						ErrInvalid,
						cs.name,
						key,
						bad,
					)
				}
				c.Fields = v
			default:
				return nil, fmt.Errorf(
					"%w: %s.%s must be a mapping or null",
					ErrInvalid,
					cs.name,
					key,
				)
			}
			p.Configs = append(p.Configs, c)
		}
	}
	if err := parseDownloadRedirect(top, p); err != nil {
		return nil, err
	}
	if err := parseMailServer(top, p); err != nil {
		return nil, err
	}
	if err := parseBackups(top, p); err != nil {
		return nil, err
	}
	if err := parseSystemMessage(top, p); err != nil {
		return nil, err
	}
	if err := parseSecurity(top, p); err != nil {
		return nil, err
	}
	if err := parseStorage(top, p); err != nil {
		return nil, err
	}
	if err := parseQuota(top, p); err != nil {
		return nil, err
	}
	if err := parseURLBase(top, p); err != nil {
		return nil, err
	}
	return p, nil
}

// section returns the entries of a named section. A whole section set to
// null would delete everything in it; Artifactory has no such form, so it is
// refused rather than guessed at.
func section(top map[string]any, name string) (map[string]any, error) {
	v, ok := top[name]
	if !ok {
		return map[string]any{}, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf(
			"%w: %s must be a mapping of names to entries; to delete one, set it to null",
			ErrInvalid,
			name,
		)
	}
	return m, nil
}

// dropOwnName removes the field in which an entry names itself. A null
// passes, as a repository's key: null does. A different name is refused
// rather than read as a rename: the entry key is what the descriptor
// identifies the layout by, and nothing documents which of the two wins.
func dropOwnName(sectionName, key string, entry map[string]any) error {
	field, ok := ownNames[sectionName]
	if !ok {
		return nil
	}
	if v := entry[field]; v != nil && v != key {
		return fmt.Errorf(
			"%w: %s.%s: %s %v does not match the entry key",
			ErrInvalid,
			sectionName,
			key,
			field,
			v,
		)
	}
	delete(entry, field)
	return nil
}

func unknown(m map[string]any, allowed []string) string {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !slices.Contains(allowed, k) {
			return k
		}
	}
	return ""
}

// applied are the top-level sections Parse reads, in the order the refusal
// lists them.
var applied = []string{
	SectionLocal,
	SectionRemote,
	SectionVirtual,
	SectionFederated,
	SectionProxies,
	SectionPropertySets,
	SectionLayouts,
	SectionGC,
	SectionQuota,
	SectionTrashcan,
	SectionDownloadRedirect,
	SectionMailServer,
	SectionSecurity,
	SectionURLBase,
	SectionFederatedRepoURLBase,
	SectionBackups,
	SectionSystemMessage,
}

// unapplied refuses the sections artifactweave does not apply yet. They are
// checked before environment references are resolved, so the refusal names
// the section rather than a variable inside it. Their contents are never
// stored either: sections such as mailServer and security carry passwords,
// which must not reach the database unsealed.
func unapplied(top map[string]any) error {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(top)) {
		if !slices.Contains(applied, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	return fmt.Errorf(
		"%w: sections not supported: %s; the supported sections are %s",
		ErrInvalid,
		strings.Join(names, ", "),
		strings.Join(applied, ", "),
	)
}

// values counts a document as Artifactory's MapToDiffConverter
// (jfrog-annotation-processing) does for its "<n> changes" answer: one per
// scalar or null, descending into mappings and into each element of a list,
// so an empty mapping or list counts nothing.
func values(v any) int {
	switch t := v.(type) {
	case map[string]any:
		n := 0
		for _, e := range t {
			n += values(e)
		}
		return n
	case []any:
		n := 0
		for _, e := range t {
			n += values(e)
		}
		return n
	default:
		return 1
	}
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// resolveEnv replaces ${NAME} references in every string value (not in
// keys).
func resolveEnv(v any, env Lookup) (any, error) {
	switch t := v.(type) {
	case string:
		var missing string
		out := envRef.ReplaceAllStringFunc(t, func(ref string) string {
			name := envRef.FindStringSubmatch(ref)[1]
			val, ok := env(name)
			if !ok && missing == "" {
				missing = name
			}
			return val
		})
		if missing != "" {
			return nil, fmt.Errorf("%w: environment variable %s is not set", ErrInvalid, missing)
		}
		return out, nil
	case map[string]any:
		for k, e := range t {
			r, err := resolveEnv(e, env)
			if err != nil {
				return nil, err
			}
			t[k] = r
		}
		return t, nil
	case []any:
		for i, e := range t {
			r, err := resolveEnv(e, env)
			if err != nil {
				return nil, err
			}
			t[i] = r
		}
		return t, nil
	default:
		return v, nil
	}
}

// Renamed fields: the descriptor's spelling to the JSON API's. The JSON
// spelling is accepted too.
var renamed = map[string]string{
	"type":                     "packageType",
	"repoLayout":               "repoLayoutRef",
	"remoteRepoLayout":         "remoteRepoLayoutRef",
	"primaryKeyPairDescriptor": "primaryKeyPairRef",
}

// typeSpellings are the package types that the descriptor's type spells
// differently from the JSON API's packageType.
var typeSpellings = map[string]repo.PackageType{"terraformbe": repo.TerraformBackend}

// unstored marks a block field that no JSON API field holds. It is accepted,
// so that a descriptor written for Artifactory applies, and not stored.
const unstored = ""

// Blocks are the descriptor's nested groups of fields that the JSON API
// keeps flat: block sub-field to JSON field. A dotted name is a block nested
// in another.
var blocks = map[string]map[string]string{
	"xray":             {"enabled": "xrayIndex"},
	"downloadRedirect": {"enabled": "downloadRedirect"},
	"helm":             {"chartsBaseUrl": "chartsBaseUrl"},
	"nuget": {
		"feedContextPath": "feedContextPath", "downloadContextPath": "downloadContextPath",
		"v3FeedUrl": "v3FeedUrl", "symbolServerUrl": "symbolServerUrl",
	},
	"externalDependencies": {
		"enabled": "externalDependenciesEnabled", "patterns": "externalDependenciesPatterns",
		"remoteRepo": "externalDependenciesRemoteRepo",
	},
	"bower":     {"bowerRegistryUrl": "bowerRegistryUrl"},
	"cocoaPods": {"cocoaPodsSpecsRepoUrl": "podsSpecsRepoUrl"},
	// The repositories API reads a CocoaPods remote's Git provider from
	// vcsGitProvider (vcs.git here); nothing there holds this one.
	"cocoaPods.specRepoProvider": {"provider": unstored, "downloadUrl": unstored},
	"composer":                   {"composerRegistryUrl": "composerRegistryUrl"},
	"pypi": {
		"pyPIRegistryUrl": "pyPIRegistryUrl", "registryUrl": "pyPIRegistryUrl",
		"repositorySuffix": "pyPIRepositorySuffix", "pyPIRepositorySuffix": "pyPIRepositorySuffix",
	},
	"p2":                 {"urls": "p2Urls"},
	"virtualCacheConfig": {"virtualRetrievalCachePeriodSecs": "virtualRetrievalCachePeriodSecs"},
	"vcs":                {"type": "vcsType"},
	"vcs.git":            {"provider": "vcsGitProvider", "downloadUrl": "vcsGitDownloadUrl"},
}

// jsonFields are the JSON API's repository field names, which the
// descriptor also accepts as written, each with whether it holds a string.
// Only a string may be set to null ([D] "delete an existing element"). A
// fixed set of values such as checksumPolicyType counts as a string: the
// page names type, which is one, as the only string that may not be null.
// A field tagged descriptor:"-" is the JSON API's alone, so the descriptor
// refuses it as an unknown field: the legacy enable<Type>Support flags,
// which 7.161.26's repository descriptor (RepoBaseDescriptor) and its
// configuration XSD (artifactory.xsd) do not have (#1479).
var jsonFields = func() map[string]bool {
	out := map[string]bool{}
	t := reflect.TypeFor[repo.Config]()
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Tag.Get("descriptor") == "-" {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		kind := f.Type.Kind()
		if kind == reflect.Pointer {
			kind = f.Type.Elem().Kind()
		}
		out[name] = kind == reflect.String
	}
	return out
}()

func repoChange(sectionName string, class repo.Class, key string, v any) (RepoChange, error) {
	c := RepoChange{Section: sectionName, Class: class, Key: key}
	where := sectionName + "." + key
	switch entry := v.(type) {
	case nil:
		c.Delete = true
		return c, nil
	case map[string]any:
		fields := map[string]any{}
		for _, name := range slices.Sorted(maps.Keys(entry)) {
			if err := addField(fields, where, name, entry[name]); err != nil {
				return c, err
			}
		}
		if k, ok := fields["key"]; ok && k != nil && k != key {
			return c, fmt.Errorf(
				"%w: %s: key %v does not match the entry name",
				ErrInvalid,
				where,
				k,
			)
		}
		if rc, ok := fields["rclass"]; ok && rc != nil &&
			!strings.EqualFold(fmt.Sprint(rc), string(class)) {
			return c, fmt.Errorf(
				"%w: %s: rclass %v does not belong in %s",
				ErrInvalid,
				where,
				rc,
				sectionName,
			)
		}
		fields["key"], fields["rclass"] = key, string(class)
		c.Fields = map[string]json.RawMessage{}
		for name, val := range fields {
			raw, err := json.Marshal(val)
			if err != nil {
				return c, fmt.Errorf("%w: %s.%s: %w", ErrInvalid, where, name, err)
			}
			c.Fields[name] = raw
		}
		return c, nil
	default:
		return c, fmt.Errorf("%w: %s must be a mapping or null", ErrInvalid, where)
	}
}

// addField maps one descriptor field onto the JSON names in out.
func addField(out map[string]any, where, name string, v any) error {
	if sub, ok := blocks[name]; ok {
		_, isMap := v.(map[string]any)
		// downloadRedirect is a block in the descriptor and a flag in the
		// JSON API, so a value that is not a mapping is read as the flag.
		if _, isField := jsonFields[name]; isMap || !isField {
			return addBlock(out, where+"."+name, name, sub, v)
		}
	}
	to, ok := renamed[name]
	if !ok {
		if _, known := jsonFields[name]; !known {
			return fmt.Errorf("%w: %s: unknown field %s", ErrInvalid, where, name)
		}
		to = name
	}
	if s, ok := v.(string); ok && name == "type" {
		if t, ok := typeSpellings[s]; ok {
			v = string(t)
		}
	}
	return setField(out, where+"."+name, to, v)
}

// setField sets one JSON field. A null clears a string field; on any other
// field, and on the package type, it is refused rather than read as "reset
// to the default", which is what the JSON API makes of it.
func setField(out map[string]any, where, to string, v any) error {
	if v == nil && (to == "packageType" || !jsonFields[to]) {
		return nullRefused(where)
	}
	out[to] = v
	return nil
}

func nullRefused(where string) error {
	return fmt.Errorf(
		"%w: %s cannot be null; null clears only a string field other than type",
		ErrInvalid,
		where,
	)
}

// addBlock flattens a nested block. A block is not a string, so it cannot
// be null either.
func addBlock(out map[string]any, where, name string, sub map[string]string, v any) error {
	if v == nil {
		return nullRefused(where)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: %s must be a mapping", ErrInvalid, where)
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if nested, ok := blocks[name+"."+k]; ok {
			if err := addBlock(out, where+"."+k, name+"."+k, nested, m[k]); err != nil {
				return err
			}
			continue
		}
		to, ok := sub[k]
		switch {
		case !ok:
			return fmt.Errorf("%w: %s: unknown field %s", ErrInvalid, where, k)
		case to == unstored:
			continue
		}
		if err := setField(out, where+"."+k, to, m[k]); err != nil {
			return err
		}
	}
	return nil
}

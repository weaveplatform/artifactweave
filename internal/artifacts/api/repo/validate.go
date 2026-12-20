package repo

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrInvalid is the sentinel every validation failure wraps.
var ErrInvalid = errors.New("invalid repository configuration")

// FieldError reports one invalid field. Field is the JSON name so the error
// can be shown to API clients and Terraform users as they see the document.
type FieldError struct {
	Field   string
	Message string
}

// Error is the field's JSON name, a colon and the message: one entry of a
// ValidationError's text.
func (e FieldError) Error() string {
	return e.Field + ": " + e.Message
}

// ValidationError is the list of field errors Validate found. It unwraps to ErrInvalid.
type ValidationError []FieldError

// Error is ErrInvalid's text, a colon, then every field error in the order
// they were found, joined by "; ". The text is the message of the 400
// response a refused create or update gets.
func (es ValidationError) Error() string {
	parts := make([]string, len(es))
	for i, e := range es {
		parts[i] = e.Error()
	}
	return ErrInvalid.Error() + ": " + strings.Join(parts, "; ")
}

// Unwrap lets errors.Is(err, ErrInvalid) work on the list.
func (es ValidationError) Unwrap() error {
	return ErrInvalid
}

// MsgNoURL is 7.x's refusal of a remote repository saved without a URL, as
// JFrog's Terraform provider (12.11.14) quotes it for the AI Editor
// Extensions and JetBrains Plugins remotes; JFrog's create repository
// reference makes url mandatory for every remote. The text is not in the
// 7.161.26 OSS tree, so its status and envelope are [I].
const MsgNoURL = "No URL defined for remote repository"

// NoURLError is a remote repository whose only fault is that it has no URL.
// Its text is MsgNoURL alone, without ErrInvalid's prefix, so a client that
// matches 7.x's message finds it. It unwraps to ErrInvalid.
type NoURLError struct{}

// Error is MsgNoURL.
func (NoURLError) Error() string { return MsgNoURL }

// Unwrap lets errors.Is(err, ErrInvalid) work.
func (NoURLError) Unwrap() error { return ErrInvalid }

// noURL is the field error of a remote without a URL. Alone it becomes a
// NoURLError; among other faults it keeps its place in the list.
var noURL = FieldError{Field: "url", Message: MsgNoURL}

// cacheSuffix is reserved: Artifactory exposes a remote repository's cache
// under "<key>-cache" without it being a repository of its own, so a real
// repository with that suffix would be unaddressable.
const cacheSuffix = "-cache"

// ResolveKey maps a repository key as a client sent it to the stored key and
// whether it names that repository's cache: "maven-remote-cache" is the cache
// of "maven-remote". Validate refuses keys that end in the suffix, so the
// mapping is unambiguous. It is published here because access evaluates
// permission targets on the stored key and may not import the artifacts
// module's core.
func ResolveKey(key string) (stored string, cached bool) {
	if base, ok := strings.CutSuffix(key, cacheSuffix); ok && base != "" {
		return base, true
	}
	return key, false
}

// Validate checks the rules a create or full update must satisfy. It returns
// nil, a NoURLError when that is the only fault, or a ValidationError list;
// it does not apply defaults, so run Defaults first when validating a
// document that relies on them.
func Validate(c *Config) error {
	return validate(c, true)
}

// ValidateStored is Validate for an update, which keeps the stored key: it
// skips the key rules, which that key met when a client created it or which
// the server set aside when it created the repository under a name they
// reserve. Server-owned global and project build-info repositories also keep
// their package type, buildinfo, which only the federated class allows a
// client to choose.
func ValidateStored(c *Config) error {
	return validate(c, false)
}

// buildInfoKey is the key of the build-info repository the server seeds.
// It must match BuildInfoRepository in internal/access/api, which this
// package may not import (a module's api imports only the kernel,
// platform/outbox and its own api); internal/artifacts/core/repos tests the
// two agree.
const buildInfoKey = "artifactory-build-info"

//nolint:gocyclo // One pass applies every independent field rule, so a client sees all its errors at once.
func validate(c *Config, keyRules bool) error {
	var errs ValidationError
	add := func(field, msg string) { errs = append(errs, FieldError{Field: field, Message: msg}) }

	if keyRules {
		validateKey(c, add)
	}
	class := c.Class
	switch class {
	case Local, Remote, Virtual, Federated:
	case "":
		add("rclass", "is required")
	default:
		add("rclass", fmt.Sprintf("%q is not one of local, remote, virtual, federated", class))
	}
	// These fields are scoped to classes: terraformType names a local or
	// federated registry (the Terraform provider's federated Terraform
	// resource sends it), proxy settings exist only where an outbound
	// connection does (research 15, section 5). Accepting them elsewhere
	// would let a config round-trip through artifactweave that Artifactory
	// itself rejects.
	if c.TerraformType != "" && (class == Remote || class == Virtual) {
		add("terraformType", "is only valid on a local or federated repository")
	}
	// The value arrives upper-cased (TerraformType.UnmarshalJSON), so the
	// message echoes it as it would be stored.
	if c.TerraformType != "" && c.TerraformType != TerraformModule &&
		c.TerraformType != TerraformProvider {
		add("terraformType", fmt.Sprintf("%q is not one of %s, %s",
			c.TerraformType, TerraformModule, TerraformProvider))
	}
	if c.PackageType == VCS {
		switch c.VCSGitProvider {
		case "", GitHub, GitHubEnterprise, GitLab, Bitbucket, Stash, OldStash:
		case CustomVCS:
			if c.VCSGitDownloadURL == "" {
				add("vcsGitDownloadUrl", "is required for a custom VCS Git provider")
			}
		case ArtifactoryVCS:
			if c.ProjectScoped() {
				// The provider reads the shared repository on this server,
				// which names it by upstreamRepoKey, not by a URL (#487).
				break
			}
			u, err := url.Parse(c.URL)
			if err != nil || u == nil {
				add("url", "must be an Artifactory VCS API repository URL")
				break
			}
			_, key, ok := strings.Cut(strings.TrimSuffix(u.Path, "/"), "/api/vcs/")
			if !ok || key == "" || len(key) > 128 || strings.HasPrefix(key, ".") ||
				strings.HasSuffix(key, ".") || strings.IndexFunc(key, func(r rune) bool {
				return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' &&
					r != '.'
			}) >= 0 || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(u.EscapedPath(), "%") {
				add("url", "must end in /api/vcs/<peer-repository> for an Artifactory VCS provider")
			}
		default:
			add(
				"vcsGitProvider",
				fmt.Sprintf("%q is not a supported VCS Git provider", c.VCSGitProvider),
			)
		}
	}
	if (c.Proxy != "" || c.DisableProxy != nil) && (class == Local || class == Virtual) {
		add("proxy", "is only valid on remote and federated repositories")
	}
	if len(c.P2ChildOrigins) > 0 {
		//nolint:gocritic // In a switch, the origin loop's break would read as leaving the switch.
		if class != Remote || c.PackageType != P2 {
			add("p2ChildOrigins", "is only valid on a remote P2 repository")
		} else if len(c.P2ChildOrigins) > 16 {
			add("p2ChildOrigins", "allows at most 16 origins")
		} else {
			seen := make(map[string]bool, len(c.P2ChildOrigins))
			for _, raw := range c.P2ChildOrigins {
				u, err := url.Parse(raw)
				if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
					(u.Scheme != "http" && u.Scheme != "https") ||
					(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" ||
					strings.ContainsAny(raw, "\\\r\n") || seen[strings.ToLower(raw)] {
					add(
						"p2ChildOrigins",
						"must contain distinct HTTP(S) origins without paths, queries, credentials or fragments",
					)
					break
				}
				seen[strings.ToLower(raw)] = true
			}
		}
	}
	// Project deletion unassigns repositories without destroying their contents,
	// so a retained build-info repository can no longer depend on ProjectKey.
	// Creation still rejects a local buildinfo and Merge forbids changing a
	// stored type.
	projectBuildInfo := strings.HasSuffix(c.Key, "-build-info") && len(c.Key) > len("-build-info")
	storedBuildInfo := !keyRules && class == Local && c.PackageType == BuildInfo &&
		(c.Key == buildInfoKey || projectBuildInfo)
	if c.PackageType != "" && class != "" && !storedBuildInfo {
		if allowed := AllowedPackageTypes(
			class,
		); allowed != nil &&
			!slices.Contains(allowed, c.PackageType) {
			add(
				"packageType",
				fmt.Sprintf("%q is not allowed for a %s repository", c.PackageType, class),
			)
		}
	}
	// A project's repository without environments is valid: Artifactory
	// assigns DEV, and repos.CheckEnvironments applies that default on every
	// write path (decision 0013).
	if class == Remote {
		// No package type has a default URL over REST: 7.161.26 keeps its
		// per-type registry URLs (RepoConfigDefaultValues.DefaultUrl) for
		// the UI and onboarding, and the provider finds a create of two of
		// those types without one refused. A project-scoped remote needs
		// upstreamRepoKey instead (createrepository.md); the wording of
		// its refusal is [I].
		switch {
		case c.ProjectScoped():
			if c.UpstreamRepoKey == "" {
				add("upstreamRepoKey", "is mandatory when projectScopedReadUpstream is true")
			}
		case c.URL == "":
			errs = append(errs, noURL)
		}
		validateRetrievalPeriod(c, add)
	} else if c.ProjectScopedReadUpstream != nil && *c.ProjectScopedReadUpstream {
		add("projectScopedReadUpstream", "is only valid on a remote repository")
	}
	// A virtual repository's members and defaultDeploymentRepo are checked
	// by repos.CheckMembers, which needs the stored configuration and the
	// other repositories: 7.x refuses a deployment repository outside the
	// members only on a create or when the deployment repository changes.
	if class == Federated {
		validateMembers(c, add)
	}
	validateNumbers(c, add)
	switch {
	case errs == nil:
		return nil
	case len(errs) == 1 && errs[0] == noURL:
		return NoURLError{}
	}
	return errs
}

// ValidateKeyPair checks that a key pair a repository's field
// (primaryKeyPairRef or secondaryKeyPairRef) names, called name, of type
// pairType, is one the repository can use. Alpine indexes require RSA;
// Debian Release metadata and local or federated Terraform PROVIDER
// repositories require GPG signing keys.
func ValidateKeyPair(c *Config, field, name, pairType string) error {
	if c.PackageType == Nix && pairType != "Ed25519" {
		return ValidationError{
			{
				Field: field,
				Message: fmt.Sprintf(
					"names the %s key pair '%s', but Nix signing requires Ed25519",
					pairType,
					name,
				),
			},
		}
	}
	if c.PackageType == RPM && (c.Class == Local || c.Class == Federated || c.Class == Virtual) &&
		!strings.EqualFold(pairType, "GPG") {
		return ValidationError{{Field: field, Message: fmt.Sprintf(
			"names the %s key pair '%s', but RPM metadata signing requires GPG",
			pairType, name)}}
	}
	if c.PackageType == Alpine &&
		(c.Class == Local || c.Class == Federated || c.Class == Virtual) &&
		!strings.EqualFold(pairType, "RSA") {
		return ValidationError{{Field: field, Message: fmt.Sprintf(
			"names the %s key pair '%s', but an Alpine repository signs APKINDEX with RSA only",
			pairType, name,
		)}}
	}
	if c.PackageType == Hex && (c.Class == Local || c.Class == Remote || c.Class == Virtual) &&
		!strings.EqualFold(pairType, "RSA") {
		return ValidationError{{Field: field, Message: fmt.Sprintf(
			"names the %s key pair '%s', but Hex registry metadata signing requires RSA",
			pairType, name,
		)}}
	}
	if c.PackageType == Debian && c.Class == Virtual && field == "keyPair" &&
		!strings.EqualFold(pairType, "GPG") {
		return ValidationError{{Field: field, Message: fmt.Sprintf(
			"names the %s key pair '%s', but Debian virtual metadata signing requires GPG",
			pairType, name,
		)}}
	}
	if c.Class != Local && c.Class != Federated || strings.EqualFold(pairType, "GPG") {
		return nil
	}
	switch {
	case c.PackageType == Debian:
		return ValidationError{{Field: field, Message: fmt.Sprintf(
			"names the %s key pair '%s', but Debian metadata signing requires GPG",
			pairType, name)}}
	case c.PackageType == Terraform && c.TerraformType == TerraformProvider:
		return ValidationError{{Field: field, Message: fmt.Sprintf(
			"names the %s key pair '%s', but a %s Terraform repository takes GPG key pairs only",
			pairType, name, TerraformProvider)}}
	default:
		return nil
	}
}

// mavenGroup is the package types 7.x counts as one type in a virtual
// repository: RepoType.MAVEN_GROUP, which 7.161.26's
// VirtualRepoConfigChangeInterceptor and isVirtualCanContainRepoWithType
// both check membership by.
var mavenGroup = []PackageType{Maven, Gradle, Ivy, SBT, P2}

// InMavenGroup reports whether t is in RepoType.MAVEN_GROUP, which 7.x
// also checks to hide Maven index paths from a virtual repository's
// browsing (RepositoryBrowsingServiceImpl.virtualRepoAccepts).
func InMavenGroup(t PackageType) bool { return slices.Contains(mavenGroup, t) }

// ociGroup is the pair VirtualRepoConfigChangeInterceptor.isHelmOciGroup
// lets share a virtual repository, either way round. Docker is not in it.
var ociGroup = []PackageType{OCI, HelmOCI}

// AcceptsMember reports whether a virtual repository of package type
// virtual may list a member of package type member, as 7.161.26's
// VirtualRepoConfigChangeInterceptor decides: a generic virtual repository
// aggregates any type, the Maven group and the OCI pair each count as one
// type, and every other type takes only its own.
//
// A P2 virtual repository also takes a Generic member, which the
// interceptor would refuse: JFrog's P2 page computes P2 metadata for
// packages "hosted in Artifactory's local Maven or Generic repositories",
// and 7.x's UI validator (RepoConfigValidator.filterByType) lets a P2
// virtual repository aggregate any type. repos.CheckMembers restricts a P2
// virtual repository's members of another type to local repositories.
func AcceptsMember(virtual, member PackageType) bool {
	switch {
	case virtual == Generic, virtual == member, virtual == P2 && member == Generic:
		return true
	case slices.Contains(mavenGroup, virtual):
		return slices.Contains(mavenGroup, member)
	case slices.Contains(ociGroup, virtual):
		return slices.Contains(ociGroup, member)
	}
	return false
}

// Repository key limits by class, from JFrog's "Repository Naming Rules and
// Limitations". A remote's 58 leaves room for the "-cache" suffix its cache is
// addressed by; 63 for registry keys is the longest DNS label, since a Docker
// key can be a host name under the subdomain method.
const (
	maxKeyLength         = 64
	maxRemoteKeyLength   = 58
	maxRegistryKeyLength = 63
)

// keyForbidden is the union of the characters JFrog's naming rules forbid
// (/ \ : | ? * " < >) and those the Terraform provider's repo_key validator
// refuses. The two do not conflict: the class pages forbid "special
// characters" in general, the provider spells them out, and only the double
// quote is missing from its list. Spaces are refused as white space of any
// kind.
const keyForbidden = `!@#$%^&*()+={}[]:;<>,/?~` + "`" + `|\"`

// reservedKeys are the names JFrog reserves for repositories Artifactory
// creates itself. Its list capitalises some as list items (Auto-trashcan)
// where the repository is lower case (auto-trashcan), and keys are unique
// without regard to case, so they match without case.
var reservedKeys = []string{
	".", "..", "&",
	"jfrog-usage-logs", "jfrog-billing-logs", "jfrog-logs",
	buildInfoKey, "artifactory-pipe-info", "auto-trashcan",
	"jfrog-support-bundle", "_intransit", "artifactory-edge-uploads", "release-bundles",
}

// reservedKeyPrefixes begin the keys JFrog keeps for its system repositories.
// They match without case, as reservedKeys do.
var reservedKeyPrefixes = []string{"jfrog-system-reserved", "jfrog-artifactory-system"}

// registryTypes are the package types whose key names images, as a host name
// under the subdomain method or a path component under the repository path,
// where neither upper case nor an underscore is valid.
var registryTypes = []PackageType{Docker, OCI, HelmOCI}

// validateKey applies JFrog's repository key rules to a key a client chose,
// reporting the first rule it breaks. A leading digit is allowed: Artifactory
// has accepted one since 7.53.1 (RTFACT-27514), although the class pages
// still say a key cannot begin with a number.
func validateKey(c *Config, add func(field, msg string)) {
	key := c.Key
	if key == "" {
		add("key", "is required")
		return
	}
	if msg := keyLength(c); msg != "" {
		add("key", msg)
		return
	}
	if i := strings.IndexFunc(key, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(keyForbidden, r)
	}); i >= 0 {
		r, _ := utf8.DecodeRuneInString(key[i:])
		add(
			"key",
			fmt.Sprintf("must not contain %q: spaces and %s are not allowed", r, keyForbidden),
		)
		return
	}
	lower := strings.ToLower(key)
	if slices.Contains(reservedKeys, lower) {
		add("key", fmt.Sprintf("%q is a reserved repository key", key))
		return
	}
	for _, p := range reservedKeyPrefixes {
		if strings.HasPrefix(lower, p) {
			add("key", fmt.Sprintf("must not start with %s, which is reserved", p))
			return
		}
	}
	if strings.HasSuffix(key, cacheSuffix) {
		add("key", "must not end in -cache, which is reserved for remote repository caches")
		return
	}
	if slices.Contains(registryTypes, c.PackageType) &&
		strings.IndexFunc(key, func(r rune) bool { return r == '_' || unicode.IsUpper(r) }) >= 0 {
		add("key", fmt.Sprintf(
			"must be lower case without an underscore for package type %s",
			c.PackageType))
	}
}

// keyLength returns why the key is too long for its class, or "". Length is
// counted in characters, as the documentation states it.
func keyLength(c *Config) string {
	n := utf8.RuneCountInString(c.Key)
	switch {
	case c.Class == Remote && n > maxRemoteKeyLength:
		return fmt.Sprintf(
			"must be at most %d characters in a remote repository",
			maxRemoteKeyLength,
		)
	case (c.Class == Local || c.Class == Federated) &&
		slices.Contains(registryTypes, c.PackageType) && n > maxRegistryKeyLength:
		return fmt.Sprintf("must be at most %d characters in a %s %s repository",
			maxRegistryKeyLength, c.Class, c.PackageType)
	case n > maxKeyLength:
		return fmt.Sprintf("must be at most %d characters", maxKeyLength)
	}
	return ""
}

// validateRetrievalPeriod applies the minimum metadata retrieval cache
// period of a remote repository: 30 seconds, except on a smart remote
// repository (contentSynchronisation enabled, which the Terraform provider
// documents as proxying another Artifactory instance), and 14,400 seconds on
// a NuGet remote of chocolatey.org. It checks the stored value on every
// update too: JFrog's page keeps an existing shorter period only "until you
// edit" the repository. A negative period is left to validateNumbers.
func validateRetrievalPeriod(c *Config, add func(field, msg string)) {
	p := c.RetrievalCachePeriodSecs
	if p == nil || *p < 0 {
		return
	}
	minimum := MinRetrievalCachePeriodSecs
	switch {
	case c.PackageType == NuGet && chocolatey(c.URL):
		minimum = MinChocolateyRetrievalCachePeriodSecs
	case c.ContentSynchronisation != nil && c.ContentSynchronisation.Enabled:
		return
	}
	if *p < minimum {
		add("retrievalCachePeriodSecs", fmt.Sprintf("must be at least %d seconds", minimum))
	}
}

// chocolatey reports whether rawURL is on chocolatey.org or a host under it,
// such as community.chocolatey.org, which JFrog's page names. Whether 7.x
// matches the other hosts under chocolatey.org is [I].
func chocolatey(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "chocolatey.org" || strings.HasSuffix(host, ".chocolatey.org")
}

// validateNumbers rejects negative durations and counts. Zero is meaningful
// (unlimited or disabled) for every one of these fields, so only the sign is
// checked; a remote's retrievalCachePeriodSecs also has a minimum
// (validateRetrievalPeriod).
func validateNumbers(c *Config, add func(field, msg string)) {
	fields := []struct {
		name string
		v    *int
	}{
		{"maxUniqueSnapshots", c.MaxUniqueSnapshots},
		{"maxUniqueTags", c.MaxUniqueTags},
		{"dockerTagRetention", c.DockerTagRetention},
		{"yumRootDepth", c.YumRootDepth},
		{"socketTimeoutMillis", c.SocketTimeoutMillis},
		{"retrievalCachePeriodSecs", c.RetrievalCachePeriodSecs},
		{"missedRetrievalCachePeriodSecs", c.MissedRetrievalCachePeriodSecs},
		{"metadataRetrievalTimeoutSecs", c.MetadataRetrievalTimeoutSecs},
		{"assumedOfflinePeriodSecs", c.AssumedOfflinePeriodSecs},
		{"unusedArtifactsCleanupPeriodHours", c.UnusedArtifactsCleanupPeriodHours},
		{"virtualRetrievalCachePeriodSecs", c.VirtualRetrievalCachePeriodSecs},
		{"signedUrlTtl", c.SignedURLTTL},
		{"xrayDataTtl", c.XrayDataTTL},
	}
	for _, f := range fields {
		if f.v != nil && *f.v < 0 {
			add(f.name, "must not be negative")
		}
	}
}

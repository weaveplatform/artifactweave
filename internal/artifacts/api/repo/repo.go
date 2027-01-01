package repo

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Class is the repository class carried in the rclass field.
type Class string

// Repository classes. Listing endpoints echo them upper-case under "type".
const (
	Local     Class = "local"
	Remote    Class = "remote"
	Virtual   Class = "virtual"
	Federated Class = "federated"
)

// PackageType is the ecosystem a repository serves.
type PackageType string

// Package types, in the order JFrog's JSON documentation lists them, then
// the types that page does not list. VCS exists only for remote
// repositories, P2 for remote and virtual ones.
const (
	Alpine           PackageType = "alpine"
	Cargo            PackageType = "cargo"
	Composer         PackageType = "composer"
	Bower            PackageType = "bower"
	Chef             PackageType = "chef"
	CocoaPods        PackageType = "cocoapods"
	Conan            PackageType = "conan"
	Conda            PackageType = "conda"
	Cran             PackageType = "cran"
	Debian           PackageType = "debian"
	Docker           PackageType = "docker"
	Helm             PackageType = "helm"
	HelmOCI          PackageType = "helmoci"
	HuggingFaceML    PackageType = "huggingfaceml"
	Gems             PackageType = "gems"
	GitLFS           PackageType = "gitlfs"
	Go               PackageType = "go"
	Gradle           PackageType = "gradle"
	Ivy              PackageType = "ivy"
	Maven            PackageType = "maven"
	NPM              PackageType = "npm"
	NuGet            PackageType = "nuget"
	OCI              PackageType = "oci"
	Opkg             PackageType = "opkg"
	Pub              PackageType = "pub"
	Puppet           PackageType = "puppet"
	PyPI             PackageType = "pypi"
	RPM              PackageType = "rpm"
	SBT              PackageType = "sbt"
	Swift            PackageType = "swift"
	Terraform        PackageType = "terraform"
	TerraformBackend PackageType = "terraformbackend"
	Vagrant          PackageType = "vagrant"
	Ansible          PackageType = "ansible"
	BazelModules     PackageType = "bazelmodules"
	Generic          PackageType = "generic"
	VCS              PackageType = "vcs"
	P2               PackageType = "p2"
	Hex              PackageType = "hex"
	Nix              PackageType = "nix"
	MachineLearning  PackageType = "machinelearning"
	// AIEditorExtensions and JetBrainsPlugins proxy IDE marketplaces and
	// exist only for remote repositories.
	AIEditorExtensions PackageType = "aieditorextensions"
	JetBrainsPlugins   PackageType = "jetbrainsplugins"
	LuaRocks           PackageType = "luarocks"
	NIMModel           PackageType = "nimmodel"
	Skills             PackageType = "skills"
	AgentPlugins       PackageType = "agentplugins"
	AgentPackages      PackageType = "agentpackages"
	// ReleaseBundles is the type of the repositories that store release
	// bundles, local and federated only, as the Terraform provider's map
	// offers it. No package handler serves it yet.
	ReleaseBundles PackageType = "releasebundles"
	// BuildInfo is the type of the built-in artifactory-build-info
	// repository and of each project's <project>-build-info. Only the
	// federated class allows it, so the repositories API cannot create a
	// local one; an update of a stored one keeps it (ValidateStored).
	BuildInfo PackageType = "buildinfo"
	// Distribution is the type 7.x gives a create that sends
	// enableDistRepoSupport and no packageType (Defaults). It is in no
	// AllowedPackageTypes list, so such a create answers 400.
	Distribution PackageType = "distribution"
)

// ChecksumPolicy governs client-supplied checksums on local repositories.
type ChecksumPolicy string

// Checksum policies.
const (
	ClientChecksums          ChecksumPolicy = "client-checksums"
	ServerGeneratedChecksums ChecksumPolicy = "server-generated-checksums"
)

// RemoteChecksumPolicy governs checksums fetched from an upstream.
type RemoteChecksumPolicy string

// Remote checksum policies.
const (
	GenerateIfAbsent  RemoteChecksumPolicy = "generate-if-absent"
	Fail              RemoteChecksumPolicy = "fail"
	IgnoreAndGenerate RemoteChecksumPolicy = "ignore-and-generate"
	PassThru          RemoteChecksumPolicy = "pass-thru"
)

// SnapshotVersionBehavior decides how Maven snapshot file names are stored.
type SnapshotVersionBehavior string

// Snapshot version behaviours.
const (
	Unique    SnapshotVersionBehavior = "unique"
	NonUnique SnapshotVersionBehavior = "non-unique"
	Deployer  SnapshotVersionBehavior = "deployer"
)

// PomCleanupPolicy is the virtual repository POM repository-reference policy.
type PomCleanupPolicy string

// POM cleanup policies.
const (
	DiscardActiveReference PomCleanupPolicy = "discard_active_reference"
	DiscardAnyReference    PomCleanupPolicy = "discard_any_reference"
	Nothing                PomCleanupPolicy = "nothing"
)

// DockerAPIVersion is the Docker registry API version a repository speaks.
type DockerAPIVersion string

// Docker API versions. V1 is legacy and only accepted for compatibility.
const (
	DockerV1 DockerAPIVersion = "V1"
	DockerV2 DockerAPIVersion = "V2"
)

// TerraformType distinguishes module and provider registries.
type TerraformType string

// Terraform repository types.
const (
	TerraformModule   TerraformType = "MODULE"
	TerraformProvider TerraformType = "PROVIDER"
)

// UnmarshalJSON accepts any case because JFrog's own Terraform provider sends
// "module" and "provider" while the documentation and the server use upper case.
func (t *TerraformType) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("terraformType: %w", err)
	}
	*t = TerraformType(strings.ToUpper(s))
	return nil
}

// VCSGitProvider names the Git hosting flavour of a VCS remote.
type VCSGitProvider string

// VCS Git providers.
const (
	GitHub           VCSGitProvider = "GITHUB"
	GitHubEnterprise VCSGitProvider = "GITHUBENTERPRISE"
	GitLab           VCSGitProvider = "GITLAB"
	Bitbucket        VCSGitProvider = "BITBUCKET"
	OldStash         VCSGitProvider = "OLDSTASH"
	Stash            VCSGitProvider = "STASH"
	ArtifactoryVCS   VCSGitProvider = "ARTIFACTORY"
	CustomVCS        VCSGitProvider = "CUSTOM"
)

// CustomHTTPHeader is one entry of a remote repository's customHttpHeaders.
type CustomHTTPHeader struct {
	Name      string `json:"name"`
	Value     string `json:"value"`
	Sensitive bool   `json:"sensitive"`
}

// ContentSynchronisation configures a smart remote repository.
type ContentSynchronisation struct {
	Enabled    bool               `json:"enabled"`
	Statistics *EnabledFlag       `json:"statistics,omitempty"`
	Properties *EnabledFlag       `json:"properties,omitempty"`
	Source     *ContentSyncSource `json:"source,omitempty"`
}

// EnabledFlag is a nested {"enabled": bool} object.
type EnabledFlag struct {
	Enabled bool `json:"enabled"`
}

// ContentSyncSource is the source section of contentSynchronisation.
type ContentSyncSource struct {
	OriginAbsenceDetection bool `json:"originAbsenceDetection"`
}

// Member is one federated repository member. enabled is a FlexBool because
// JFrog documents it as a string; nil means the caller did not say, and
// Defaults turns that into true. mode is left out when the caller did not
// send it, which means bidirectional, as 7.161.26's
// FederatedMemberConfiguration leaves it null.
type Member struct {
	URL     string     `json:"url"`
	Mode    MemberMode `json:"mode,omitempty"`
	Enabled *FlexBool  `json:"enabled,omitempty"`
}

// Config is the repository configuration document. Optional scalars are
// pointers so that "not supplied" is distinguishable from the zero value: an
// update is partial, and Defaults fills only what the caller left nil.
//
// description and notes have no omitempty: every read, the non-admin view
// included, carries them as "" when unset, as Artifactory's reads do, and
// stored documents carry them too. The non-admin view (Public) always shows
// notes as "". An update encoded from a Config therefore sets both, so a
// caller that means to leave them alone sends its own JSON without them.
type Config struct {
	// Common
	Key                 string      `json:"key"`
	Class               Class       `json:"rclass"`
	PackageType         PackageType `json:"packageType,omitempty"`
	ProjectKey          string      `json:"projectKey,omitempty"`
	Environments        []string    `json:"environments,omitempty"`
	Description         string      `json:"description"`
	Notes               string      `json:"notes"`
	IncludesPattern     *string     `json:"includesPattern,omitempty"`
	ExcludesPattern     *string     `json:"excludesPattern,omitempty"`
	RepoLayoutRef       string      `json:"repoLayoutRef,omitempty"`
	BlackedOut          *bool       `json:"blackedOut,omitempty"`
	XrayIndex           *bool       `json:"xrayIndex,omitempty"`
	PropertySets        []string    `json:"propertySets,omitempty"`
	PriorityResolution  *FlexBool   `json:"priorityResolution,omitempty"`
	DownloadRedirect    *FlexBool   `json:"downloadRedirect,omitempty"`
	CDNRedirect         *FlexBool   `json:"cdnRedirect,omitempty"`
	PrimaryKeyPairRef   string      `json:"primaryKeyPairRef,omitempty"`
	SecondaryKeyPairRef string      `json:"secondaryKeyPairRef,omitempty"`
	SignedURLTTL        *int        `json:"signedUrlTtl,omitempty"`
	XrayDataTTL         *int        `json:"xrayDataTtl,omitempty"`
	// GridTopologyID links the repository to a Grid topology ([S]
	// artifactory.xsd:730-736, on every repository type). While one links
	// it, the topology cannot be deleted (decision 0025); a federated
	// repository taking its members from the topology is P14 TOPO-06.
	GridTopologyID string `json:"gridTopologyId,omitempty"`

	// Local and federated
	ChecksumPolicyType              ChecksumPolicy          `json:"checksumPolicyType,omitempty"`
	HandleReleases                  *bool                   `json:"handleReleases,omitempty"`
	HandleSnapshots                 *bool                   `json:"handleSnapshots,omitempty"`
	MaxUniqueSnapshots              *int                    `json:"maxUniqueSnapshots,omitempty"`
	SnapshotVersionBehavior         SnapshotVersionBehavior `json:"snapshotVersionBehavior,omitempty"`
	SuppressPomConsistencyChecks    *bool                   `json:"suppressPomConsistencyChecks,omitempty"`
	MaxUniqueTags                   *int                    `json:"maxUniqueTags,omitempty"`
	DockerTagRetention              *int                    `json:"dockerTagRetention,omitempty"`
	DockerAPIVersion                DockerAPIVersion        `json:"dockerApiVersion,omitempty"`
	BlockPushingSchema1             *FlexBool               `json:"blockPushingSchema1,omitempty"`
	ArchiveBrowsingEnabled          *bool                   `json:"archiveBrowsingEnabled,omitempty"`
	EnableFileListsIndexing         *FlexBool               `json:"enableFileListsIndexing,omitempty"`
	OptionalIndexCompressionFormats []string                `json:"optionalIndexCompressionFormats,omitempty"`
	DebianTrivialLayout             *bool                   `json:"debianTrivialLayout,omitempty"`
	DdebSupported                   *bool                   `json:"ddebSupported,omitempty"`
	CalculateYumMetadata            *bool                   `json:"calculateYumMetadata,omitempty"`
	YumRootDepth                    *int                    `json:"yumRootDepth,omitempty"`
	YumGroupFileNames               string                  `json:"yumGroupFileNames,omitempty"`
	TerraformType                   TerraformType           `json:"terraformType,omitempty"`
	EncryptStates                   *bool                   `json:"encryptStates,omitempty"`
	ForceNugetAuthentication        *bool                   `json:"forceNugetAuthentication,omitempty"`
	ForceP2Authentication           *bool                   `json:"forceP2Authentication,omitempty"`
	ForceConanAuthentication        *bool                   `json:"forceConanAuthentication,omitempty"`
	ForceMetadataNameVersion        *bool                   `json:"forceMetadataNameVersion,omitempty"`
	ForceNonDuplicateChart          *bool                   `json:"forceNonDuplicateChart,omitempty"`
	EnableComposerV1Indexing        *bool                   `json:"enableComposerV1Indexing,omitempty"`
	Members                         []Member                `json:"members,omitempty"`

	// Settings of 7.161.26's read model that its configuration XSD
	// (artifactory.xsd) does not hold, so the YAML descriptor refuses them
	// (descriptor:"-"). Each is accepted and stored; nothing acts on it.
	EnableNormalizedVersion *bool `json:"enableNormalizedVersion,omitempty" descriptor:"-"`
	MLRepoLayout            *bool `json:"mlRepoLayout,omitempty"            descriptor:"-"`
	SendContext             *bool `json:"sendContext,omitempty"             descriptor:"-"`

	// The legacy enable<Type>Support flags of every class. A create
	// without packageType takes its type from them (Defaults), and the v1
	// read derives them from the package type (Full); none is stored.
	// descriptor:"-" keeps a flag out of the YAML descriptor's keys
	// (internal/configuration/core/descriptor, jsonFields): 7.161.26's
	// repository descriptor (RepoBaseDescriptor) and configuration XSD hold
	// none of them. enableConanSupport, which the descriptor took before
	// the others were added (#1479), keeps its place there.
	EnableBowerSupport     *bool `json:"enableBowerSupport,omitempty"     descriptor:"-"`
	EnableChefSupport      *bool `json:"enableChefSupport,omitempty"      descriptor:"-"`
	EnableCocoaPodsSupport *bool `json:"enableCocoaPodsSupport,omitempty" descriptor:"-"`
	EnableComposerSupport  *bool `json:"enableComposerSupport,omitempty"  descriptor:"-"`
	EnableConanSupport     *bool `json:"enableConanSupport,omitempty"`
	EnableDebianSupport    *bool `json:"enableDebianSupport,omitempty"    descriptor:"-"`
	EnableDistRepoSupport  *bool `json:"enableDistRepoSupport,omitempty"  descriptor:"-"`
	EnableDockerSupport    *bool `json:"enableDockerSupport,omitempty"    descriptor:"-"`
	EnableGemsSupport      *bool `json:"enableGemsSupport,omitempty"      descriptor:"-"`
	EnableGitLfsSupport    *bool `json:"enableGitLfsSupport,omitempty"    descriptor:"-"`
	EnableNpmSupport       *bool `json:"enableNpmSupport,omitempty"       descriptor:"-"`
	EnableNuGetSupport     *bool `json:"enableNuGetSupport,omitempty"     descriptor:"-"`
	EnablePuppetSupport    *bool `json:"enablePuppetSupport,omitempty"    descriptor:"-"`
	EnablePypiSupport      *bool `json:"enablePypiSupport,omitempty"      descriptor:"-"`
	EnableVagrantSupport   *bool `json:"enableVagrantSupport,omitempty"   descriptor:"-"`

	// Cargo, local and remote
	CargoAnonymousAccess *bool `json:"cargoAnonymousAccess,omitempty"`
	CargoInternalIndex   *bool `json:"cargoInternalIndex,omitempty"`

	// Remote. A project-scoped remote (ProjectScopedReadUpstream) reads
	// UpstreamRepoKey, a repository another project shares with the
	// remote's project in a proxied mode, through this server instead of a
	// URL (createrepository.md). UpstreamProjectKey names that
	// repository's owner: every read derives it from the current owner, and
	// nothing stores it. The XML descriptor holds none of the three, as no
	// 7.x element name for them is published [I].
	ProjectScopedReadUpstream *bool  `json:"projectScopedReadUpstream,omitempty" descriptor:"-"`
	UpstreamRepoKey           string `json:"upstreamRepoKey,omitempty"           descriptor:"-"`
	UpstreamProjectKey        string `json:"upstreamProjectKey,omitempty"        descriptor:"-"`

	URL                               string                  `json:"url,omitempty"`
	Username                          string                  `json:"username,omitempty"`
	Password                          string                  `json:"password,omitempty"`
	Proxy                             string                  `json:"proxy,omitempty"`
	DisableProxy                      *bool                   `json:"disableProxy,omitempty"`
	RemoteRepoLayoutRef               string                  `json:"remoteRepoLayoutRef,omitempty"`
	RemoteRepoChecksumPolicyType      RemoteChecksumPolicy    `json:"remoteRepoChecksumPolicyType,omitempty"`
	HardFail                          *bool                   `json:"hardFail,omitempty"`
	Offline                           *bool                   `json:"offline,omitempty"`
	StoreArtifactsLocally             *bool                   `json:"storeArtifactsLocally,omitempty"`
	SocketTimeoutMillis               *int                    `json:"socketTimeoutMillis,omitempty"`
	LocalAddress                      string                  `json:"localAddress,omitempty"`
	RetrievalCachePeriodSecs          *int                    `json:"retrievalCachePeriodSecs,omitempty"`
	MissedRetrievalCachePeriodSecs    *int                    `json:"missedRetrievalCachePeriodSecs,omitempty"`
	MetadataRetrievalTimeoutSecs      *int                    `json:"metadataRetrievalTimeoutSecs,omitempty"`
	AssumedOfflinePeriodSecs          *int                    `json:"assumedOfflinePeriodSecs,omitempty"`
	UnusedArtifactsCleanupPeriodHours *int                    `json:"unusedArtifactsCleanupPeriodHours,omitempty"`
	FetchJarsEagerly                  *bool                   `json:"fetchJarsEagerly,omitempty"`
	FetchSourcesEagerly               *bool                   `json:"fetchSourcesEagerly,omitempty"`
	RejectInvalidJars                 *bool                   `json:"rejectInvalidJars,omitempty"`
	ShareConfiguration                *bool                   `json:"shareConfiguration,omitempty"`
	SynchronizeProperties             *bool                   `json:"synchronizeProperties,omitempty"`
	BlockMismatchingMimeTypes         *bool                   `json:"blockMismatchingMimeTypes,omitempty"`
	MismatchingMimeTypesOverrideList  string                  `json:"mismatchingMimeTypesOverrideList,omitempty"`
	AllowAnyHostAuth                  *bool                   `json:"allowAnyHostAuth,omitempty"`
	EnableCookieManagement            *bool                   `json:"enableCookieManagement,omitempty"`
	EnableTokenAuthentication         *bool                   `json:"enableTokenAuthentication,omitempty"`
	BypassHeadRequests                *bool                   `json:"bypassHeadRequests,omitempty"`
	ClientTLSCertificate              string                  `json:"clientTlsCertificate,omitempty"`
	ListRemoteFolderItems             *FlexBool               `json:"listRemoteFolderItems,omitempty"`
	QueryParams                       string                  `json:"queryParams,omitempty"`
	PropagateQueryParams              *bool                   `json:"propagateQueryParams,omitempty"`
	RetrieveSha256FromServer          *bool                   `json:"retrieveSha256FromServer,omitempty"`
	Curated                           *bool                   `json:"curated,omitempty"`
	PassThrough                       *bool                   `json:"passThrough,omitempty"`
	DisableURLNormalization           *bool                   `json:"disableUrlNormalization,omitempty"`
	CustomHTTPHeaders                 []CustomHTTPHeader      `json:"customHttpHeaders,omitempty"`
	ContentSynchronisation            *ContentSynchronisation `json:"contentSynchronisation,omitempty"`
	PyPIRegistryURL                   string                  `json:"pyPIRegistryUrl,omitempty"`
	PyPIRepositorySuffix              string                  `json:"pyPIRepositorySuffix,omitempty"`
	FeedContextPath                   *string                 `json:"feedContextPath,omitempty"`
	DownloadContextPath               *string                 `json:"downloadContextPath,omitempty"`
	V3FeedURL                         string                  `json:"v3FeedUrl,omitempty"`
	SymbolServerURL                   string                  `json:"symbolServerUrl,omitempty"`
	ChartsBaseURL                     string                  `json:"chartsBaseUrl,omitempty"`
	TerraformRegistryURL              string                  `json:"terraformRegistryUrl,omitempty"`
	TerraformProvidersURL             string                  `json:"terraformProvidersUrl,omitempty"`
	VCSType                           string                  `json:"vcsType,omitempty"`
	VCSGitProvider                    VCSGitProvider          `json:"vcsGitProvider,omitempty"`
	VCSGitDownloadURL                 string                  `json:"vcsGitDownloadUrl,omitempty"`
	DockerProjectID                   string                  `json:"dockerProjectId,omitempty"`
	BowerRegistryURL                  string                  `json:"bowerRegistryUrl,omitempty"`
	GitRegistryURL                    string                  `json:"gitRegistryUrl,omitempty"`
	ComposerRegistryURL               string                  `json:"composerRegistryUrl,omitempty"`
	PodsSpecsRepoURL                  string                  `json:"podsSpecsRepoUrl,omitempty"`
	PodsCdnURL                        string                  `json:"podsCdnUrl,omitempty"`
	// P2ChildOrigins explicitly admits origins named by remote composite sites.
	// The repository URL's own origin is always admitted.
	P2ChildOrigins []string `json:"p2ChildOrigins,omitempty"`
	HexPublicKey   string   `json:"hexPublicKey,omitempty"`

	// Shared by remote and virtual
	ExternalDependenciesEnabled    *bool    `json:"externalDependenciesEnabled,omitempty"`
	ExternalDependenciesPatterns   []string `json:"externalDependenciesPatterns,omitempty"`
	ExternalDependenciesRemoteRepo string   `json:"externalDependenciesRemoteRepo,omitempty"`

	// Virtual
	Repositories                                  []string         `json:"repositories,omitempty"`
	DefaultDeploymentRepo                         string           `json:"defaultDeploymentRepo,omitempty"`
	ArtifactoryRequestsCanRetrieveRemoteArtifacts *bool            `json:"artifactoryRequestsCanRetrieveRemoteArtifacts,omitempty"`
	VirtualRetrievalCachePeriodSecs               *int             `json:"virtualRetrievalCachePeriodSecs,omitempty"`
	KeyPair                                       string           `json:"keyPair,omitempty"`
	PomRepositoryReferencesCleanupPolicy          PomCleanupPolicy `json:"pomRepositoryReferencesCleanupPolicy,omitempty"`
	ForceMavenAuthentication                      *bool            `json:"forceMavenAuthentication,omitempty"`
	HideUnauthorizedResources                     *bool            `json:"hideUnauthorizedResources,omitempty"`
	ResolveDockerTagsByTimestamp                  *bool            `json:"resolveDockerTagsByTimestamp,omitempty"`
	CachingLocalForeignLayersEnabled              *bool            `json:"cachingLocalForeignLayersEnabled,omitempty"`
	UseNamespaces                                 *bool            `json:"useNamespaces,omitempty"`
	DebianDefaultArchitectures                    string           `json:"debianDefaultArchitectures,omitempty"`
	P2URLs                                        []string         `json:"p2Urls,omitempty"`

	// Shown names the fields a read writes even when empty: username,
	// password, localAddress, dockerProjectId and keyPair as "", and
	// customHttpHeaders as []. 7.161.26's read model holds each as "" or []
	// by default where omitempty would leave the key out; the remote
	// credentials read as "" in every sample read of a remote repository.
	// Only Full sets it, and Relevant takes out what it leaves out; nothing
	// stores or decodes it.
	Shown []string `json:"-" descriptor:"-"`

	// Withheld is true of a project-scoped remote whose project no longer
	// holds the share it reads through, or whose cache was read from a former
	// source, so that what it cached may be read by no one (owner decision 5,
	// #487). It is the answer of the moment the
	// configuration was read (projectsource.Repositories sets it), not a
	// setting: nothing stores or decodes it, and a comparison of two
	// configurations as settings leaves it out.
	Withheld bool `json:"-" descriptor:"-"`
}

// ProjectScoped reports whether c is a project-scoped remote: a remote whose
// projectScopedReadUpstream is true.
func (c Config) ProjectScoped() bool {
	return c.Class == Remote && c.ProjectScopedReadUpstream != nil && *c.ProjectScopedReadUpstream
}

// LeftProjectSource reports whether c is a remote that says it is not
// project-scoped rather than leaving it out, as one that was and now has a
// URL does: saving it keeps the false, and takes it from a remote that never
// was (core/repos). Its cache may still hold files it read through a share.
func (c Config) LeftProjectSource() bool {
	return c.Class == Remote && c.ProjectScopedReadUpstream != nil && !*c.ProjectScopedReadUpstream
}

// UnmarshalJSON decodes a repository document. FlexBool already accepts both
// spellings, so this only exists because the generated API server wraps
// Config in response types that delegate both directions to it; without the
// method the wrapper does not compile.
func (c *Config) UnmarshalJSON(b []byte) error {
	type plain Config
	if err := json.Unmarshal(b, (*plain)(c)); err != nil {
		return fmt.Errorf("unmarshal repository: %w", err)
	}
	return nil
}

// MarshalJSON writes environments, repositories and propertySets as [] when
// the slice is empty but not nil, which omitempty would drop: Masked relies
// on that for API responses, and a nil slice still leaves the key out. It
// writes the fields Shown names even when empty. The outer
// fields shadow the embedded ones because encoding/json prefers the
// shallower field.
func (c Config) MarshalJSON() ([]byte, error) {
	type plain Config
	doc := struct {
		plain
		Environments      *[]string           `json:"environments,omitempty"`
		Repositories      *[]string           `json:"repositories,omitempty"`
		PropertySets      *[]string           `json:"propertySets,omitempty"`
		URL               *string             `json:"url,omitempty"`
		Username          *string             `json:"username,omitempty"`
		Password          *string             `json:"password,omitempty"`
		LocalAddress      *string             `json:"localAddress,omitempty"`
		DockerProjectID   *string             `json:"dockerProjectId,omitempty"`
		KeyPair           *string             `json:"keyPair,omitempty"`
		CustomHTTPHeaders *[]CustomHTTPHeader `json:"customHttpHeaders,omitempty"`
	}{plain: plain(c)}
	if c.Environments != nil {
		doc.Environments = &c.Environments
	}
	if c.Repositories != nil {
		doc.Repositories = &c.Repositories
	}
	if c.PropertySets != nil {
		doc.PropertySets = &c.PropertySets
	}
	for _, f := range []struct {
		name string
		to   **string
		from *string
	}{
		{"url", &doc.URL, &c.URL},
		{"username", &doc.Username, &c.Username},
		{"password", &doc.Password, &c.Password},
		{"localAddress", &doc.LocalAddress, &c.LocalAddress},
		{"dockerProjectId", &doc.DockerProjectID, &c.DockerProjectID},
		{"keyPair", &doc.KeyPair, &c.KeyPair},
	} {
		if *f.from != "" || slices.Contains(c.Shown, f.name) {
			*f.to = f.from
		}
	}
	if len(c.CustomHTTPHeaders) > 0 || slices.Contains(c.Shown, "customHttpHeaders") {
		hs := c.CustomHTTPHeaders
		if hs == nil {
			hs = []CustomHTTPHeader{}
		}
		doc.CustomHTTPHeaders = &hs
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshal repository %q: %w", c.Key, err)
	}
	return b, nil
}

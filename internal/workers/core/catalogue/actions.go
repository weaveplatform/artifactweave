package catalogue

import "strings"

// The catalogue's facts (research 17, Worker action table; baseline rule 7).
// The application, the payload and return type names, the return fields and
// the statuses are research 17's; the members of each payload follow the
// captured documents' field names where the client captured the action, so a
// worker written for JFrog reads the same names, and are inferred for the
// others [I]. Every comment, sample value and line of sample code is
// artifactweave's own: TestUnitSamplesAreOurOwn compares them with the
// captured documents.

const (
	sampleRepo   = "libs-release-local"
	samplePath   = "org/example/app/1.0/app-1.0.jar"
	sampleURL    = "https://artifacts.example.com/artifactory"
	sampleMillis = 1767225600000 // 2026-01-01T00:00:00Z
)

// sharedTypes are the declarations several payloads use.
var sharedTypes = map[string]declaration{
	"RepoPath": {name: "RepoPath", doc: "Where an item is: a repository and a path in it.", fields: []field{
		{name: "key", ts: "string", doc: "Repository key.", sample: sampleRepo},
		{name: "path", ts: "string", doc: "Path in the repository, without a leading slash.", sample: samplePath},
		{name: "id", ts: "string", doc: "key:path.", sample: sampleRepo + ":" + samplePath},
		{name: "isRoot", ts: "boolean", doc: "True for the repository itself.", sample: false},
		{name: "isFolder", ts: "boolean", doc: "True for a folder.", sample: false},
	}},
	"UserContext": {name: "UserContext", doc: "Who made the request.", fields: []field{
		{name: "id", ts: "string", doc: "User name, or a token's subject.", sample: "deployer"},
		{name: "isToken", ts: "boolean", doc: "True when a token authenticated the request.", sample: false},
		{name: "realm", ts: "string", doc: "Where the user is defined.", sample: "internal"},
	}},
	"RepoType": {name: "RepoType", doc: "The class of the repository.", members: []enumMember{
		{"REPO_TYPE_LOCAL", 1}, {"REPO_TYPE_REMOTE", 2}, {"REPO_TYPE_FEDERATED", 3},
	}},
	"Header": {name: "Header", doc: "The values of one HTTP header.", fields: []field{
		{name: "value", ts: "string[]", doc: "Each value, in the order sent.", sample: []any{"application/java-archive"}},
	}},
	"PropertyValue": {name: "PropertyValue", doc: "The values of one property.", fields: []field{
		{name: "value", ts: "string[]", doc: "Each value.", sample: []any{"release"}},
	}},
	"UploadMetadata": {name: "UploadMetadata", doc: "The item being written.", fields: []field{
		{name: "repoPath", ts: "RepoPath", doc: "The item's location."},
		{name: "contentLength", ts: "number", doc: "Size in bytes, or -1 when unknown.", sample: 2048},
		{name: "lastModified", ts: "number", doc: "Last modification, in epoch milliseconds.", sample: sampleMillis},
		{name: "trustServerChecksums", ts: "boolean", doc: "True when the server's checksums are trusted.", sample: false},
		{name: "servletContextUrl", ts: "string", doc: "The Artifactory base URL.", sample: sampleURL},
		{name: "skipJarIndexing", ts: "boolean", doc: "True when the jar is not indexed.", sample: false},
		{name: "disableRedirect", ts: "boolean", doc: "True when the client asked for no redirect.", sample: false},
		{name: "repoType", ts: "RepoType", doc: "The repository's class."},
	}},
	"DownloadMetadata": {name: "DownloadMetadata", doc: "The item being read and how it was asked for.", fields: []field{
		{name: "repoPath", ts: "RepoPath", doc: "The item's location."},
		{name: "originalRepoPath", ts: "RepoPath", doc: "The location asked for, a virtual repository's when one resolved it."},
		{name: "name", ts: "string", doc: "The item's file name.", sample: "app-1.0.jar"},
		{name: "headOnly", ts: "boolean", doc: "True for a HEAD request.", sample: false},
		{name: "checksum", ts: "boolean", doc: "True for a checksum file request.", sample: false},
		{name: "recursive", ts: "boolean", doc: "True for a recursive request.", sample: false},
		{name: "modificationTime", ts: "number", doc: "Modification time, in epoch milliseconds.", sample: sampleMillis},
		{name: "directoryRequest", ts: "boolean", doc: "True when a folder was asked for.", sample: false},
		{name: "metadata", ts: "boolean", doc: "True for a metadata request.", sample: false},
		{name: "lastModified", ts: "number", doc: "Last modification, in epoch milliseconds.", sample: sampleMillis},
		{name: "ifModifiedSince", ts: "number", doc: "The If-Modified-Since time, 0 when absent.", sample: 0},
		{name: "servletContextUrl", ts: "string", doc: "The Artifactory base URL.", sample: sampleURL},
		{name: "uri", ts: "string", doc: "The request path.", sample: "/artifactory/" + sampleRepo + "/" + samplePath},
		{name: "clientAddress", ts: "string", doc: "The client's address.", sample: "192.0.2.10"},
		{name: "zipResourcePath", ts: "string", doc: "The entry asked for inside an archive, empty otherwise.", sample: ""},
		{name: "zipResourceRequest", ts: "boolean", doc: "True when an archive entry was asked for.", sample: false},
		{name: "replaceHeadRequestWithGet", ts: "boolean", doc: "True when a HEAD is answered as a GET.", sample: false},
		{name: "repoType", ts: "RepoType", doc: "The repository's class."},
	}},
	"DeleteMetadata": {name: "DeleteMetadata", doc: "The item being deleted and how.", fields: []field{
		{name: "repoPath", ts: "RepoPath", doc: "The item's location."},
		{name: "repoType", ts: "RepoType", doc: "The repository's class."},
		{name: "triggerMetadataCalculation", ts: "boolean", doc: "True when package metadata is recalculated after.", sample: true},
		{name: "allowAsyncDelete", ts: "boolean", doc: "True when the delete may finish later.", sample: false},
		{name: "skipTrashcan", ts: "boolean", doc: "True when the item does not go to the trash can.", sample: false},
		{name: "isTriggeredByGc", ts: "boolean", doc: "True when garbage collection deletes it.", sample: false},
		{name: "triggeredByMove", ts: "boolean", doc: "True when a move deletes the source.", sample: false},
	}},
	// The replication types follow JFrog's 7.x samples, which give all five
	// replication actions one payload (HOOK-12).
	"ReplicationMetadata": {name: "ReplicationMetadata", doc: "The item being replicated.", fields: []field{
		{name: "repoPath", ts: "RepoPath", doc: "The item's location in the source repository."},
		{name: "repoType", ts: "RepoType", doc: "The source repository's class."},
	}},
	"TargetInfo": {name: "TargetInfo", doc: "Where the item is replicated to.", fields: []field{
		{name: "instanceUrl", ts: "string", doc: "The target instance's URL, without credentials.", sample: "https://replica.example.com/artifactory"},
		{name: "repoKey", ts: "string", doc: "The target repository's key.", sample: "libs-release-replica"},
	}},
	"ItemInfo": {name: "ItemInfo", doc: "The stored item.", fields: []field{
		{name: "repoPath", ts: "RepoPath", doc: "The item's location."},
		{name: "name", ts: "string", doc: "The item's file name.", sample: "app-1.0.jar"},
		{name: "created", ts: "number", doc: "Creation time, in epoch milliseconds.", sample: sampleMillis},
		{name: "lastModified", ts: "number", doc: "Last modification, in epoch milliseconds.", sample: sampleMillis},
	}},
	// The build-info types follow the members of JFrog's DetailedBuildRun
	// (its 7.x samples and the captured AFTER_BUILD_INFO_SAVE types): every
	// member a string but durationMillis, derived from the published
	// document as artifacts/api.NewDetailedBuildRun says (HOOK-07).
	"DetailedBuildRun": {name: "DetailedBuildRun", doc: "The published build run.", fields: []field{
		{name: "name", ts: "string", doc: "Build name.", sample: "app-build"},
		{name: "number", ts: "string", doc: "Build number.", sample: "42"},
		{name: "started", ts: "string", doc: "Start time, as the build-info records it.", sample: "2026-01-01T00:00:00.000+0000"},
		{name: "buildAgent", ts: "string", doc: "The build tool, as name/version.", sample: "Gradle/8.10"},
		{name: "agent", ts: "string", doc: "The client that published it, as name/version.", sample: "jfrog-cli-go/2.131.0"},
		{name: "durationMillis", ts: "number", doc: "How long the build ran.", sample: 61000},
		{name: "principal", ts: "string", doc: "Who ran the build.", sample: "ci"},
		{name: "artifactoryPrincipal", ts: "string", doc: "The user that published it.", sample: "deployer"},
		{name: "url", ts: "string", doc: "The CI job's URL, empty when the document has none.", sample: "https://ci.example.com/job/app/42"},
		{name: "parentName", ts: "string", doc: "The build that triggered this one, if any.", sample: ""},
		{name: "parentNumber", ts: "string", doc: "That build's number, if any.", sample: ""},
		{name: "buildRepo", ts: "string", doc: "The build-info repository that stores the run.", sample: "artifactory-build-info"},
		{name: "modules", ts: "Module[]", doc: "What the build produced and used."},
		{name: "releaseStatus", ts: "string", doc: "The latest promotion's status, empty before any.", sample: ""},
		{name: "promotionStatuses", ts: "PromotionStatus[]", doc: "The promotions the document records.", sample: []any{}},
	}},
	"Module": {name: "Module", doc: "One module of a build.", fields: []field{
		{name: "id", ts: "string", doc: "Module id.", sample: "org.example:app:1.0"},
		{name: "artifacts", ts: "Artifact[]", doc: "Files the module produced."},
		{name: "dependencies", ts: "Dependency[]", doc: "Files the module used."},
	}},
	"Artifact": {name: "Artifact", doc: "A file a module produced.", fields: []field{
		{name: "name", ts: "string", doc: "File name.", sample: "app-1.0.jar"},
		{name: "type", ts: "string", doc: "File type.", sample: "jar"},
		{name: "sha1", ts: "string", doc: "SHA-1, lower-case hex.", sample: "0beec7b5ea3f0fdbc95d0dd47f3c5bc275da8a33"},
		{name: "sha256", ts: "string", doc: "SHA-256, lower-case hex.", sample: "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae"},
		{name: "md5", ts: "string", doc: "MD5, lower-case hex.", sample: "acbd18db4cc2f85cedef654fccc4a4d8"},
		{name: "remotePath", ts: "string", doc: "Where it was deployed: repository/path.", sample: sampleRepo + "/" + samplePath},
		{name: "properties", ts: "string", doc: "Its properties as JSON text, empty for none.", sample: ""},
	}},
	"Dependency": {name: "Dependency", doc: "A file a module used.", fields: []field{
		{name: "id", ts: "string", doc: "Dependency id.", sample: "org.example:lib:2.3"},
		{name: "scopes", ts: "string", doc: "Where the dependency is used, joined by commas.", sample: "compile"},
		{name: "requestedBy", ts: "string", doc: "The chains that pulled it in, as JSON text.", sample: "[[\"org.example:app:1.0\"]]"},
	}},
	"PromotionStatus": {name: "PromotionStatus", doc: "One promotion of the run.", fields: []field{
		{name: "status", ts: "string", doc: "The status it set.", sample: "staged"},
		{name: "comment", ts: "string", doc: "The promoter's comment.", sample: ""},
		{name: "repository", ts: "string", doc: "Where it promoted to.", sample: sampleRepo},
		{name: "timestamp", ts: "string", doc: "When, as the build-info records it.", sample: "2026-01-02T00:00:00.000+0000"},
		{name: "user", ts: "string", doc: "Who promoted.", sample: "releaser"},
		{name: "ciUser", ts: "string", doc: "The CI user, if any.", sample: ""},
	}},
	"RepoEventContext": {name: "RepoEventContext", doc: "Who changes the repository.", fields: []field{
		{name: "actor", ts: "string", doc: "Who acts: the user name.", sample: "repo-admin"},
	}},
	"RepoMetadata": {name: "RepoMetadata", doc: "The repository being changed.", fields: []field{
		{name: "repositoryKey", ts: "string", doc: "Repository key.", sample: sampleRepo},
		{name: "repositoryType", ts: "string", doc: "local, remote, virtual or federated.", sample: "local"},
		{name: "packageType", ts: "string", doc: "The package type, such as maven or npm.", sample: "maven"},
		{name: "isFederated", ts: "boolean", doc: "True for a federated repository.", sample: false},
		{name: "project", ts: "string | null", doc: "The owning project's key, null for none.", sample: "payments"},
		{name: "hasSharedProjects", ts: "boolean", doc: "True when other projects share the repository.", sample: false},
		{name: "hasReplication", ts: "boolean", doc: "True when the repository replicates.", sample: false},
		{name: "environments", ts: "string[]", doc: "The environments the repository is in.", sample: []any{"PROD"}},
	}},
	"RepoUserContext": {name: "RepoUserContext", doc: "Who made the request, and through what.", fields: []field{
		{name: "id", ts: "string", doc: "User name, or a token's subject.", sample: "repo-admin"},
		{name: "isToken", ts: "boolean", doc: "True when a token authenticated the request.", sample: false},
		{name: "realm", ts: "string", doc: "Where the user is defined.", sample: "internal"},
		{name: "triggerSource", ts: "string", doc: "Where the change was asked for.", sample: "REST_API"},
	}},
	"RepoChangeAttribute": {name: "RepoChangeAttribute", doc: "One changed member of the configuration.", fields: []field{
		{name: "attributeName", ts: "string", doc: "The member's name; a nested member's joined to its object's by ».", sample: "description"},
		{name: "oldValue", ts: "string | null", doc: "The value before, as text; a credential's reads ***.", sample: "Release builds"},
		{name: "newValue", ts: "string | null", doc: "The value after, as text; a credential's reads ***.", sample: "Release builds of the payments team"},
	}},
	"TokenSpec": {name: "TokenSpec", doc: "The token asked for.", fields: []field{
		{name: "subject", ts: "string", doc: "Who the token acts as.", sample: "ci-bot"},
		{name: "owner", ts: "string", doc: "Who issues it.", sample: "admin"},
		{name: "scope", ts: "string[]", doc: "The scopes asked for.", sample: []any{"applied-permissions/user"}},
		{name: "audience", ts: "string[]", doc: "The services that accept it.", sample: []any{"*@*"}},
		{name: "expiresIn", ts: "number", doc: "Lifetime in seconds, 0 for none.", sample: 7200},
		{name: "refreshable", ts: "boolean", doc: "True when it can be refreshed.", sample: true},
		{name: "extension", ts: "string", doc: "Extra claims, as JSON text.", sample: ""},
		{name: "description", ts: "string", doc: "What it is for.", sample: "nightly publishing"},
		{name: "includeReferenceToken", ts: "boolean", doc: "True when a reference token is returned too.", sample: false},
	}},
	"Token": {name: "Token", doc: "An issued token.", fields: []field{
		{name: "id", ts: "string", doc: "Token id.", sample: "6f1c2a9e-4b7d-4e2a-9c1f-0d3b5a7e9f21"},
		{name: "subject", ts: "string", doc: "Who the token acts as.", sample: "ci-bot"},
		{name: "owner", ts: "string", doc: "Who issued it.", sample: "admin"},
		{name: "scope", ts: "string", doc: "Its scopes, space-separated.", sample: "applied-permissions/user"},
		{name: "audience", ts: "string", doc: "The services that accept it.", sample: "*@*"},
		{name: "expirationTime", ts: "number", doc: "Expiry, in epoch seconds.", sample: 1767232800},
		{name: "created", ts: "number", doc: "Creation, in epoch seconds.", sample: 1767225600},
		{name: "type", ts: "string", doc: "Token type.", sample: "generic"},
		{name: "username", ts: "string", doc: "The user it belongs to.", sample: "ci-bot"},
		{name: "description", ts: "string", doc: "What it is for.", sample: "nightly publishing"},
		{name: "projectKey", ts: "string", doc: "The project it is bound to, empty for none.", sample: ""},
	}},
	"WorkloadInfo": {name: "WorkloadInfo", doc: "A runtime workload and its states.", fields: []field{
		{name: "name", ts: "string", doc: "Workload name.", sample: "payments-api"},
		{name: "kind", ts: "string", doc: "Workload kind.", sample: "deployment"},
		{name: "state", ts: "string", doc: "The state it entered.", sample: "RUNNING"},
		{name: "previousState", ts: "string", doc: "The state it left.", sample: "PENDING"},
	}},
}

// Members several payloads share.
var (
	headers = field{
		name: "headers", ts: "{ [name: string]: Header }", doc: "The request's headers, read-only.",
		sample: map[string]any{"Accept": map[string]any{"value": []any{"*/*"}}},
	}
	// downloadRequestHeaders is AFTER_DOWNLOAD_ERROR's name for headers.
	downloadRequestHeaders = field{
		name: "requestHeaders", ts: "{ [name: string]: Header }", doc: "The request's headers, read-only.",
		sample: map[string]any{"Accept": map[string]any{"value": []any{"*/*"}}},
	}
	userContext = field{name: "userContext", ts: "UserContext", doc: "Who made the request."}
	properties  = func(name, doc string) field {
		return field{
			name: name, ts: "{ [name: string]: PropertyValue }", doc: doc,
			sample: map[string]any{"build.status": map[string]any{"value": []any{"release"}}},
		}
	}
	repoPath         = field{name: "repoPath", ts: "RepoPath", doc: "The item's location."}
	targetRepoPath   = field{name: "targetRepoPath", ts: "RepoPath", doc: "Where the item goes."}
	itemInfo         = field{name: "itemInfo", ts: "ItemInfo", doc: "The stored item."}
	uploadMetadata   = field{name: "metadata", ts: "UploadMetadata", doc: "The item being written."}
	downloadMetadata = field{name: "metadata", ts: "DownloadMetadata", doc: "The item being read."}
	deleteMetadata   = field{name: "metadata", ts: "DeleteMetadata", doc: "The item being deleted."}
	build            = field{name: "build", ts: "DetailedBuildRun", doc: "The published build run."}
	repoContext      = field{name: "context", ts: "RepoEventContext", doc: "Who changes the repository."}
	repoMetadata     = field{name: "metadata", ts: "RepoMetadata", doc: "The repository being changed."}
	repoUserContext  = field{name: "userContext", ts: "RepoUserContext", doc: "Who made the request."}
	repoChanges      = field{name: "changeAttributes", ts: "RepoChangeAttribute[]", doc: "What the update changes."}
	repoConfig       = func(optional bool, doc string) field {
		return field{
			name: "config", ts: "{ [name: string]: unknown }", optional: optional, doc: doc,
			sample: map[string]any{"key": sampleRepo, "rclass": "local", "packageType": "maven", "description": ""},
		}
	}
	propertyName   = field{name: "name", ts: "string", doc: "The property's name.", sample: "build.status"}
	propertyValues = field{name: "values", ts: "string[]", doc: "The property's values.", sample: []any{"release"}}
	token          = field{name: "token", ts: "Token", doc: "The token."}
	repoType       = field{name: "repoType", ts: "RepoType", doc: "The repository's class: 2, remote.", sample: 2}

	replicationMetadata = field{name: "metadata", ts: "ReplicationMetadata", doc: "The item being replicated."}
	targetInfo          = field{name: "targetInfo", ts: "TargetInfo", doc: "Where the item is replicated to."}
	// replicationUser is the user context of a replication, which runs as
	// the run's verified author rather than a request's caller.
	replicationUser = field{name: "userContext", ts: "UserContext", doc: "Who the replication runs as."}

	modifiedRepoPath = field{
		name: "modifiedRepoPath", ts: "RepoPath", optional: true,
		doc: "Where to read or write instead; absent keeps the location asked for.",
	}
	executionStatus = func(a Action) field {
		return field{
			name: "executionStatus", ts: statusEnumName(a.StatusFamily), optional: true,
			doc: "The decision again, for callers that read this member.",
		}
	}
	requestHeaders = field{
		name: "requestHeaders", ts: "{ [name: string]: Header }", optional: true,
		doc: "Headers to send with the request to the remote; read when headers is absent.",
	}
	// remoteHeaders is the before-remote actions' result member that
	// JFrog's samples name headers (workers code samples, Before Remote
	// Info and Before Remote Download [D]); research 17's requestHeaders
	// is accepted beside it [I].
	remoteHeaders = field{
		name: "headers", ts: "{ [name: string]: Header }", optional: true,
		doc: "Headers to add to the request to the remote.",
	}
	// responseHeaders is AFTER_REMOTE_DOWNLOAD's view of the upstream's
	// answer (workers code samples, After Remote Download [D]).
	responseHeaders = field{
		name: "responseHeaders", ts: "{ [name: string]: Header }", doc: "The remote's response headers, read-only.",
		sample: map[string]any{"Content-Type": map[string]any{"value": []any{"application/java-archive"}}},
	}
	// altResponseHeaders is the headers member of ALT_ALL_RESPONSES's and
	// ALT_RESPONSE's payloads. JFrog's sample does not say whose headers
	// they are; artifactweave sends the upstream response's, the payload's
	// only view of that response [I].
	altResponseHeaders = field{
		name: "headers", ts: "{ [name: string]: Header }", doc: "The remote's response headers, read-only.",
		sample: map[string]any{"Content-Type": map[string]any{"value": []any{"application/java-archive"}}},
	}
)

// entry is one action of the table; action derives the rest.
type entry struct {
	name        string
	app         Application
	description string
	// fields are the request's members.
	fields []field
	// extras are the response's members besides status and message, given
	// the action so they can name its status enum.
	extras func(Action) []field
	// request, when set, replaces the interface fields would declare.
	request *declaration
}

// mandatoryRepoFilter are the actions whose filterCriteria must name
// repositories: research 17's FILTER_REPO set, which matches the client's 16
// captures, with AFTER_PROPERTY_CREATE and AFTER_PROPERTY_DELETE added as the
// platform provider's map requires, and BEFORE_REPO_CREATE, which JFrog's 7.x
// workers code samples say "must be configured with a repository filter"
// (#2301). They say it of no other repository action, so the other five keep
// an optional filter [I].
var mandatoryRepoFilter = map[string]bool{
	"AFTER_CREATE": true, "AFTER_DOWNLOAD": true, "AFTER_MOVE": true,
	"AFTER_PROPERTY_CREATE": true, "AFTER_PROPERTY_DELETE": true,
	"BEFORE_CREATE": true, "BEFORE_DELETE": true, "BEFORE_DOWNLOAD": true, "BEFORE_MOVE": true,
	"BEFORE_PROPERTY_CREATE": true, "BEFORE_PROPERTY_DELETE": true, "BEFORE_REMOTE_INFO": true,
	"BEFORE_REPO_CREATE": true, "BEFORE_UPLOAD": true,
}

// statusFamilies are the before-actions whose statuses carry a prefix
// (baseline rule 8); every other before-action returns the bare names.
var statusFamilies = map[string]string{
	"BEFORE_DOWNLOAD":        "DOWNLOAD",
	"BEFORE_UPLOAD":          "UPLOAD",
	"BEFORE_DELETE":          "BEFORE_DELETE",
	"BEFORE_PROPERTY_CREATE": "BEFORE_PROPERTY_CREATE",
	"BEFORE_PROPERTY_DELETE": "BEFORE_PROPERTY_DELETE",
	"BEFORE_REPO_CREATE":     "BEFORE_REPO_CREATE",
	"BEFORE_REPO_UPDATE":     "BEFORE_REPO_UPDATE",
	"BEFORE_REPO_DELETE":     "BEFORE_REPO_DELETE",
	"BEFORE_CREATE_TOKEN":    "CREATE_TOKEN",
	"BEFORE_REVOKE_TOKEN":    "REVOKE_TOKEN",
}

// action derives the entry's catalogue facts from the rules of research 17
// and the ticket, and renders its samples and types.
func (e entry) action() Action {
	a := Action{
		Name: e.name, Application: e.app, Description: e.description,
		Async: strings.HasPrefix(e.name, "AFTER_") || e.name == "SCHEDULED_EVENT" ||
			e.name == "BEFORE_TOKEN_EXPIRY",
		SupportProjects: e.app == Artifactory || e.app == Worker,
		RequestType:     pascal(e.name) + "Request",
		StatusFamily:    statusFamilies[e.name],
	}
	if e.app != Worker {
		a.ExecutionRequestType = a.RequestType
	}
	switch {
	case e.name == "SCHEDULED_EVENT":
		a.FilterType, a.MandatoryFilter = FilterSchedule, true
	case e.app == Artifactory && e.name != "AFTER_BUILD_INFO_SAVE":
		// Every other artifactory action may be narrowed to repositories;
		// only the captured set and the provider's two require it [I].
		a.FilterType, a.MandatoryFilter = FilterRepo, mandatoryRepoFilter[e.name]
	}
	switch {
	case e.name == "BEFORE_TOKEN_EXPIRY":
		// A message only, the result research 17 records; the sample's
		// CREATE_TOKEN_PROCEED is the documentation slip it notes, and the
		// sweep that runs it has nothing a status could refuse (HOOK-08).
		a.Result = ResultMessage
	case strings.HasPrefix(e.name, "BEFORE_") || strings.HasPrefix(e.name, "ALT_"):
		a.Result = ResultStatus
	case e.name == "GENERIC_EVENT":
		a.Result = ResultFree
	default:
		a.Result = ResultMessage
	}
	request := declaration{name: a.RequestType, doc: "The input of " + e.name + ".", fields: e.fields}
	if e.request != nil {
		request = *e.request
	}
	response := declaration{name: strings.TrimSuffix(a.RequestType, "Request") + "Response"}
	var status *declaration
	switch a.Result {
	case ResultStatus:
		s := statusEnum(a)
		status = &s
		response.doc = "What the worker returns: its decision and a message."
		response.fields = []field{
			{name: "status", ts: s.name, doc: "The decision."},
			{name: "message", ts: "string", doc: "Why; a STOP's message is the refusal the caller sees."},
		}
	case ResultMessage:
		response.doc = "What the worker returns."
		response.fields = []field{{name: "message", ts: "string", doc: "A note for the execution history."}}
	default:
		response.doc = "Whatever the worker returns."
		response.alias = "unknown"
	}
	if e.extras != nil {
		extras := e.extras(a)
		response.fields = append(response.fields, extras...)
		for _, f := range extras {
			a.Extras = append(a.Extras, f.name)
		}
	}
	a.TypesDefinitions = typesDefinitions(request, response, status)
	a.SamplePayload = samplePayload(request)
	a.SampleCode = sampleCode(a, response.name)
	return a
}

func fields(f ...field) []field { return f }

// table holds the 43 canonical actions. Order is irrelevant: All sorts them.
var table = []entry{
	{
		name: "AFTER_BUILD_INFO_SAVE", app: Artifactory,
		description: "Runs after a build-info document is saved.",
		fields:      fields(build),
	},
	{
		name: "AFTER_COPY", app: Artifactory, description: "Runs after an item is copied.",
		fields: fields(uploadMetadata, targetRepoPath, properties("artifactProperties", "The item's properties."), userContext),
	},
	{
		name: "AFTER_CREATE", app: Artifactory, description: "Runs after an item is stored.",
		fields: fields(uploadMetadata, headers, userContext),
	},
	{
		name: "AFTER_DELETE", app: Artifactory, description: "Runs after an item is deleted.",
		fields: fields(deleteMetadata, userContext),
	},
	{
		name: "AFTER_DOWNLOAD", app: Artifactory, description: "Runs after an item is downloaded.",
		fields: fields(downloadMetadata, headers, userContext),
	},
	{
		name: "AFTER_DOWNLOAD_ERROR", app: Artifactory, description: "Runs after a download fails.",
		// JFrog's AfterDownloadErrorRequest names the headers
		// requestHeaders and carries no status or reason (workers code
		// samples, 7.x).
		fields: fields(downloadMetadata, downloadRequestHeaders, userContext),
	},
	{
		name: "AFTER_MOVE", app: Artifactory, description: "Runs after an item is moved.",
		fields: fields(uploadMetadata, targetRepoPath, properties("artifactProperties", "The item's properties."), userContext),
	},
	{
		name: "AFTER_PROPERTY_CREATE", app: Artifactory, description: "Runs after a property is set on an item.",
		fields: fields(uploadMetadata, userContext, itemInfo, propertyName, propertyValues),
	},
	{
		name: "AFTER_PROPERTY_DELETE", app: Artifactory, description: "Runs after a property is removed from an item.",
		fields: fields(uploadMetadata, userContext, itemInfo, propertyName),
	},
	{
		name: "AFTER_REMOTE_DOWNLOAD", app: Artifactory,
		description: "Runs after a remote repository has fetched an item from its upstream and cached it.",
		fields:      fields(downloadMetadata, userContext, responseHeaders),
	},
	{
		name: "AFTER_REPO_CREATE", app: Artifactory, description: "Runs after a repository is created.",
		fields: fields(repoContext, repoMetadata, repoUserContext,
			repoConfig(true, "The configuration as a read answers it, without credentials; absent once the repository is gone.")),
	},
	{
		name: "AFTER_REPO_DELETE", app: Artifactory, description: "Runs after a repository is deleted.",
		fields: fields(repoContext, repoMetadata, repoUserContext,
			field{name: "statusCode", ts: "number", doc: "The deletion's status.", sample: 200},
			field{name: "partial", ts: "boolean", doc: "True when only part of the content was deleted.", sample: false}),
	},
	{
		name: "AFTER_REPO_UPDATE", app: Artifactory, description: "Runs after a repository's configuration changes.",
		fields: fields(repoContext, repoMetadata, repoUserContext, repoChanges),
	},
	{
		name: "AFTER_WORKLOAD_STATE_CHANGE", app: Runtime,
		description: "Runs after a runtime workload changes state. Nothing raises it yet: its producer, " +
			"the runtime workload integration, arrives with phase P27.",
		fields: fields(field{name: "workload", ts: "WorkloadInfo", doc: "The workload."}),
	},
	{
		// JFrog's AltAllResponsesRequest: metadata, userContext and
		// headers, with no status (workers code samples, 7.x).
		name: "ALT_ALL_RESPONSES", app: Artifactory,
		description: "Runs on every answer a remote repository's upstream gives, before it is used, and may refuse it.",
		fields:      fields(downloadMetadata, userContext, altResponseHeaders),
	},
	{
		// JFrog's AltRemoteContentRequest (workers code samples, 7.x).
		name: "ALT_REMOTE_CONTENT", app: Artifactory,
		description: "Runs on content a remote repository fetched, before any of it is stored or served, and may refuse it.",
		fields:      fields(repoPath, repoType, userContext),
	},
	{
		// JFrog's AltRemotePathRequest (workers code samples, 7.x).
		name: "ALT_REMOTE_PATH", app: Artifactory,
		description: "Runs before a remote repository fetches, and may change the path it fetches or refuse it.",
		fields:      fields(repoPath, repoType, userContext),
		extras:      func(Action) []field { return fields(modifiedRepoPath) },
	},
	{
		// Deprecated in 7.x from 7.119.0 and still accepted. JFrog
		// publishes no sample, so it takes ALT_ALL_RESPONSES's [I].
		name: "ALT_RESPONSE", app: Artifactory,
		description: "Deprecated from Artifactory 7.119.0 in favour of ALT_ALL_RESPONSES. Runs on a remote " +
			"repository's successful upstream answer, before it is used, and may refuse it.",
		fields: fields(downloadMetadata, userContext, altResponseHeaders),
	},
	{
		name: "BEFORE_BUILD_INFO_SAVE", app: Artifactory,
		description: "Runs before a build-info document is saved, and may refuse it.",
		fields:      fields(build),
	},
	{
		name: "BEFORE_COPY", app: Artifactory, description: "Runs before an item is copied, and may refuse the copy.",
		fields: fields(uploadMetadata, targetRepoPath, properties("properties", "The item's properties."), userContext),
		extras: func(a Action) []field { return fields(executionStatus(a)) },
	},
	{
		name: "BEFORE_CREATE", app: Artifactory, description: "Runs before an item is stored, and may refuse it.",
		fields: fields(uploadMetadata, itemInfo, userContext),
	},
	{
		name: "BEFORE_CREATE_TOKEN", app: Access, description: "Runs before an access token is issued, and may refuse it.",
		fields: fields(field{name: "tokenSpec", ts: "TokenSpec", doc: "The token asked for."}, userContext),
	},
	{
		name: "BEFORE_DELETE", app: Artifactory, description: "Runs before an item is deleted, and may refuse the delete.",
		fields: fields(deleteMetadata, userContext, itemInfo),
	},
	{
		name: "BEFORE_DELETE_REPLICATION", app: Artifactory,
		description: "Runs before push replication deletes a file on its target, and may refuse it.",
		fields:      fields(replicationMetadata, replicationUser, targetInfo),
	},
	{
		name: "BEFORE_DIRECTORY_REPLICATION", app: Artifactory,
		description: "Runs before push replication creates a folder on its target, and may refuse it.",
		fields:      fields(replicationMetadata, replicationUser, targetInfo),
	},
	{
		name: "BEFORE_DOWNLOAD", app: Artifactory, description: "Runs before an item is served, and may refuse the download.",
		fields: fields(downloadMetadata, headers, userContext, repoPath),
	},
	{
		name: "BEFORE_DOWNLOAD_REQUEST", app: Artifactory,
		description: "Runs when a download request arrives, before it is resolved, and may refuse or redirect it.",
		// No metadata: the request gate runs before the path is resolved
		// and sends none [I] (artifacts/api.DownloadPayload).
		fields: fields(headers, userContext, repoPath),
		extras: func(Action) []field { return fields(modifiedRepoPath) },
	},
	{
		name: "BEFORE_FILE_REPLICATION", app: Artifactory,
		description: "Runs before push replication sends a file to its target, and may refuse it.",
		fields:      fields(replicationMetadata, replicationUser, targetInfo),
	},
	{
		name: "BEFORE_MOVE", app: Artifactory, description: "Runs before an item is moved, and may refuse the move.",
		fields: fields(uploadMetadata, targetRepoPath, properties("properties", "The item's properties."), userContext),
	},
	{
		name: "BEFORE_PROPERTY_CREATE", app: Artifactory, description: "Runs before a property is set on an item, and may refuse it.",
		fields: fields(uploadMetadata, userContext, itemInfo, propertyName, propertyValues),
	},
	{
		name: "BEFORE_PROPERTY_DELETE", app: Artifactory,
		description: "Runs before a property is removed from an item, and may refuse it.",
		fields:      fields(uploadMetadata, userContext, itemInfo, propertyName),
	},
	{
		name: "BEFORE_PROPERTY_REPLICATION", app: Artifactory,
		description: "Runs before push replication replaces an item's properties on its target, and may refuse it.",
		fields:      fields(replicationMetadata, replicationUser, targetInfo),
	},
	{
		name: "BEFORE_REMOTE_DOWNLOAD", app: Artifactory,
		description: "Runs before a remote repository downloads an item from its upstream, and may refuse " +
			"the download or add headers to it.",
		fields: fields(downloadMetadata, userContext, headers),
		extras: func(Action) []field { return fields(remoteHeaders, requestHeaders) },
	},
	{
		name: "BEFORE_REMOTE_INFO", app: Artifactory,
		description: "Runs before a remote repository asks its upstream about an item, and may refuse " +
			"the request or add headers to it.",
		fields: fields(downloadMetadata, userContext, headers),
		extras: func(a Action) []field { return fields(remoteHeaders, requestHeaders, executionStatus(a)) },
	},
	{
		name: "BEFORE_REPO_CREATE", app: Artifactory, description: "Runs before a repository is created, and may refuse it.",
		fields: fields(repoContext, repoMetadata, repoUserContext,
			repoConfig(false, "The configuration to be stored, as a read would answer it, without credentials.")),
	},
	{
		name: "BEFORE_REPO_DELETE", app: Artifactory, description: "Runs before a repository is deleted, and may refuse it.",
		fields: fields(repoContext, repoMetadata, repoUserContext),
	},
	{
		name: "BEFORE_REPO_UPDATE", app: Artifactory,
		description: "Runs before a repository's configuration changes, and may refuse the change.",
		fields:      fields(repoContext, repoMetadata, repoUserContext, repoChanges),
	},
	{
		name: "BEFORE_REVOKE_TOKEN", app: Access, description: "Runs before an access token is revoked, and may refuse it.",
		fields: fields(token, userContext),
	},
	{
		name: "BEFORE_STATISTICS_REPLICATION", app: Artifactory,
		description: "Runs before download statistics are replicated. Nothing raises it yet: statistics " +
			"replication, and with it this action's producer, arrives with phase P37.",
		fields: fields(replicationMetadata, replicationUser, targetInfo),
	},
	{
		name: "BEFORE_TOKEN_EXPIRY", app: Access,
		description: "Runs once for each access token that expires within a day, in batches, and returns a message.",
		fields:      fields(field{name: "tokens", ts: "Token[]", doc: "The tokens about to expire."}, userContext),
	},
	{
		name: "BEFORE_UPLOAD", app: Artifactory,
		description: "Runs before an upload is accepted, and may refuse it or store it elsewhere.",
		fields:      fields(uploadMetadata, headers, userContext, properties("artifactProperties", "Properties sent with the upload.")),
		extras:      func(Action) []field { return fields(modifiedRepoPath) },
	},
	{
		name: "GENERIC_EVENT", app: Worker,
		description: "Runs when the worker is called through POST /worker/api/v1/execute/{workerKey}.",
		request: &declaration{
			name: "GenericEventRequest", doc: "The JSON body the caller sent.",
			alias: "{ [key: string]: unknown }", sample: map[string]any{"release": "1.4.0"},
		},
	},
	{
		name: "SCHEDULED_EVENT", app: Worker, description: "Runs on the worker's cron schedule.",
		fields: fields(field{name: "triggerID", ts: "string", doc: "Identifies this run of the schedule.", sample: "nightly-report"}),
	},
}

package afteraction

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// afterCreate is the action a created file triggers.
const afterCreate = "AFTER_CREATE"

// subject is what one event concerns: the artifact, and who caused it.
type subject struct {
	repoKey, path string
	actor         outbox.Actor
	// class is the repository's class when the event records it (a
	// repository event); empty to read it from the repository.
	class repo.Class
	// owner is the repository's project as the event recorded it, which
	// a project worker's reach falls back on once the repository is gone
	// (execute.Target.Owner).
	owner string
}

// topic is how one event topic triggers after-actions. HOOK-04 to HOOK-07
// add their topics to topics, each with its action and payload builder.
type topic struct {
	action string
	// subject decodes the event; ok is false for an event that triggers
	// nothing, such as a folder's creation.
	subject func(payload []byte) (s subject, ok bool, err error)
	// outlivesRepository is set for an event that still triggers once its
	// repository is gone, as a repository's removal deletes its files in
	// the same transaction: its workers are then matched by repository key
	// alone, with no class for an any* switch to match [I].
	outlivesRepository bool
	// unscoped is set for an event that concerns no item, a build run's:
	// its action takes no filter, so no repository class is read.
	unscoped bool
	// request builds the worker's input from the queued item, at run time,
	// outside any transaction.
	request func(ctx context.Context, s *Service, it Item) (json.RawMessage, error)
}

// topics are the event topics the after-actions consumer subscribes to.
// A remote cache fill triggers AFTER_CREATE as a deploy does [I]: the
// action's filter offers anyRemote, which only cache writes could match.
//
// A copy or move triggers AFTER_COPY or AFTER_MOVE for each landed item,
// file or folder, and a delete AFTER_DELETE for each removed file (the
// events HOOK-04 consumes). Each committed key transition triggers
// AFTER_PROPERTY_CREATE (a key added or its values changed) or
// AFTER_PROPERTY_DELETE (HOOK-05). A repository's create, update or delete
// triggers AFTER_REPO_CREATE, AFTER_REPO_UPDATE or AFTER_REPO_DELETE once
// (HOOK-06); a removed repository's files still trigger AFTER_DELETE each.
// A committed build publish triggers AFTER_BUILD_INFO_SAVE once (HOOK-07);
// its document item's artifact.deployed still triggers AFTER_CREATE.
var topics = map[string]topic{
	artapi.BuildUploaded:    {action: afterBuildInfoSave, subject: savedBuild, request: afterBuildRequest, unscoped: true},
	artapi.ArtifactDeployed: {action: afterCreate, subject: createdFile, request: afterCreateRequest},
	artapi.ArtifactCached:   {action: afterCreate, subject: createdFile, request: afterCreateRequest},
	artapi.ArtifactCopied:   {action: afterCopy, subject: transferredItem, request: afterTransferRequest},
	artapi.ArtifactMoved:    {action: afterMove, subject: transferredItem, request: afterTransferRequest},
	artapi.ArtifactDeleted: {
		action: afterDelete, subject: deletedFile, request: afterDeleteRequest, outlivesRepository: true,
	},
	artapi.PropertyAdded:     {action: afterPropertyCreate, subject: changedProperty, request: afterPropertyRequest},
	artapi.PropertyDeleted:   {action: afterPropertyDelete, subject: changedProperty, request: afterPropertyRequest},
	artapi.RepositoryCreated: {action: afterRepoCreate, subject: changedRepository, request: afterRepoRequest},
	artapi.RepositoryUpdated: {action: afterRepoUpdate, subject: changedRepository, request: afterRepoRequest},
	artapi.RepositoryDeleted: {action: afterRepoDelete, subject: changedRepository, request: afterRepoRequest},
}

// createdFile decodes an ArtifactEvent. A folder triggers no AFTER_CREATE
// [I], and neither does a raw cache representation (Variant set), which
// is a remote's cached metadata response with no item behind it.
func createdFile(payload []byte) (subject, bool, error) {
	var e artapi.ArtifactEvent
	if err := json.Unmarshal(payload, &e); err != nil {
		return subject{}, false, fmt.Errorf("decode artifact event: %w", err)
	}
	if e.Item.Folder || e.Item.Variant != "" || e.Item.Repository.Key == "" {
		return subject{}, false, nil
	}
	return subject{repoKey: e.Item.Repository.Key, path: e.Item.Path, actor: e.Actor}, true, nil
}

// principal is the name a run is triggered by and its userContext.id:
// the actor's name, "anonymous" for an anonymous request and "system" for
// unnamed maintenance [I].
func principal(a outbox.Actor) string {
	switch {
	case a.Name != "":
		return a.Name
	case a.Anonymous:
		return kernel.AnonymousUser
	}
	return "system"
}

// AfterCreateRequest is AFTER_CREATE's input as the catalogue types it
// (catalogue.Lookup("AFTER_CREATE").TypesDefinitions), restating JFrog's
// documented sample. A committed event carries no request headers, so
// Headers is always empty.
type AfterCreateRequest struct {
	Metadata    UploadMetadata    `json:"metadata"`
	Headers     map[string]Header `json:"headers"`
	UserContext UserContext       `json:"userContext"` //nolint:tagliatelle // JFrog's field name
}

// UploadMetadata is the catalogue's UploadMetadata.
//
//nolint:tagliatelle // JFrog's camelCase field names
type UploadMetadata struct {
	RepoPath             RepoPath `json:"repoPath"`
	ContentLength        int64    `json:"contentLength"`
	LastModified         int64    `json:"lastModified"`
	TrustServerChecksums bool     `json:"trustServerChecksums"`
	ServletContextURL    string   `json:"servletContextUrl"`
	SkipJarIndexing      bool     `json:"skipJarIndexing"`
	DisableRedirect      bool     `json:"disableRedirect"`
	RepoType             int      `json:"repoType"`
}

// RepoPath is the catalogue's RepoPath.
//
//nolint:tagliatelle // JFrog's camelCase field names
type RepoPath struct {
	Key      string `json:"key"`
	Path     string `json:"path"`
	ID       string `json:"id"`
	IsRoot   bool   `json:"isRoot"`
	IsFolder bool   `json:"isFolder"`
}

// Header is the catalogue's Header.
type Header struct {
	Value []string `json:"value"`
}

// UserContext is the catalogue's UserContext.
//
//nolint:tagliatelle // JFrog's camelCase field names
type UserContext struct {
	ID      string `json:"id"`
	IsToken bool   `json:"isToken"`
	Realm   string `json:"realm"`
}

// repoType is the catalogue's RepoType of a class; 0, unspecified, for a
// class it does not name.
func repoType(c repo.Class) int {
	switch c {
	case repo.Local:
		return 1
	case repo.Remote:
		return 2
	case repo.Federated:
		return 3
	}
	return 0
}

// servletContextURL is the Artifactory URL under base_url, as JFrog's
// servletContextUrl names its own; empty without a base URL.
func servletContextURL(baseURL string) string {
	if baseURL == "" {
		return ""
	}
	return strings.TrimSuffix(baseURL, "/") + "/artifactory"
}

// afterCreateRequest builds AFTER_CREATE's input from a queued
// artifact.deployed or artifact.cached item. userContext.isToken is false
// and realm "internal" [I]: the committed event keeps neither how the
// actor authenticated nor where it is defined.
func afterCreateRequest(_ context.Context, s *Service, it Item) (json.RawMessage, error) {
	var e artapi.ArtifactEvent
	if err := json.Unmarshal(it.Event, &e); err != nil {
		return nil, fmt.Errorf("decode queued artifact event: %w", err)
	}
	req := AfterCreateRequest{
		Metadata: UploadMetadata{
			RepoPath: RepoPath{
				Key: e.Item.Repository.Key, Path: e.Item.Path, ID: e.Item.Repository.Key + ":" + e.Item.Path,
				IsRoot: e.Item.Path == "", IsFolder: e.Item.Folder,
			},
			ContentLength:     e.Size,
			LastModified:      millis(it.At),
			ServletContextURL: servletContextURL(s.BaseURL),
			RepoType:          repoType(it.Class),
		},
		Headers:     map[string]Header{},
		UserContext: UserContext{ID: principal(e.Actor), Realm: "internal"},
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("encode AFTER_CREATE request: %w", err)
	}
	return raw, nil
}

// millis is t in epoch milliseconds; 0 for the zero time.
func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

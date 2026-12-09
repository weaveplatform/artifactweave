package afteraction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The after-actions of copies, moves and deletes (HOOK-04).
const (
	afterCopy   = "AFTER_COPY"
	afterMove   = "AFTER_MOVE"
	afterDelete = "AFTER_DELETE"
)

// errTransient is a run-time input that could not be built for a reason
// that may pass, such as a store failure: the item goes back to the queue
// rather than failing for good.
var errTransient = errors.New("after-action input not built")

// errNoSource is a queued copy or move event without its source, which
// transferredItem never queues; it fails the item for good.
var errNoSource = errors.New("queued transfer event has no source")

// transferredItem decodes an artifact.copied or artifact.moved event. Its
// subject is the source, which a worker's filter matches as BEFORE_COPY's
// and BEFORE_MOVE's do [I]; each landed item triggers, folders included,
// as each planned item runs the before-action. An event without a source
// triggers nothing.
func transferredItem(payload []byte) (subject, bool, error) {
	var e artapi.ArtifactEvent
	if err := json.Unmarshal(payload, &e); err != nil {
		return subject{}, false, fmt.Errorf("decode artifact event: %w", err)
	}
	if e.Source == nil || e.Source.Repository.Key == "" || e.Item.Repository.Key == "" {
		return subject{}, false, nil
	}
	return subject{repoKey: e.Source.Repository.Key, path: e.Source.Path, actor: e.Actor}, true, nil
}

// deletedFile decodes an artifact.deleted event: every removed file
// triggers AFTER_DELETE, whatever removed it, a client, a repository's
// removal or an archive move [I], because the event is the committed fact.
// A raw cache representation (Variant set) has no item behind it and
// triggers nothing [I], as it triggers no AFTER_CREATE.
func deletedFile(payload []byte) (subject, bool, error) {
	var e artapi.ArtifactEvent
	if err := json.Unmarshal(payload, &e); err != nil {
		return subject{}, false, fmt.Errorf("decode artifact event: %w", err)
	}
	if e.Item.Folder || e.Item.Variant != "" || e.Item.Repository.Key == "" {
		return subject{}, false, nil
	}
	return subject{
		repoKey: e.Item.Repository.Key, path: e.Item.Path, actor: e.Actor, owner: e.Item.Repository.ProjectKey,
	}, true, nil
}

// AfterTransferRequest is AFTER_COPY's and AFTER_MOVE's input as the
// catalogue types them: the source item, where it landed, and the landed
// item's properties.
//
//nolint:tagliatelle // JFrog's camelCase field names
type AfterTransferRequest struct {
	// Metadata describes the source: its repoPath is where the item was.
	Metadata       UploadMetadata `json:"metadata"`
	TargetRepoPath RepoPath       `json:"targetRepoPath"`
	// ArtifactProperties are the landed item's properties as they are when
	// the worker runs [I]: empty when it has none, absent when it is gone
	// by then.
	// A pointer, since omitempty would drop an empty map too.
	ArtifactProperties *map[string]PropertyValue `json:"artifactProperties,omitempty"`
	UserContext        UserContext               `json:"userContext"`
}

// PropertyValue is the catalogue's PropertyValue.
type PropertyValue struct {
	Value []string `json:"value"`
}

// DeleteMetadata is the catalogue's DeleteMetadata.
//
//nolint:tagliatelle // JFrog's camelCase field names
type DeleteMetadata struct {
	RepoPath                   RepoPath `json:"repoPath"`
	RepoType                   int      `json:"repoType"`
	TriggerMetadataCalculation bool     `json:"triggerMetadataCalculation"`
	AllowAsyncDelete           bool     `json:"allowAsyncDelete"`
	// SkipTrashcan is false [I]: the committed event does not keep
	// whether the file went to the trash can.
	SkipTrashcan    bool `json:"skipTrashcan"`
	IsTriggeredByGc bool `json:"isTriggeredByGc"`
	TriggeredByMove bool `json:"triggeredByMove"`
}

// AfterDeleteRequest is AFTER_DELETE's input as the catalogue types it.
//
//nolint:tagliatelle // JFrog's camelCase field names
type AfterDeleteRequest struct {
	Metadata    DeleteMetadata `json:"metadata"`
	UserContext UserContext    `json:"userContext"`
}

// newRepoPath is the catalogue's RepoPath of a in the event.
func newRepoPath(a artapi.EventArtifact) RepoPath {
	return RepoPath{
		Key: a.Repository.Key, Path: a.Path, ID: a.Repository.Key + ":" + a.Path,
		IsRoot: a.Path == "", IsFolder: a.Folder,
	}
}

// afterTransferRequest builds AFTER_COPY's or AFTER_MOVE's input from a
// queued artifact.copied or artifact.moved item, reading the landed item's
// properties now, outside any transaction.
func afterTransferRequest(ctx context.Context, s *Service, it Item) (json.RawMessage, error) {
	var e artapi.ArtifactEvent
	if err := json.Unmarshal(it.Event, &e); err != nil {
		return nil, fmt.Errorf("decode queued artifact event: %w", err)
	}
	if e.Source == nil {
		return nil, errNoSource
	}
	size := e.Size
	if e.Item.Folder {
		size = 0
	}
	req := AfterTransferRequest{
		Metadata: UploadMetadata{
			RepoPath:          newRepoPath(*e.Source),
			ContentLength:     size,
			LastModified:      millis(it.At),
			ServletContextURL: servletContextURL(s.BaseURL),
			RepoType:          repoType(it.Class),
		},
		TargetRepoPath: newRepoPath(e.Item),
		UserContext:    UserContext{ID: principal(e.Actor), Realm: "internal"},
	}
	if s.Properties != nil {
		props, err := s.Properties.Properties(ctx, e.Item.Repository.Key, e.Item.Cached, e.Item.Path)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("%w: properties of %s/%s: %w", errTransient, e.Item.Repository.Key, e.Item.Path, err)
		default:
			// An item without properties sends {}, as the catalogue's
			// sample has the member: only a landed item that is gone has
			// none to read.
			landed := make(map[string]PropertyValue, len(props))
			for k, v := range props {
				landed[k] = PropertyValue{Value: v}
			}
			req.ArtifactProperties = &landed
		}
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("encode %s request: %w", it.Action, err)
	}
	return raw, nil
}

// afterDeleteRequest builds AFTER_DELETE's input from a queued
// artifact.deleted item.
func afterDeleteRequest(_ context.Context, _ *Service, it Item) (json.RawMessage, error) {
	var e artapi.ArtifactEvent
	if err := json.Unmarshal(it.Event, &e); err != nil {
		return nil, fmt.Errorf("decode queued artifact event: %w", err)
	}
	req := AfterDeleteRequest{
		Metadata: DeleteMetadata{
			RepoPath: newRepoPath(e.Item), RepoType: repoType(it.Class), TriggerMetadataCalculation: true,
		},
		UserContext: UserContext{ID: principal(e.Actor), Realm: "internal"},
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("encode AFTER_DELETE request: %w", err)
	}
	return raw, nil
}

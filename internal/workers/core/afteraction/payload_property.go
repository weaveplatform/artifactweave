package afteraction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The after-actions of property changes (HOOK-05).
const (
	afterPropertyCreate = "AFTER_PROPERTY_CREATE"
	afterPropertyDelete = "AFTER_PROPERTY_DELETE"
)

// changedProperty decodes a property.added or property.deleted event: each
// committed key transition triggers, whichever API or operation made it (a
// property edit, a deploy's matrix parameters, a copy's properties, a
// format's own annotations) [I], because the event is the committed fact.
// Folders and a repository's root trigger as files do; a raw cache
// representation has no properties and never appears.
func changedProperty(payload []byte) (subject, bool, error) {
	var e artapi.PropertyEvent
	if err := json.Unmarshal(payload, &e); err != nil {
		return subject{}, false, fmt.Errorf("decode property event: %w", err)
	}
	if e.Item.Repository.Key == "" || e.Item.Variant != "" || e.Property == "" {
		return subject{}, false, nil
	}
	return subject{repoKey: e.Item.Repository.Key, path: e.Item.Path, actor: e.Actor}, true, nil
}

// ItemInfo is the catalogue's ItemInfo.
//
//nolint:tagliatelle // JFrog's camelCase field names
type ItemInfo struct {
	RepoPath     RepoPath `json:"repoPath"`
	Name         string   `json:"name"`
	Created      int64    `json:"created"`
	LastModified int64    `json:"lastModified"`
}

// AfterPropertyDeleteRequest is AFTER_PROPERTY_DELETE's input as the
// catalogue types it: the item and the key removed.
//
//nolint:tagliatelle // JFrog's camelCase field names
type AfterPropertyDeleteRequest struct {
	Metadata    UploadMetadata `json:"metadata"`
	UserContext UserContext    `json:"userContext"`
	// ItemInfo's created is 0 and its lastModified the change's commit
	// time [I]: the committed event keeps neither of the item's times.
	ItemInfo ItemInfo `json:"itemInfo"`
	Name     string   `json:"name"`
}

// AfterPropertyCreateRequest is AFTER_PROPERTY_CREATE's input as the
// catalogue types it: AfterPropertyDeleteRequest and the key's values.
type AfterPropertyCreateRequest struct {
	AfterPropertyDeleteRequest

	// Values are the key's values when the worker runs, read then because
	// the event carries no values, which keeps them out of the outbox that
	// also feeds webhooks (decision 0011). A key removed since, or an item
	// deleted since, runs with none [I].
	Values []string `json:"values"`
}

// afterPropertyRequest builds AFTER_PROPERTY_CREATE's or
// AFTER_PROPERTY_DELETE's input from a queued property event, reading a
// created key's values now, outside any transaction. A failure to read
// them is retried (errTransient).
func afterPropertyRequest(ctx context.Context, s *Service, it Item) (json.RawMessage, error) {
	var e artapi.PropertyEvent
	if err := json.Unmarshal(it.Event, &e); err != nil {
		return nil, fmt.Errorf("decode queued property event: %w", err)
	}
	name := ""
	if e.Item.Path != "" {
		name = path.Base(e.Item.Path)
	}
	at := millis(it.At)
	req := AfterPropertyDeleteRequest{
		Metadata: UploadMetadata{
			RepoPath:          newRepoPath(e.Item),
			LastModified:      at,
			ServletContextURL: servletContextURL(s.BaseURL),
			RepoType:          repoType(it.Class),
		},
		UserContext: UserContext{ID: principal(e.Actor), Realm: "internal"},
		ItemInfo:    ItemInfo{RepoPath: newRepoPath(e.Item), Name: name, LastModified: at},
		Name:        e.Property,
	}
	var out any = req
	if it.Action == afterPropertyCreate {
		values, err := s.propertyValues(ctx, e.Item, e.Property)
		if err != nil {
			return nil, err
		}
		out = AfterPropertyCreateRequest{AfterPropertyDeleteRequest: req, Values: values}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encode %s request: %w", it.Action, err)
	}
	return raw, nil
}

// propertyValues reads key's values on a now; none when the item or the
// key is gone, or no reader is configured.
func (s *Service) propertyValues(ctx context.Context, a artapi.EventArtifact, key string) ([]string, error) {
	if s.Properties == nil {
		return []string{}, nil
	}
	props, err := s.Properties.Properties(ctx, a.Repository.Key, a.Cached, a.Path)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return []string{}, nil
	case err != nil:
		return nil, fmt.Errorf("%w: properties of %s/%s: %w", errTransient, a.Repository.Key, a.Path, err)
	}
	// Never nil: a worker reads values: [] for a key that is gone.
	return append(make([]string, 0, len(props[key])), props[key]...), nil
}

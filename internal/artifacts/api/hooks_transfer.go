package api

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// The copy, move and delete before-actions (HOOK-04). Copy and move return
// the bare PROCEED/STOP/WARN family, delete its own BEFORE_DELETE_* family;
// the gate reads both, so the item service only names the action.
const (
	// ActionBeforeCopy runs once per item a copy plans to land, file or
	// folder, while the copy is planned and outside its transaction.
	ActionBeforeCopy = "BEFORE_COPY"
	// ActionBeforeMove runs once per item a move plans to land, as
	// ActionBeforeCopy does for a copy.
	ActionBeforeMove = "BEFORE_MOVE"
	// ActionBeforeDelete runs before a delete removes anything: for its
	// target and each file below it.
	ActionBeforeDelete = "BEFORE_DELETE"
)

// TransferPayload is BEFORE_COPY's and BEFORE_MOVE's input (the catalogue's
// BeforeCopyRequest and BeforeMoveRequest): the source item, where it
// lands, and the source's properties.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type TransferPayload struct {
	// Metadata describes the source item: its repoPath is where it is now.
	Metadata       UploadMetadata               `json:"metadata"`
	TargetRepoPath GateRepoPath                 `json:"targetRepoPath"`
	Properties     map[string]GatePropertyValue `json:"properties"`
	UserContext    GateUserContext              `json:"userContext"`
	// Class is the class of the source repository, which the gate's filter
	// matches; workers never see it.
	Class repo.Class `json:"-"`
}

// GateClass returns the class of the source repository.
func (p TransferPayload) GateClass() repo.Class { return p.Class }

// DeleteMetadata is BEFORE_DELETE's and AFTER_DELETE's metadata (the
// catalogue's DeleteMetadata): the item being deleted and how.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type DeleteMetadata struct {
	RepoPath GateRepoPath `json:"repoPath"`
	RepoType int          `json:"repoType"`
	// TriggerMetadataCalculation is always true: every delete runs its
	// format's hooks, which recalculate the package's metadata [I].
	TriggerMetadataCalculation bool `json:"triggerMetadataCalculation"`
	// AllowAsyncDelete is always false: a delete finishes before it is
	// answered.
	AllowAsyncDelete bool `json:"allowAsyncDelete"`
	// SkipTrashcan is true when the item does not go to the trash can: the
	// can is off, or the item is a remote repository's cache.
	SkipTrashcan bool `json:"skipTrashcan"`
	// IsTriggeredByGc and TriggeredByMove are always false: garbage
	// collection and a move's removal of its source run no delete worker.
	IsTriggeredByGc bool `json:"isTriggeredByGc"`
	TriggeredByMove bool `json:"triggeredByMove"`
}

// DeletePayload is BEFORE_DELETE's input (the catalogue's
// BeforeDeleteRequest).
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type DeletePayload struct {
	Metadata    DeleteMetadata  `json:"metadata"`
	UserContext GateUserContext `json:"userContext"`
	ItemInfo    GateItemInfo    `json:"itemInfo"`
	// Class is the class of the repository deleted from, for the gate's
	// filter; workers never see it.
	Class repo.Class `json:"-"`
}

// GateClass returns the class of the repository deleted from.
func (p DeletePayload) GateClass() repo.Class { return p.Class }

// PropertyReader reads an item's properties for another module, without a
// caller's permission: the workers module reads a landed item's properties
// when an AFTER_COPY or AFTER_MOVE worker runs (HOOK-04), and an item's
// current values of a key when an AFTER_PROPERTY_CREATE worker runs
// (HOOK-05), as the workers it runs were saved by an administrator. cached
// reads a remote repository's cache. kernel.ErrNotFound when no item is at
// path in repoKey.
type PropertyReader interface {
	Properties(ctx context.Context, repoKey string, cached bool, path string) (map[string][]string, error)
}

package api

import (
	"context"
	"time"
)

// MaxAQLQueryLength is the supported length of an AQL query in characters.
const MaxAQLQueryLength = 6000

// ArchiveItemQuery selects stored files in the supplied project scope. An
// empty project admits repositories across projects.
type ArchiveItemQuery struct {
	AQL        string
	ProjectKey string
	At         time.Time
	// Visit streams bounded pages to the enclosing transaction. With a
	// visitor the reader returns no accumulated rows.
	Visit func(ArchiveItem) error
	// Probe checks one previously selected path against the current
	// predicates, independently of the original positional window.
	Probe *ArchiveItem
}

// ArchiveItem is the metadata projection made available to archive selection.
type ArchiveItem struct {
	ID         int64
	Repository string
	Path       string
	Parent     string
	Size       int64
	SHA256     string
	Updated    time.Time
}

// ArchiveItemReader evaluates items.find through the hot item index.
type ArchiveItemReader func(context.Context, ArchiveItemQuery) ([]ArchiveItem, error)

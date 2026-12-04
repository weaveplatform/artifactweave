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
}

// ArchiveItem is the metadata projection made available to archive selection.
type ArchiveItem struct {
	ID         int64
	Repository string
	Path       string
	Parent     string
	Size       int64
}

// ArchiveItemReader evaluates items.find through the hot item index.
type ArchiveItemReader func(context.Context, ArchiveItemQuery) ([]ArchiveItem, error)

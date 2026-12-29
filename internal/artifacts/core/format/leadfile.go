package format

import (
	"context"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// LeadKind is how a package type's lead file, the one file that stands for
// a package version, is found (artifacts/api.LeadFiles).
type LeadKind int

const (
	// LeadNone is a type the lead file operation does not know. It is the
	// zero value, so a type nobody classified answers as a missing package
	// rather than with a file some other rule picked.
	LeadNone LeadKind = iota
	// LeadUnsupported is a type 7.x answers 501 for.
	LeadUnsupported
	// LeadIndexed is a type whose cleanup lead is its lead file.
	LeadIndexed
	// LeadFound is a type without a package index, whose Handler is a
	// LeadFinder.
	LeadFound
)

// LeadFinder finds the lead file of a version in a type that keeps no
// package index. It is apart from CleanupLeadResolver so that no cleanup
// selection changes when a type gains one.
//
// Every format embeds generic's Handler and with it generic's FindLead, so
// that a Handler is a LeadFinder says nothing about its type: only a type
// classified LeadFound may be asked.
type LeadFinder interface {
	// FindLead returns the lead file's path, kernel.ErrNotFound when no
	// file the caller may read is one.
	FindLead(ctx context.Context, q LeadQuery) (string, error)
}

// LeadQuery is one version looked for in one repository.
type LeadQuery struct {
	Items port.ItemStore
	Blobs Blobs
	// Repo and Cached name the item tree to look in.
	Repo   string
	Cached bool
	// Name and Version are as the client sent them, unchecked.
	Name, Version string
	// Readable reports whether the caller may read the file at a path.
	Readable func(path string) bool
}

// File returns path when it is a file the caller may read, else
// kernel.ErrNotFound.
func (q LeadQuery) File(ctx context.Context, path string) (string, error) {
	if _, _, _, err := kernel.SplitItemPath(path); err != nil || !q.Readable(path) {
		return "", kernel.ErrNotFound
	}
	it, err := q.Items.Get(ctx, q.Repo, q.Cached, path)
	if err != nil {
		return "", fmt.Errorf("lead file %s:%s: %w", q.Repo, path, err)
	}
	if it.Folder {
		return "", kernel.ErrNotFound
	}
	return path, nil
}

// First returns the bytewise first file directly in folder that the caller
// may read and match accepts, else kernel.ErrNotFound. match is never asked
// about a file the caller may not read, since how long it takes, or that it
// fails, would tell the caller of the file.
func (q LeadQuery) First(
	ctx context.Context, folder string, match func(context.Context, model.Item) (bool, error),
) (string, error) {
	// SplitItemPath ignores outer slashes, which would let "/a" name the
	// package a.
	if _, _, _, err := kernel.SplitItemPath(folder); err != nil || strings.Trim(folder, "/") != folder {
		return "", kernel.ErrNotFound
	}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		items, next, err := q.Items.Children(ctx, q.Repo, q.Cached, folder, page)
		if err != nil {
			return "", fmt.Errorf("lead files in %s:%s: %w", q.Repo, folder, err)
		}
		for _, it := range items {
			if it.Folder || !q.Readable(it.FullPath()) {
				continue
			}
			ok, err := match(ctx, it)
			if err != nil {
				return "", err
			}
			if ok {
				return it.FullPath(), nil
			}
		}
		if next == "" {
			return "", kernel.ErrNotFound
		}
		page.After = next
	}
}

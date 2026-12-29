package composer

import (
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// FindLead returns the archive in the package's folder whose composer.json,
// read as Inspect reads it, gives the version (format.LeadFinder). A
// deployed archive's file name says nothing certain about its version, so
// the content decides. A remote's cache keeps each archive where the
// protocol puts it, <name>/<version>.zip, after the same check.
func (Handler) FindLead(ctx context.Context, q format.LeadQuery) (string, error) {
	if !ValidName(q.Name) || !ValidVersion(q.Version) {
		return "", kernel.ErrNotFound
	}
	if q.Cached {
		return q.File(ctx, q.Name+"/"+q.Version+".zip") //nolint:wrapcheck // the query names the file
	}
	return q.First(ctx, q.Name, func(ctx context.Context, it model.Item) (bool, error) { //nolint:wrapcheck // the query names the folder
		return holds(ctx, q, it)
	})
}

// holds reports whether it is the archive of q's version. An archive that
// is not valid, stored before the format checked it, is no version's.
func holds(ctx context.Context, q format.LeadQuery, it model.Item) (bool, error) {
	if !HostedPath(it.FullPath(), q.Name) {
		return false, nil
	}
	properties, err := q.Items.Properties(ctx, it.ID)
	if err != nil {
		return false, fmt.Errorf("composer lead properties %s: %w", it.FullPath(), err)
	}
	override := ""
	if values := properties["composer.version"]; len(values) == 1 {
		override = values[0]
	}
	// ParseArchive refuses an archive whose own version is not the
	// override, so this one cannot be q's and need not be read.
	if override != "" && override != q.Version {
		return false, nil
	}
	body, info, err := q.Blobs.Open(ctx, it.Actual.SHA256)
	if err != nil {
		return false, fmt.Errorf("open composer lead %s: %w", it.FullPath(), err)
	}
	defer body.Close()
	p, err := ParseArchive(ctx, body, info.Size, override)
	switch {
	// A failed read is the server's fault: taking it for an invalid archive
	// would name another file, or none, as the lead.
	case errors.Is(err, errArchiveIncomplete), ctx.Err() != nil:
		return false, fmt.Errorf("read composer lead %s: %w", it.FullPath(), errors.Join(err, ctx.Err()))
	case err != nil:
		return false, nil
	}
	return p.Name == q.Name && p.Version == q.Version, nil
}

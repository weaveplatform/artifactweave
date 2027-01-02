package swift

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
)

const (
	// MetadataProperty holds, on a release's archive, the JSON object its
	// publisher sent as the metadata part of the publish form.
	MetadataProperty = "swift.metadata"
	// RepositoryURLProperty holds, on a release's archive, the repository
	// URLs its metadata declares, one value each, which the identifiers
	// lookup searches. It is derived: the hooks replace whatever a client
	// sets with what MetadataProperty says.
	RepositoryURLProperty = "swift.repository.url"
	// MaxIdentifiers bounds the identifiers one lookup answers. SwiftPM uses
	// one of them [I].
	MaxIdentifiers = 100
	// maxRepositoryURLs bounds the URLs one release is found under, since 64
	// KiB of metadata could otherwise add thousands of property rows [I].
	maxRepositoryURLs = 100
	// A lookup reads the releases that declare a URL a page at a time, and
	// gives up after maxLookupPages: a caller who may read none of them would
	// otherwise make the server walk them all.
	lookupPage     = 500
	maxLookupPages = 20
)

// searchable reports whether the store can find url by equality. AQL reads
// the value "*" as any value, so that one would name every package; the
// stores cut a value at model.PropertyValueMax, so a longer one would match
// another URL with the same start; and PostgreSQL refuses a NUL and invalid
// UTF-8 as text.
func searchable(url string) bool {
	return strings.TrimSpace(url) != "" && url != "*" && utf8.ValidString(url) &&
		!strings.ContainsRune(url, 0) &&
		model.TruncatePropertyValue(url, model.PropertyValueMax) == url
}

// repositoryURLs reads the URLs that metadata, the values of
// MetadataProperty, declares in the registry specification's repositoryURLs,
// each as it is written, sorted and once. ok is false for a value that is no
// JSON object, which says nothing about the release: the stores cut metadata
// longer than model.PropertyValueMax, and the URLs read from the whole of it
// at publication are still right.
func repositoryURLs(metadata []string) (urls []string, ok bool) {
	if len(metadata) == 0 {
		return nil, true
	}
	var fields map[string]json.RawMessage
	if len(metadata) != 1 || json.Unmarshal([]byte(metadata[0]), &fields) != nil || fields == nil {
		return nil, false
	}
	var declared []any
	if json.Unmarshal(fields["repositoryURLs"], &declared) != nil {
		return nil, true
	}
	for _, value := range declared {
		url, isText := value.(string)
		if !isText || !searchable(url) || slices.Contains(urls, url) {
			continue
		}
		if urls = append(urls, url); len(urls) == maxRepositoryURLs {
			break
		}
	}
	slices.Sort(urls)
	return urls, true
}

// withRepositoryURLs returns props with RepositoryURLProperty as its
// metadata declares it, without changing props.
func withRepositoryURLs(props model.Properties) model.Properties {
	urls, ok := repositoryURLs(props[MetadataProperty])
	_, present := props[RepositoryURLProperty]
	if !ok || len(urls) == 0 && !present {
		return props
	}
	out := props.Clone()
	delete(out, RepositoryURLProperty)
	if len(urls) > 0 {
		out.Set(RepositoryURLProperty, urls...)
	}
	return out
}

// deriveRepositoryURLs makes RepositoryURLProperty of it, whose properties
// are props, what its metadata declares. It writes only a difference, so a
// reindex of a right repository changes nothing.
func deriveRepositoryURLs(
	ctx context.Context, env format.Env, it model.Item, props model.Properties, at time.Time,
) error {
	urls, ok := repositoryURLs(props[MetadataProperty])
	have := slices.Sorted(slices.Values(props[RepositoryURLProperty]))
	if !ok || slices.Equal(have, urls) {
		return nil
	}
	return setRepositoryURLs(ctx, env, it, urls, at)
}

func setRepositoryURLs(ctx context.Context, env format.Env, it model.Item, urls []string, at time.Time) error {
	var set model.Properties
	if len(urls) > 0 {
		set = model.Properties{RepositoryURLProperty: urls}
	}
	err := env.Store.Items().PatchProperties(ctx, it.ID, set, []string{RepositoryURLProperty}, at)
	if err != nil {
		return fmt.Errorf("swift: repository URLs of %s: %w", it.FullPath(), err)
	}
	return nil
}

// Annotated puts RepositoryURLProperty back to what the release's metadata
// declares when a change names it, whoever made the change. It is not
// refused, because replication and a Smart Remote copy a file's properties,
// this one among them, through the same change. A change of the metadata
// alone is followed at the next reindex.
func (Handler) Annotated(
	ctx context.Context, env format.Env, c repo.Config, it model.Item, a format.Annotation,
) error {
	_, set := a.Set[RepositoryURLProperty]
	if !set && !slices.Contains(a.Removed, RepositoryURLProperty) || !isRelease(c, it) {
		return nil
	}
	return relink(ctx, env, it, a.At)
}

// relink is deriveRepositoryURLs from the properties the store holds.
func relink(ctx context.Context, env format.Env, it model.Item, at time.Time) error {
	props, err := env.Store.Items().Properties(ctx, it.ID)
	if err != nil {
		return fmt.Errorf("swift: release properties: %w", err)
	}
	return deriveRepositoryURLs(ctx, env, it, props, at)
}

// isRelease reports whether it is a release archive in the tree the package
// index of c reads.
func isRelease(c repo.Config, it model.Item) bool {
	if it.Folder || it.Cached != pkgindex.Stored(c).Cached {
		return false
	}
	_, ok := ParseArchivePath(it.FullPath())
	return ok
}

// FindIdentifiers returns the identifiers of the packages in c with a
// release that declares exactly url and whose archive readable admits, each
// once, sorted, and at most MaxIdentifiers. The answer is read from the
// archives themselves, so a deleted, moved or restored release needs no
// upkeep here. Once one release names a package, its others are skipped.
func FindIdentifiers(
	ctx context.Context, items port.ItemStore, c repo.Config, url string, readable func(path string) bool,
) ([]string, error) {
	if !searchable(url) {
		return nil, nil
	}
	declares := aql.And{
		aql.RepoSet{Refs: []aql.RepoRef{pkgindex.Stored(c)}},
		&aql.FieldCriterion{Field: aql.FieldType, Op: aql.OpEq, Text: "file"},
		&aql.PropertyCriterion{Part: aql.PartPair, Key: RepositoryURLProperty, Op: aql.OpEq, Value: url},
	}
	var out []string
	var after aql.Node
	for range maxLookupPages {
		criteria := slices.Clone(declares)
		if after != nil {
			criteria = append(criteria, after)
		}
		hits, err := items.Search(ctx, &aql.Query{
			Criteria: criteria,
			Sort:     &aql.Sort{Fields: []aql.Field{aql.FieldPath, aql.FieldName}},
			Limit:    lookupPage, HasLimit: true,
		}, aql.Options{})
		if err != nil {
			return nil, fmt.Errorf("swift: releases of a repository URL: %w", err)
		}
		named := ""
		for _, hit := range hits {
			p, ok := ParseArchivePath(hit.Item.FullPath())
			if !ok || p.ID() == named || !readable(hit.Item.FullPath()) {
				continue
			}
			named = p.ID()
			if out = append(out, named); len(out) == MaxIdentifiers {
				return out, nil
			}
		}
		if len(hits) < lookupPage {
			break
		}
		after = following(hits[len(hits)-1].Item, named)
	}
	return out, nil
}

// following holds for the releases after last in path and name order, or,
// when last is of the package named, for those of the packages after it.
func following(last model.Item, named string) aql.Node {
	later := &aql.FieldCriterion{Field: aql.FieldPath, Op: aql.OpGt, Text: last.Path}
	if p, _ := ParseArchivePath(last.FullPath()); p.ID() == named {
		return later
	}
	return aql.Or{later, aql.And{
		&aql.FieldCriterion{Field: aql.FieldPath, Op: aql.OpEq, Text: last.Path},
		&aql.FieldCriterion{Field: aql.FieldName, Op: aql.OpGt, Text: last.Name},
	}}
}

// ParseIdentifier splits a registry identifier, <scope>.<name>, into the
// package it names, and is false for anything the specification's grammar
// does not allow.
func ParseIdentifier(id string) (Package, bool) {
	scope, name, found := strings.Cut(id, ".")
	return Package{Scope: scope, Name: name}, found && ValidScope(scope) && ValidName(name)
}

var _ format.Annotator = Handler{}

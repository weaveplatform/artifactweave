package onemodel

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/graph-gophers/graphql-go"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// bundleQueries resolves ReleaseBundleVersionQueries.
type bundleQueries struct {
	// versions is nil on a server without release bundles v2.
	versions releasesapi.VersionReader
	evidence *evidenceQueries
}

// GetVersion resolves getVersion. A caller without Read on the version is
// told that, and the same whether or not it exists.
func (q *bundleQueries) GetVersion(ctx context.Context, args struct {
	Name, Version             string
	RepositoryKey, ProjectKey *string
},
) (*bundleVersion, error) {
	a := &arguments{}
	name, version := a.text("name", &args.Name), a.text("version", &args.Version)
	repositoryKey, projectKey := a.text("repositoryKey", args.RepositoryKey), a.text("projectKey", args.ProjectKey)
	if a.err != nil {
		return nil, a.err
	}
	if name == "" || version == "" {
		return nil, invalid("subject path contains invalid path segments")
	}
	repository, err := storingRepository(repositoryKey, projectKey)
	if err != nil {
		return nil, err
	}
	if q.versions == nil {
		return nil, invalid("Release bundles are not supported by this server")
	}
	if err := spend(ctx); err != nil {
		return nil, err
	}
	asked := releasesapi.VersionView{Repository: repository, Name: name, Version: version}
	view, err := q.versions.Version(ctx, repository, name, version)
	if err != nil {
		return nil, unread(asked, err)
	}
	return &bundleVersion{
		queries: q, view: view, CreatedBy: optional(view.CreatedBy), CreatedAt: date(view.Created),
	}, nil
}

// storingRepository is the repository the two keys choose. It is decided
// from the keys alone: a key that is no storing repository's is answered as
// one that does not exist, whoever asks and whether or not it does.
func storingRepository(repositoryKey, projectKey string) (string, error) {
	if projectKey == "default" {
		projectKey = ""
	}
	own := artifactsapi.StoringRepositoryKey(projectKey)
	switch {
	case repositoryKey == "":
		return own, nil
	case projectKey != "" && repositoryKey != own && repositoryKey != projectKey+"-application-versions":
		return "", invalid("repositoryKey and projectKey refer to different projects")
	case !artifactsapi.IsStoringRepositoryKey(repositoryKey):
		// An application's repository among them, which holds nothing
		// before P25.
		return "", invalid("Repository %s not found", repositoryKey)
	}
	return repositoryKey, nil
}

// unread turns the version reader's errors that the caller caused into
// refusals and returns any other as it is.
func unread(v releasesapi.VersionView, err error) error {
	switch {
	case errors.Is(err, kernel.ErrForbidden):
		return invalid("no read permission for the repository: %s, path: %s/%s", v.Repository, v.Name, v.Version)
	case errors.Is(err, releasesapi.ErrNoRepository):
		return invalid("Repository %s not found", v.Repository)
	case errors.Is(err, kernel.ErrNotFound):
		return invalid("Release bundle version %s/%s not found", v.Name, v.Version)
	}
	return err
}

// bundleVersion resolves ReleaseBundleVersion.
type bundleVersion struct {
	queries *bundleQueries
	view    releasesapi.VersionView

	CreatedBy *string
	CreatedAt *dateText
}

// bundleEvidenceArgs are the arguments of the three evidenceConnections
// below a version. Each has an input type of its own in the schema.
// includeRevoked has a default there, for which the library takes no
// pointer, and a client may still write null.
type bundleEvidenceArgs struct {
	Where *struct{ IncludeRevoked graphql.NullBool }
	First *int32
	After *cursorText
}

func (a bundleEvidenceArgs) revoked() bool {
	return a.Where != nil && isTrue(a.Where.IncludeRevoked.Value)
}

// about is the page of the evidence about one file.
func (a bundleEvidenceArgs) about(ctx context.Context, q *evidenceQueries, file evidenceapi.Query) (*connection, error) {
	if err := unnested(ctx); err != nil {
		return nil, err
	}
	file.IncludeRevoked = a.revoked()
	return q.search(ctx, file, a.First, a.After)
}

// EvidenceConnection resolves evidenceConnection: the evidence about the
// version's signed statement. A draft has neither.
func (v *bundleVersion) EvidenceConnection(ctx context.Context, args bundleEvidenceArgs) (*connection, error) {
	return args.about(ctx, v.queries.evidence, evidenceapi.Query{
		Repository: v.view.Repository, Path: v.view.ManifestPath, SHA256: v.view.ManifestSHA256,
	})
}

// FromBuilds resolves fromBuilds, null for a version made from none.
func (v *bundleVersion) FromBuilds(ctx context.Context) (*[]*bundleBuild, error) {
	if err := spend(ctx); err != nil {
		return nil, err
	}
	builds, err := v.queries.versions.Builds(ctx, v.view)
	if err != nil {
		return nil, unread(v.view, err)
	}
	if len(builds) == 0 {
		return nil, nil //nolint:nilnil // the field's null
	}
	out := make([]*bundleBuild, 0, len(builds))
	for _, b := range builds {
		out = append(out, &bundleBuild{
			queries: v.queries.evidence, run: b, Name: optional(b.Name), Number: optional(b.Number),
			StartedAt: date(b.Started), RepositoryKey: optional(b.Repository),
		})
	}
	return &out, nil
}

// bundleBuild resolves ReleaseBundleVersionBuild.
type bundleBuild struct {
	queries *evidenceQueries
	run     releasesapi.VersionBuild

	Name, Number  *string
	StartedAt     *dateText
	RepositoryKey *string
}

// EvidenceConnection resolves evidenceConnection: the evidence about the
// run's document in the build-info repository it was read from, which may be
// another project's than the version's. The document is named by its path
// and not by a build-version's id, in which a number that holds a slash
// would read as another build's.
func (b *bundleBuild) EvidenceConnection(ctx context.Context, args bundleEvidenceArgs) (*connection, error) {
	return args.about(ctx, b.queries, evidenceapi.Query{
		Repository: b.run.Repository, Path: artifactsapi.BuildDocumentPath(b.run.Name, b.run.Number, b.run.Started),
	})
}

// ArtifactsConnection resolves artifactsConnection: a page of the version's
// files by path. With hasEvidence each of them is judged before the page is
// cut, so that a page is full and the count is of what was asked for.
func (v *bundleVersion) ArtifactsConnection(ctx context.Context, args struct {
	Where *struct{ HasEvidence *bool }
	First *int32
	After *cursorText
},
) (*artifactConnection, error) {
	from, err := artifactsBefore(args.After)
	if err != nil {
		return nil, err
	}
	var (
		limit = pageSize(args.First)
		found []releasesapi.VersionArtifact
		total int
	)
	if args.Where != nil && args.Where.HasEvidence != nil {
		found, total, err = v.evidenced(ctx, *args.Where.HasEvidence, from, limit)
	} else if err = spend(ctx); err == nil {
		found, total, err = v.queries.versions.Artifacts(ctx, v.view, from, limit)
	}
	if err != nil {
		return nil, unread(v.view, err)
	}

	shared := &artifactEvidence{queries: v.queries.evidence, subjects: subjectsOf(found)}
	edges := make([]*artifactEdge, 0, len(found))
	for i, a := range found {
		cursor := artifactCursor(from + i + 1)
		edges = append(edges, &artifactEdge{Node: newBundleArtifact(a, shared.subjects[i], shared), Cursor: &cursor})
	}
	c := &artifactConnection{
		TotalCount: int32(total), //nolint:gosec // no create records two thousand million files
		Edges:      &edges,
		PageInfo:   &pageInfo{HasNextPage: from+len(found) < total, HasPreviousPage: from > 0},
	}
	if len(edges) > 0 {
		c.PageInfo.StartCursor, c.PageInfo.EndCursor = edges[0].Cursor, edges[len(edges)-1].Cursor
	}
	return c, nil
}

// evidenced is one page of the files that have evidence the caller may read,
// or of those that have none, and how many there are. It walks the whole
// version in groups of as many subjects as one batch read takes; each group
// costs one read of the request's budget, and more when it has more than 100
// records, which bounds the walk. Evidence that was revoked does not count
// [I].
func (v *bundleVersion) evidenced(
	ctx context.Context, want bool, from, limit int,
) (page []releasesapi.VersionArtifact, total int, err error) {
	for at := 0; ; at += evidenceapi.MaxDocuments {
		// bySubjects takes the group's read, and without one left the
		// files are not read either.
		if err := unspent(ctx); err != nil {
			return nil, 0, err
		}
		group, files, err := v.queries.versions.Artifacts(ctx, v.view, at, evidenceapi.MaxDocuments)
		if err != nil {
			return nil, 0, err //nolint:wrapcheck // unread matches it
		}
		subjects := subjectsOf(group)
		about, err := v.queries.evidence.bySubjects(ctx, subjects, evidenceapi.Query{})
		if err != nil {
			return nil, 0, err
		}
		for i, a := range group {
			if (len(about[subjects[i]]) > 0) != want {
				continue
			}
			if total >= from && len(page) < limit {
				page = append(page, a)
			}
			total++
		}
		if at+evidenceapi.MaxDocuments >= files {
			return page, total, nil
		}
	}
}

// bySubjects is the evidence of many files. It takes the cost from the
// request's budget, one read before the load and the rest once its records
// are counted, and runs alone among the request's loads (budget.loading).
func (q *evidenceQueries) bySubjects(
	ctx context.Context, subjects []evidenceapi.SubjectRef, query evidenceapi.Query,
) (map[evidenceapi.SubjectRef][]evidenceapi.Evidence, error) {
	done, err := loadAlone(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if err := spend(ctx); err != nil {
		return nil, err
	}
	found, err := q.reader.BySubjects(ctx, subjects, query)
	if err != nil {
		return nil, refused(err)
	}
	n := 0
	for _, records := range found {
		n += len(records)
	}
	if err := spendLoaded(ctx, n); err != nil {
		return nil, err
	}
	return found, nil
}

// subjectsOf is what the evidence of each of files is about: the file the
// version took it from, with the content the version holds [I].
func subjectsOf(files []releasesapi.VersionArtifact) []evidenceapi.SubjectRef {
	out := make([]evidenceapi.SubjectRef, 0, len(files))
	for _, a := range files {
		out = append(out, evidenceapi.SubjectRef{Repository: a.SourceRepository, Path: a.Path, SHA256: a.SHA256})
	}
	return out
}

// artifactCursor is the cursor after the first n artifacts: the base64 of
// "artifact:<n>", the form jf writes the start of the list in.
func artifactCursor(n int) cursorText {
	return cursorText(base64.StdEncoding.EncodeToString([]byte("artifact:" + strconv.Itoa(n))))
}

// artifactsBefore is how many artifacts come before the page after a cursor.
// JFrog does not check the word before the number, and takes an empty cursor
// for the start.
func artifactsBefore(after *cursorText) (int, error) {
	if after == nil || *after == "" {
		return 0, nil
	}
	raw, err := base64.StdEncoding.DecodeString(string(*after))
	_, count, counted := strings.Cut(string(raw), ":")
	n, notNumber := strconv.ParseUint(count, 10, 31)
	if err != nil || !counted || notNumber != nil {
		return 0, invalid("failed parsing pagination cursor")
	}
	return int(n), nil //nolint:gosec // within 31 bits
}

// artifactConnection resolves ReleaseBundleVersionArtifactConnection.
type artifactConnection struct {
	TotalCount int32
	Edges      *[]*artifactEdge
	PageInfo   *pageInfo
}

type artifactEdge struct {
	Node   *bundleArtifact
	Cursor *cursorText
}

// bundleArtifact resolves ReleaseBundleVersionArtifact.
type bundleArtifact struct {
	about    evidenceapi.SubjectRef
	evidence *artifactEvidence
	size     int64

	Path                 *string
	Name                 *string
	SHA256               *sha256Text
	SourceRepositoryPath *string
	PackageType          *string
	PackageName          *string
	PackageVersion       *string
	Properties           *[]*artifactProperty
}

type artifactProperty struct {
	Key    *string
	Values *[]*string
}

func newBundleArtifact(a releasesapi.VersionArtifact, about evidenceapi.SubjectRef, evidence *artifactEvidence) *bundleArtifact {
	properties := make([]*artifactProperty, 0, len(a.Properties))
	for _, p := range a.Properties {
		values := make([]*string, 0, len(p.Values))
		for _, v := range p.Values {
			values = append(values, &v)
		}
		properties = append(properties, &artifactProperty{Key: optional(p.Key), Values: &values})
	}
	return &bundleArtifact{
		about: about, evidence: evidence, size: a.Size,
		Path: optional(a.Path), Name: optional(path.Base(a.Path)), SHA256: optional(sha256Text(a.SHA256)),
		SourceRepositoryPath: optional(a.SourceRepository + "/" + a.Path), PackageType: optional(a.PackageType),
		PackageName: optional(a.PackageName), PackageVersion: optional(a.PackageVersion), Properties: &properties,
	}
}

// Size resolves size. GraphQL's Int has 32 bits, and a wrong number would
// not show that it is one [I].
func (a *bundleArtifact) Size() (*int32, error) {
	if a.size > math.MaxInt32 {
		return nil, invalid("the size of %s is more than an Int holds", *a.SourceRepositoryPath)
	}
	size := int32(a.size) //nolint:gosec // just checked
	return &size, nil
}

// EvidenceConnection resolves evidenceConnection from the page's one read.
func (a *bundleArtifact) EvidenceConnection(ctx context.Context, args bundleEvidenceArgs) (*connection, error) {
	if err := unnested(ctx); err != nil {
		return nil, err
	}
	records, err := a.evidence.of(ctx, a.about, args.revoked())
	if err != nil {
		return nil, err
	}
	return window(ctx, records, args.First, args.After)
}

// artifactEvidence is the evidence of a page's artifacts, read together when
// the query first selects that of one: once without revoked evidence and
// once with it, whichever are asked for. It belongs to the page, and so to
// one request.
type artifactEvidence struct {
	queries  *evidenceQueries
	subjects []evidenceapi.SubjectRef

	active, all evidenceBatch
}

type evidenceBatch struct {
	once  sync.Once
	about map[evidenceapi.SubjectRef][]*evidence
	err   error
}

// of is the evidence about one of the page's artifacts, newest first.
func (e *artifactEvidence) of(ctx context.Context, about evidenceapi.SubjectRef, revoked bool) ([]*evidence, error) {
	b := &e.active
	if revoked {
		b = &e.all
	}
	b.once.Do(func() { b.about, b.err = e.read(ctx, revoked) })
	return b.about[about], b.err
}

func (e *artifactEvidence) read(ctx context.Context, revoked bool) (map[evidenceapi.SubjectRef][]*evidence, error) {
	found, err := e.queries.bySubjects(ctx, e.subjects, evidenceapi.Query{IncludeRevoked: revoked})
	if err != nil {
		return nil, err
	}
	// The records are taken in the artifacts' order and cut in groups of
	// one Documents read, so a query for every predicate makes one read for
	// each 100 records and not one for each artifact.
	type place struct {
		about  evidenceapi.SubjectRef
		record evidenceapi.Evidence
	}
	var all []place
	taken := map[evidenceapi.SubjectRef]bool{}
	for _, s := range e.subjects {
		if taken[s] {
			continue
		}
		taken[s] = true
		for _, r := range found[s] {
			all = append(all, place{about: s, record: r})
		}
	}
	out := make(map[evidenceapi.SubjectRef][]*evidence, len(found))
	for start := 0; start < len(all); start += maxFirst {
		group := all[start:min(start+maxFirst, len(all))]
		records := make([]evidenceapi.Evidence, 0, len(group))
		for _, p := range group {
			records = append(records, p.record)
		}
		for i, node := range e.queries.nodes(&page{queries: e.queries, records: records, metered: true}) {
			out[group[i].about] = append(out[group[i].about], node)
		}
	}
	return out, nil
}

// inMemory marks the cursors of window, which continue no other list.
const inMemory = "artifact-evidence"

// window is one page of records, which are newest first and then by id, with
// the arguments and answers of a search. Its cursor names the record it
// follows, so a record added or revoked in between moves no page. The
// records it answers count towards the request's budget, as a search's page
// does.
func window(ctx context.Context, records []*evidence, first *int32, after *cursorText) (*connection, error) {
	total := int32(len(records)) //nolint:gosec // they fit in memory
	c := &connection{total: &total, PageInfo: &pageInfo{}}
	if after != nil && *after != "" {
		key, err := kernel.Page{After: string(*after)}.Key(3)
		var at int64
		if err == nil {
			at, err = strconv.ParseInt(key[1], 10, 64)
		}
		if err != nil || key[0] != inMemory {
			return nil, refused(kernel.ErrInvalidCursor)
		}
		records = records[sort.Search(len(records), func(i int) bool {
			r := records[i].record
			created := r.CreatedAt.UnixMicro()
			return created < at || created == at && r.ID > key[2]
		}):]
		c.PageInfo.HasPreviousPage = true
	}
	limit := pageSize(first)
	c.PageInfo.HasNextPage = len(records) > limit
	records = records[:min(limit, len(records))]
	if err := spendAnswered(ctx, len(records)); err != nil {
		return nil, err
	}
	edges := make([]*edge, 0, len(records))
	for _, r := range records {
		cursor := cursorText(kernel.Cursor(inMemory, strconv.FormatInt(r.record.CreatedAt.UnixMicro(), 10), r.record.ID))
		edges = append(edges, &edge{Node: r, Cursor: &cursor})
	}
	c.Edges = &edges
	if len(edges) > 0 {
		c.PageInfo.StartCursor, c.PageInfo.EndCursor = edges[0].Cursor, edges[len(edges)-1].Cursor
	}
	return c, nil
}

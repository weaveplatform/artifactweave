package reader

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"slices"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	artrepo "github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/resolve"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Reader is the module's evidenceapi.Reader: the store's records, less
// those whose subject the caller may not read and those about content the
// subject's path no longer holds.
type Reader struct {
	// Store is asked for its records on each call, not when the reader is
	// built: the module is constructed before its store may be used.
	Store Records
	// Repositories gives a subject's repository its class, which a
	// permission target can name in place of a key ("ANY LOCAL").
	Repositories artifactsapi.ProjectRepositoryLookup
	Authority    authority.Authority
	// Files tells what content a subject's path holds now and opens the
	// signed documents. Nil is a server with no evidence files: no record
	// can be shown to be about present content, so none is returned.
	Files Files
	// Packages names the package version a subject's file belongs to, for
	// ByID. Nil leaves a file's name and version empty.
	Packages Versions
	// Names finds the file a query's reserved entity type and id stand for.
	// Nil matches nothing for such a query.
	Names Names
}

// Records is the part of the module's store the reader reads.
type Records interface {
	EvidenceRecords() port.EvidenceStore
}

// Files is the part of artifactsapi.EvidenceFiles the reader uses.
type Files interface {
	CurrentDigests(ctx context.Context, repository string, paths []string) (map[string]string, error)
	Open(ctx context.Context, repository, path string) (io.ReadCloser, error)
}

// Versions is artifactsapi.PackageIndex's read from a file to its package
// versions.
type Versions interface {
	VersionsOfFile(ctx context.Context, repository, path string) ([]artifactsapi.IndexVersion, error)
}

// Names is the part of resolve.Subjects the reader uses.
type Names interface {
	Reserved(ctx context.Context, entityType, id, repository, project string) (artifactsapi.EvidenceSubject, error)
	BuildRepository(project string) string
}

var _ evidenceapi.Reader = Reader{}

// view is one call's reading: the caller's context and the repositories it
// has looked up, so a page of records in one repository asks once.
type view struct {
	r     Reader
	ctx   context.Context //nolint:containedctx // a view lives for one call
	repos map[string]*accessapi.Repo
	// more is set when each stopped at a readable record its caller did
	// not take, so the list goes on.
	more bool
}

// open starts a call, refusing a context without a decider: nothing can be
// shown to a caller whose permissions were never evaluated.
func (r Reader) open(ctx context.Context) (*view, error) {
	if _, ok := accessapi.DeciderFrom(ctx); !ok {
		return nil, kernel.ErrForbidden
	}
	return &view{r: r, ctx: ctx, repos: map[string]*accessapi.Repo{}}, nil
}

// readable reports whether the caller may read e: Read on the subject's
// path in the subject's repository. A record whose repository no longer
// exists is unreadable to everyone, an administrator included: its
// permissions went with the repository, and a repository created later
// under the key must not inherit the evidence.
func (v *view) readable(e evidenceapi.Evidence) (bool, error) {
	key := e.Subject.Repository
	repo, seen := v.repos[key]
	if !seen {
		found, err := v.r.Repositories.ProjectRepository(v.ctx, key)
		switch {
		case err == nil:
			repo = &accessapi.Repo{Key: found.Key, Class: string(found.Class)}
		case !errors.Is(err, kernel.ErrNotFound):
			return false, fmt.Errorf("repository of evidence %s: %w", e.ID, err)
		}
		v.repos[key] = repo
	}
	if repo == nil {
		return false, nil
	}
	target := *repo
	if e.Subject.Type == evidenceapi.SubjectReleaseBundle {
		// The releases module judges every storing repository as a local one,
		// a federated one too, so a bundle and its evidence are readable
		// together.
		target.Class = string(artrepo.Local)
	}
	err := v.r.Authority.Allow(v.ctx, authority.Resource(e.Subject.Type), target, e.Subject.Path, authority.Read)
	return err == nil, nil
}

// shown returns the records of rows the caller is shown, in rows' order:
// those it may read whose subject's path still holds the content the
// record is about (P23 ruling 62). The digests are read once a repository
// for the whole of rows, and only for the records the caller may read.
func (v *view) shown(rows []evidenceapi.Evidence) ([]evidenceapi.Evidence, error) {
	if v.r.Files == nil {
		return nil, nil
	}
	var readable []evidenceapi.Evidence
	paths := map[string][]string{}
	for _, e := range rows {
		ok, err := v.readable(e)
		if err != nil {
			return nil, err
		}
		if ok {
			readable = append(readable, e)
			// A page is often many records about one file.
			if list := paths[e.Subject.Repository]; !slices.Contains(list, e.Subject.Path) {
				paths[e.Subject.Repository] = append(list, e.Subject.Path)
			}
		}
	}
	current := map[string]map[string]string{}
	for key, list := range paths {
		digests, err := v.r.Files.CurrentDigests(v.ctx, key, list)
		switch {
		case errors.Is(err, kernel.ErrNotFound), errors.Is(err, kernel.ErrInvalid):
			// The repository went, or holds no files of its own, since it
			// was looked up: nothing in it is current.
		case err != nil:
			return nil, fmt.Errorf("current content of evidence subjects in %s: %w", key, err)
		}
		current[key] = digests
	}
	out := readable[:0]
	for _, e := range readable {
		// A path that holds no file has no entry, which must not match a
		// record without a digest.
		if now, held := current[e.Subject.Repository][e.Subject.Path]; held && now == e.Subject.SHA256 {
			out = append(out, e)
		}
	}
	return out, nil
}

// scoped returns q with the key of a remote repository's cache
// ("<key>-cache") replaced by the repository's own, which is the one its
// records carry: the two name one repository. A repository that has the
// key as its own keeps it.
func (v *view) scoped(q evidenceapi.Query) (evidenceapi.Query, error) {
	stored, cached := artrepo.ResolveKey(q.Repository)
	if !cached {
		return q, nil
	}
	for _, key := range []string{q.Repository, stored} {
		found, err := v.r.Repositories.ProjectRepository(v.ctx, key)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			continue
		case err != nil:
			return q, fmt.Errorf("repository %s of an evidence search: %w", key, err)
		}
		if key == stored && found.Class == artrepo.Remote {
			q.Repository = stored
		}
		break
	}
	return q, nil
}

// reserved returns q with a reserved entity type replaced by what it
// stands for: with an id the file it names, and without one the types its
// subjects are stored with, in the scope. matches is false when nothing can
// match. What the type does not use of the scope stays in q, where it
// matches no record of a file. A release bundle version the caller may not
// read is evidenceapi.ErrSubjectNotFound.
func (v *view) reserved(q evidenceapi.Query) (_ evidenceapi.Query, matches bool, err error) {
	entityType, id := q.EntityType, q.EntityID
	var types []evidenceapi.SubjectType
	switch entityType {
	case register.TypeArtifact:
		types = []evidenceapi.SubjectType{evidenceapi.SubjectArtifact, evidenceapi.SubjectPackage}
	case register.TypePackageVersion:
		types = []evidenceapi.SubjectType{evidenceapi.SubjectPackage}
	case register.TypeBuildVersion:
		types = []evidenceapi.SubjectType{evidenceapi.SubjectBuild}
	case register.TypeReleaseBundleVersion:
		return v.bundle(q)
	default:
		return q, true, nil
	}
	if v.r.Names == nil {
		return q, false, nil
	}
	repository, project := q.Repository, q.Project
	q.EntityType, q.EntityID = "", ""
	if entityType == register.TypeBuildVersion {
		q.Project = ""
		q.Repository = v.r.Names.BuildRepository(project)
		if q.Repository == "" || repository != "" && repository != q.Repository {
			return q, false, nil
		}
	}
	if id == "" {
		q.Types = types
		return q, true, nil
	}
	subject, err := v.r.Names.Reserved(v.ctx, entityType, id, repository, project)
	switch {
	case errors.Is(err, kernel.ErrNotFound), errors.Is(err, kernel.ErrInvalid), errors.Is(err, resolve.ErrUnserved):
		return q, false, nil
	case err != nil:
		return q, false, fmt.Errorf("the %s of an evidence search: %w", entityType, err)
	case q.Path != "" && q.Path != subject.Path:
		return q, false, nil
	}
	q.Repository, q.Path = subject.Repository, subject.Path
	return q, true, nil
}

// bundle is reserved for a release bundle version. Its statement's address
// follows from its name alone, so nothing is looked up: a version that is
// not recorded has no statement stored, and no evidence is shown about a
// file that is not there.
func (v *view) bundle(q evidenceapi.Query) (_ evidenceapi.Query, matches bool, err error) {
	repository, path, id := artifactsapi.StoringRepositoryKey(q.Project), q.Path, q.EntityID
	if q.Repository != "" && q.Repository != repository {
		return q, false, nil
	}
	q.EntityType, q.EntityID, q.Project, q.Repository = "", "", "", repository
	if id == "" {
		q.Types = []evidenceapi.SubjectType{evidenceapi.SubjectReleaseBundle}
		return q, true, nil
	}
	name, version, ok := register.ReleaseBundleVersion(id)
	if !ok {
		return q, false, nil
	}
	q.Path = artifactsapi.ManifestPath(name, version)
	target := accessapi.Repo{Key: repository, Class: string(artrepo.Local)}
	if v.r.Authority.Allow(v.ctx, accessapi.ResourceReleaseBundle, target, q.Path, authority.Read) != nil {
		return q, false, evidenceapi.ErrSubjectNotFound
	}
	return q, path == "" || path == q.Path, nil
}

// each calls take with every record q selects that the caller is shown, in
// order, from the position p continues after, reading the store p.Limit
// records at a time. It stops when take returns false.
func (v *view) each(q evidenceapi.Query, p kernel.Page, take func(evidenceapi.Evidence) bool) error {
	q, matches, err := v.reserved(q)
	if err != nil || !matches {
		return err
	}
	if q, err = v.scoped(q); err != nil {
		return err
	}
	for {
		rows, next, err := v.r.Store.EvidenceRecords().Search(v.ctx, q, p)
		if err != nil {
			return fmt.Errorf("read evidence: %w", err)
		}
		if rows, err = v.shown(rows); err != nil {
			return err
		}
		for _, e := range rows {
			if !take(e) {
				v.more = true
				return nil
			}
		}
		if next == "" {
			return nil
		}
		p.After = next
	}
}

// ByID returns the record id names, or kernel.ErrNotFound, with the same
// text, when there is none, when it is revoked and includeRevoked is not
// set, when the caller may not read it and when its subject's content was
// overwritten.
func (r Reader) ByID(ctx context.Context, id string, includeRevoked bool) (evidenceapi.Evidence, error) {
	v, err := r.open(ctx)
	if err != nil {
		return evidenceapi.Evidence{}, err
	}
	e, err := r.Store.EvidenceRecords().ByID(ctx, id)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return evidenceapi.Evidence{}, fmt.Errorf("read evidence: %w", err)
	}
	var shown []evidenceapi.Evidence
	if err == nil && (includeRevoked || e.RevokedAt.IsZero()) {
		if shown, err = v.shown([]evidenceapi.Evidence{e}); err != nil {
			return evidenceapi.Evidence{}, err
		}
	}
	if len(shown) == 0 {
		return evidenceapi.Evidence{}, fmt.Errorf("evidence %s: %w", id, kernel.ErrNotFound)
	}
	return v.named(e)
}

// named fills the subject's name and version where the record stores
// none: a build's from the path of its document, a release bundle's from
// the path of its statement, any other file's from
// the package index when the file belongs to exactly one version. A file
// of no package, or of several, and an entity keep them empty.
func (v *view) named(e evidenceapi.Evidence) (evidenceapi.Evidence, error) {
	s := &e.Subject
	if s.Name != "" || s.Version != "" || s.Type == evidenceapi.SubjectEntity {
		return e, nil
	}
	switch s.Type {
	case evidenceapi.SubjectBuild:
		if name, number, ok := artifactsapi.BuildOfDocument(s.Path); ok {
			s.Name, s.Version = name, number
		}
		return e, nil
	case evidenceapi.SubjectReleaseBundle:
		s.Name, s.Version, _ = artifactsapi.ManifestOf(s.Repository, s.Path)
		return e, nil
	}
	if v.r.Packages == nil {
		return e, nil
	}
	versions, err := v.r.Packages.VersionsOfFile(v.ctx, s.Repository, s.Path)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return evidenceapi.Evidence{}, fmt.Errorf("package of evidence %s: %w", e.ID, err)
	}
	if len(versions) == 1 {
		s.Name, s.Version = versions[0].Package.Name, versions[0].Version
	}
	return e, nil
}

// Search fills the page from as many of the store's pages as it takes: a
// record the caller is not shown is passed over, not counted, so a page is
// short only at the end of the list. It reads one record past the page to
// learn whether another follows.
func (r Reader) Search(
	ctx context.Context, q evidenceapi.Query, p kernel.Page,
) ([]evidenceapi.Match, string, error) {
	v, err := r.open(ctx)
	if err != nil {
		return nil, "", err
	}
	if p, err = p.Normalize(); err != nil {
		return nil, "", fmt.Errorf("evidence page: %w", err)
	}
	var out []evidenceapi.Match
	err = v.each(q, p, func(e evidenceapi.Evidence) bool {
		if len(out) == p.Limit {
			return false
		}
		out = append(out, evidenceapi.Match{Evidence: e, Cursor: port.Cursor(q.Order, e)})
		return true
	})
	if err != nil {
		return nil, "", err
	}
	if v.more {
		return out, out[len(out)-1].Cursor, nil
	}
	return out, "", nil
}

// Count counts the records Search returns over every page.
func (r Reader) Count(ctx context.Context, q evidenceapi.Query) (int, error) {
	v, err := r.open(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	err = v.each(q, kernel.Page{Limit: kernel.MaxLimit}, func(evidenceapi.Evidence) bool {
		n++
		return true
	})
	return n, err
}

// BySubjects reads the evidence of up to MaxDocuments files as one list, of
// which it keeps MaxSubjectRecords at most.
func (r Reader) BySubjects(
	ctx context.Context, subjects []evidenceapi.SubjectRef, q evidenceapi.Query,
) (map[evidenceapi.SubjectRef][]evidenceapi.Evidence, error) {
	if len(subjects) > evidenceapi.MaxDocuments {
		return nil, fmt.Errorf("%w: the evidence of %d subjects asked for, at most %d at once",
			kernel.ErrInvalid, len(subjects), evidenceapi.MaxDocuments)
	}
	v, err := r.open(ctx)
	if err != nil {
		return nil, err
	}
	out := map[evidenceapi.SubjectRef][]evidenceapi.Evidence{}
	if len(subjects) == 0 {
		return out, nil
	}
	// A record carries the key of a remote repository and not of its cache,
	// which a caller may name too: asked maps what is stored to each form
	// it was asked for in.
	asked := map[evidenceapi.SubjectRef][]evidenceapi.SubjectRef{}
	keys := map[string]string{}
	q.Subjects = nil
	for _, s := range subjects {
		key, seen := keys[s.Repository]
		if !seen {
			scoped, err := v.scoped(evidenceapi.Query{Repository: s.Repository})
			if err != nil {
				return nil, err
			}
			key = scoped.Repository
			keys[s.Repository] = key
		}
		stored := evidenceapi.SubjectRef{Repository: key, Path: s.Path, SHA256: s.SHA256}
		if len(asked[stored]) == 0 {
			q.Subjects = append(q.Subjects, stored)
		}
		if !slices.Contains(asked[stored], s) {
			asked[stored] = append(asked[stored], s)
		}
	}
	kept := 0
	err = v.each(q, kernel.Page{Limit: kernel.MaxLimit}, func(e evidenceapi.Evidence) bool {
		about := evidenceapi.SubjectRef{Repository: e.Subject.Repository, Path: e.Subject.Path, SHA256: e.Subject.SHA256}
		for _, s := range asked[about] {
			out[s] = append(out[s], e)
			kept++
		}
		return kept <= evidenceapi.MaxSubjectRecords
	})
	if err != nil {
		return nil, err
	}
	if kept > evidenceapi.MaxSubjectRecords {
		return nil, fmt.Errorf("%w: at most %d", evidenceapi.ErrTooManyRecords, evidenceapi.MaxSubjectRecords)
	}
	return out, nil
}

// Documents reads the signed file of each record ids names that ByID
// would return with revoked evidence included: a caller that holds a
// revoked record's id was shown the record.
func (r Reader) Documents(ctx context.Context, ids []string) (map[string]evidenceapi.Document, error) {
	if len(ids) > evidenceapi.MaxDocuments {
		return nil, fmt.Errorf("%w: %d evidence documents asked for, at most %d at once",
			kernel.ErrInvalid, len(ids), evidenceapi.MaxDocuments)
	}
	v, err := r.open(ctx)
	if err != nil {
		return nil, err
	}
	var rows []evidenceapi.Evidence
	asked := map[string]bool{}
	for _, id := range ids {
		if asked[id] {
			continue
		}
		asked[id] = true
		e, err := r.Store.EvidenceRecords().ByID(ctx, id)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("read evidence: %w", err)
		default:
			rows = append(rows, e)
		}
	}
	if rows, err = v.shown(rows); err != nil {
		return nil, err
	}
	out := make(map[string]evidenceapi.Document, len(rows))
	for _, e := range rows {
		doc, err := v.document(e)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			// The record outlived its file; there is nothing to return.
		case err != nil:
			return nil, err
		default:
			out[e.ID] = doc
		}
	}
	return out, nil
}

// document reads e's signed file and takes from it what the record does
// not hold. The file was parsed when it was stored, so one that does not
// parse now is the store's fault, not the caller's.
func (v *view) document(e evidenceapi.Evidence) (evidenceapi.Document, error) {
	rc, err := v.r.Files.Open(v.ctx, e.Subject.Repository, e.Path)
	if err != nil {
		return evidenceapi.Document{}, fmt.Errorf("document of evidence %s: %w", e.ID, err)
	}
	raw, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		return evidenceapi.Document{}, fmt.Errorf("%w: document of evidence %s: %s", kernel.ErrStore, e.ID, err.Error())
	}
	var env attest.Envelope
	if attest.IsBundle(raw) {
		var b attest.Bundle
		if b, err = attest.ParseBundle(raw); err == nil {
			env = b.Envelope()
		}
	} else {
		env, err = attest.ParseEnvelope(raw)
	}
	var st attest.Statement
	if err == nil {
		st, err = attest.ParseStatement(env.Payload)
	}
	if err != nil {
		return evidenceapi.Document{}, fmt.Errorf("%w: document of evidence %s does not parse: %s",
			kernel.ErrStore, e.ID, err.Error())
	}
	doc := evidenceapi.Document{Predicate: st.Predicate}
	for _, sig := range env.Signatures {
		// The client may have sent URL-safe base64; attest decoded either.
		doc.Signatures = append(doc.Signatures, evidenceapi.Signature{
			KeyID: sig.KeyID, Sig: base64.StdEncoding.EncodeToString(sig.Sig),
		})
	}
	return doc, nil
}

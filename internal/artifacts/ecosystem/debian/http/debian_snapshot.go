package debianhttp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/debian"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

const debianSnapshotKind = "debian-snapshot"

var debianSnapshotSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type debianSnapshotRequest struct {
	Source       string                     `json:"source"`
	Target       string                     `json:"target"`
	Tag          string                     `json:"tag"`
	Distribution string                     `json:"distribution"`
	Credential   kernel.CredentialReference `json:"credential"`
}

// CreateDebianSnapshot captures metadata only. The persistent queue handles
// async=1 and gives the synchronous operation the same atomic work identity.
func (s DebianAPI) CreateDebianSnapshot(
	ctx context.Context, req artgen.CreateDebianSnapshotRequestObject,
) (artgen.CreateDebianSnapshotResponseObject, error) {
	if req.Body == nil || !debianSnapshotSegment.MatchString(req.Body.Tag) ||
		!debianSnapshotSegment.MatchString(req.Body.Distribution) ||
		req.Body.TargetRepo == "" ||
		req.Params.Async != nil && !req.Params.Async.Valid() {
		return nil, httpkit.BadRequestf("A safe tag, targetRepo and distribution are required")
	}
	st, err := s.Content()
	if err != nil {
		return nil, err
	}
	p, err := httpkit.Principal(ctx)
	if err != nil {
		return nil, err
	}
	d, _ := accessapi.DeciderFrom(ctx)
	acc, err := itemkit.AccessFor(ctx, s.Access.Authorizer, p, d)
	if err != nil {
		return nil, s.InternalError(ctx, "Debian snapshot access", err)
	}
	job := debianSnapshotRequest{
		Source: req.RepoKey, Target: req.Body.TargetRepo,
		Tag: req.Body.Tag, Distribution: req.Body.Distribution,
		Credential: p.CredentialReference(),
	}
	if _, _, err := snapshotRepos(ctx, st, job, p, acc); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(job)
	if err != nil {
		return nil, s.InternalError(ctx, "Debian snapshot request", err)
	}
	key := job.Target + "/" + job.Tag
	if len(key) > work.MaxWorkKey {
		return nil, httpkit.BadRequestf("Debian snapshot key is too long")
	}
	if err := s.Tx(ctx, func(ctx context.Context) error {
		p, acc, err := s.ItemCaller(ctx, st)
		if err != nil {
			return err
		}
		if _, _, err := snapshotRepos(ctx, st, job, p, acc); err != nil {
			return err
		}
		if err := claimDebianSnapshot(ctx, st, job, p); err != nil {
			return err
		}
		if s.Work != nil {
			return s.Work.Enqueue(ctx, debianSnapshotKind, key, payload)
		}
		return nil
	}); err != nil {
		return nil, s.ItemError(ctx, "Debian snapshot claim and queue", err)
	}
	if s.Work == nil {
		if err := s.createDebianSnapshot(ctx, st, job, p, acc); err != nil {
			return nil, s.ItemError(ctx, "Debian snapshot", err)
		}
	} else if req.Params.Async == nil || *req.Params.Async == artgen.CreateDebianSnapshotParamsAsyncN0 {
		if err := s.Work.EnsureFresh(ctx, debianSnapshotKind, key); err != nil {
			return nil, s.ItemError(ctx, "Debian snapshot", err)
		}
	}
	verb := "created"
	if req.Params.Async != nil && *req.Params.Async == artgen.CreateDebianSnapshotParamsAsyncN1 {
		verb = "scheduled in"
	}
	return artgen.CreateDebianSnapshot200TextResponse(
		fmt.Sprintf("Debian snapshot %s %s %s", job.Tag, verb, job.Target)), nil
}

func snapshotRoot(job debianSnapshotRequest) string { return "snapshots/" + job.Tag }

func claimDebianSnapshot(
	ctx context.Context, st itemkit.Store, job debianSnapshotRequest, p kernel.Principal,
) error {
	if err := st.Tx(ctx, func(ctx context.Context) error {
		marker, err := st.Items().Get(ctx, job.Target, false, snapshotRoot(job))
		if err == nil {
			props, propErr := st.Items().Properties(ctx, marker.ID)
			if propErr != nil {
				return fmt.Errorf("snapshot claim properties: %w", propErr)
			}
			if len(props["deb.snapshot.pending.source"]) == 1 &&
				props["deb.snapshot.pending.source"][0] == job.Source &&
				len(props["deb.snapshot.pending.distribution"]) == 1 &&
				props["deb.snapshot.pending.distribution"][0] == job.Distribution {
				return nil // retry the same failed or still-running request
			}
			return apierror.New(http.StatusConflict, "Debian snapshot already exists")
		}
		if !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("snapshot claim lookup: %w", err)
		}
		marker, err = st.Items().Put(ctx, model.Item{
			RepoKey: job.Target, Name: snapshotRoot(job), Folder: true,
			Created: time.Now().UTC(), CreatedBy: p.Name,
		})
		if err != nil {
			return fmt.Errorf("snapshot claim folder: %w", err)
		}
		if err := st.Items().SetProperties(ctx, marker.ID,
			model.Properties{
				"deb.snapshot.pending.source":       {job.Source},
				"deb.snapshot.pending.distribution": {job.Distribution},
			}, time.Now().UTC()); err != nil {
			return fmt.Errorf("snapshot claim source: %w", err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("snapshot claim: %w", err)
	}
	return nil
}

func snapshotRepos(
	ctx context.Context, st itemkit.Store, job debianSnapshotRequest,
	p kernel.Principal, acc itemkit.Access,
) (repo.Config, repo.Config, error) {
	sourceRepo, err := st.Repos().Get(ctx, job.Source)
	if errors.Is(err, kernel.ErrNotFound) {
		return repo.Config{}, repo.Config{}, itemkit.NotFoundRepo(job.Source)
	}
	if err != nil {
		return repo.Config{}, repo.Config{}, fmt.Errorf("snapshot source repository: %w", err)
	}
	targetRepo, err := st.Repos().Get(ctx, job.Target)
	if errors.Is(err, kernel.ErrNotFound) {
		return repo.Config{}, repo.Config{}, itemkit.NotFoundRepo(job.Target)
	}
	if err != nil {
		return repo.Config{}, repo.Config{}, fmt.Errorf("snapshot target repository: %w", err)
	}
	if sourceRepo.PackageType != repo.Debian || targetRepo.PackageType != repo.Debian ||
		targetRepo.Class != repo.Local ||
		!snapshotSourceClass(sourceRepo.Class) {
		return repo.Config{}, repo.Config{}, httpkit.BadRequestf(
			"Debian snapshots require a Debian source and local Debian target",
		)
	}
	if !acc.File(sourceRepo, "dists/"+job.Distribution+"/Release", accessapi.ActionRead) ||
		!acc.File(targetRepo, snapshotRoot(job), accessapi.ActionWrite|accessapi.ActionManage) {
		return repo.Config{}, repo.Config{}, httpkit.Denied(p)
	}
	return sourceRepo, targetRepo, nil
}

func snapshotSourceClass(c repo.Class) bool {
	return c == repo.Local || c == repo.Remote || c == repo.Virtual || c == repo.Federated
}

// RegisterDebianSnapshotWork registers on q the handler that runs a queued
// Debian snapshot (kind "debian-snapshot") with k. It must run before
// Queue.Run: only registered kinds are leased, and an item of a kind with
// no handler waits (decision 0033), so the snapshots would stay queued.
// Every attempt, a retry after a restart included, checks the queued
// credential reference against the caller's current credentials and
// permissions through k's access API; without an authenticator there,
// the job is refused for good.
func RegisterDebianSnapshotWork(q *work.Queue, k *itemkit.Kit) error {
	s := DebianAPI{k}
	err := q.Handle(debianSnapshotKind, func(ctx context.Context, it work.WorkItem) error {
		var job debianSnapshotRequest
		if err := json.Unmarshal(it.Payload, &job); err != nil ||
			!debianSnapshotSegment.MatchString(job.Tag) ||
			!debianSnapshotSegment.MatchString(job.Distribution) ||
			job.Source == "" || job.Target == "" || job.Credential.Name == "" {
			return fmt.Errorf("%w: invalid debian snapshot job", work.ErrPermanent)
		}
		if k.Access.Authenticator == nil {
			return fmt.Errorf("%w: debian snapshot authentication unavailable", work.ErrPermanent)
		}
		p, err := k.Access.Authenticator.Current(ctx, job.Credential.Principal())
		if err != nil {
			return fmt.Errorf("%w: debian snapshot caller expired: %w", work.ErrPermanent, err)
		}
		p, d, err := k.Access.Authorizer.Authorize(ctx, p, p.Anonymous)
		if err != nil {
			return fmt.Errorf("snapshot current permissions: %w", err)
		}
		acc, err := itemkit.AccessFor(ctx, k.Access.Authorizer, p, d)
		if err != nil {
			return fmt.Errorf("snapshot access: %w", err)
		}
		if err := s.createDebianSnapshot(ctx, k.Store, job, p, acc); err != nil {
			return fmt.Errorf("snapshot %s/%s: %w", job.Target, job.Tag, err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("register debian snapshot work: %w", err)
	}
	return nil
}

func (s DebianAPI) createDebianSnapshot(
	ctx context.Context, st itemkit.Store, job debianSnapshotRequest,
	p kernel.Principal, acc itemkit.Access,
) error {
	sourceRepo, targetRepo, err := snapshotRepos(ctx, st, job, p, acc)
	if err != nil {
		return err
	}
	root := snapshotRoot(job)
	if existing, err := st.Items().Get(ctx, targetRepo.Key, false, root); err == nil {
		props, propErr := st.Items().Properties(ctx, existing.ID)
		if propErr != nil {
			return fmt.Errorf("snapshot marker properties: %w", propErr)
		}
		if len(props["deb.snapshot.source"]) == 1 &&
			props["deb.snapshot.source"][0] == job.Source &&
			len(props["deb.snapshot.distribution"]) == 1 &&
			props["deb.snapshot.distribution"][0] == job.Distribution {
			return nil // a prior queue attempt finished before acknowledgement
		}
		if len(props["deb.snapshot.source"]) != 0 {
			return apierror.New(http.StatusConflict, "Debian snapshot already exists")
		}
		if len(props["deb.snapshot.pending.source"]) != 1 ||
			props["deb.snapshot.pending.source"][0] != job.Source ||
			len(props["deb.snapshot.pending.distribution"]) != 1 ||
			props["deb.snapshot.pending.distribution"][0] != job.Distribution {
			return apierror.New(http.StatusConflict, "Debian snapshot claim changed")
		}
	} else if !errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("snapshot marker lookup: %w", err)
	}
	var checks snapshotAuthority
	files, err := s.debianSnapshotFiles(ctx, st, sourceRepo, job.Distribution, p, acc, &checks)
	if err != nil {
		return err
	}
	paths := make([]string, 0, len(files))
	for name := range files {
		paths = append(paths, name)
	}
	slices.Sort(paths)
	// The snapshot's metadata is the server's, generated by queued work from
	// the source repository, and stored in the transaction below: no item
	// gate covers it (HOOK-03).
	ctx = artifactevents.WithServerWrite(ctx)
	staged := make(map[string]blob.Info, len(files))
	for _, name := range paths {
		info, err := s.Items(st).Upload(ctx, item.Deploy{
			Target: item.Target{Repo: targetRepo, Path: root + "/" + name}, Body: bytes.NewReader(files[name]),
		})
		if err != nil {
			return fmt.Errorf("stage snapshot metadata %s: %w", name, err)
		}
		staged[name] = info
	}
	err = s.Tx(accessapi.WithCaller(ctx, p, acc.Decider), func(ctx context.Context) error {
		p, acc, err := s.ItemCaller(ctx, st)
		if err != nil {
			return err
		}
		if _, _, err := snapshotRepos(ctx, st, job, p, acc); err != nil {
			return err
		}
		if err := checks.validate(ctx, p, acc); err != nil {
			return err
		}
		for _, name := range paths {
			if !acc.File(targetRepo, root+"/"+name, accessapi.ActionWrite) {
				return httpkit.Denied(p)
			}
			if _, err := s.Items(st).DeployCommitted(debian.WithSnapshotWrite(ctx), item.Deploy{
				Target: item.Target{Repo: targetRepo, Path: root + "/" + name}, By: p.Name,
			}, staged[name]); err != nil {
				return fmt.Errorf("snapshot metadata %s: %w", name, err)
			}
		}
		marker, err := st.Items().Put(ctx, model.Item{
			RepoKey: targetRepo.Key, Name: root, Folder: true,
			Created: time.Now().UTC(), CreatedBy: p.Name,
		})
		if err != nil {
			return fmt.Errorf("snapshot marker: %w", err)
		}
		if err := st.Items().SetProperties(ctx, marker.ID, model.Properties{
			"deb.snapshot.source": {sourceRepo.Key}, "deb.snapshot.distribution": {job.Distribution},
		}, time.Now().UTC()); err != nil {
			return fmt.Errorf("snapshot source property: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("publish snapshot metadata: %w", err)
	}
	return nil
}

func (s DebianAPI) debianSnapshotFiles(
	ctx context.Context, st itemkit.Store, c repo.Config, distribution string,
	p kernel.Principal, acc itemkit.Access, checks *snapshotAuthority,
) (map[string][]byte, error) {
	if c.Class == repo.Virtual {
		return s.snapshotVirtualDebian(ctx, st, c, distribution, p, acc, checks)
	}
	base := "dists/" + distribution + "/"
	release, releaseCheck, err := s.debianMemberBytes(ctx, st, c, base+"Release", p, acc)
	if err != nil {
		return nil, fmt.Errorf("snapshot Release: %w", snapshotReadError(err, p))
	}
	checks.add(c, base+"Release", releaseCheck)
	refs, err := debian.ReleaseIndexRefs(distribution, release)
	if err != nil {
		return nil, fmt.Errorf("snapshot Release declarations: %w", err)
	}
	files := map[string][]byte{base + "Release": release}
	total := int64(len(release))
	for _, ref := range refs {
		if ref.Size > debianIndexLimit || total+ref.Size > 512<<20 {
			return nil, httpkit.BadRequestf("Debian snapshot metadata exceeds limit")
		}
		body, checkPermission, err := s.debianMemberBytes(ctx, st, c, ref.Path, p, acc)
		if err != nil {
			return nil, fmt.Errorf("snapshot index %s: %w", ref.Path, snapshotReadError(err, p))
		}
		if int64(len(body)) != ref.Size ||
			fmt.Sprintf("%x", sha256.Sum256(body)) != ref.SHA256 {
			return nil, errDebianReleaseDigestMismatch
		}
		if debian.PackagesIndexPath(ref.Path) || debian.SourcesIndexPath(ref.Path) {
			paths, err := debianIndexPaths(ctx, ref.Path, body)
			if err != nil && c.Class == repo.Remote {
				// A remote caches an index it cannot decode as fetched
				// (#1356), but a snapshot copies only indexes whose
				// packages it can check, and it cannot leave one out that
				// the copied Release lists. It is refused with the 502 the
				// remote's read of such an index gave before [I].
				return nil, fmt.Errorf("snapshot index %s: %w", ref.Path, &source.HTTPError{
					Status: http.StatusBadGateway, Kind: source.FailureKindIntegrity,
				})
			}
			if err != nil {
				return nil, err
			}
			// Read permission alone: the snapshot copies the indexes as the
			// source holds them, so a package the source's patterns reject
			// stays listed, as it does in the source's own index
			// (RTFACT-30830), and only its download is refused.
			for _, artifact := range paths {
				if !acc.File(c, artifact, accessapi.ActionRead) {
					return nil, httpkit.Denied(p)
				}
				checks.add(c, artifact, checkPermission)
				if checkPermission != nil {
					if err := checkPermission(ctx, artifact); err != nil {
						return nil, fmt.Errorf("snapshot artifact authority: %w",
							snapshotReadError(err, p))
					}
				}
			}
		}
		checks.add(c, ref.Path, checkPermission)
		files[ref.Path] = body
		total += int64(len(body))
		if debian.PackagesIndexPath(ref.Path) || debian.SourcesIndexPath(ref.Path) {
			folder := path.Dir(ref.Path)
			files[folder+"/by-hash/SHA256/"+ref.SHA256] = body
		}
	}
	for _, suffix := range []string{"InRelease", "Release.gpg"} {
		body, permission, err := s.debianMemberBytes(ctx, st, c, base+suffix, p, acc)
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("snapshot %s: %w", suffix, snapshotReadError(err, p))
		}
		checks.add(c, base+suffix, permission)
		files[base+suffix] = body
	}
	return files, nil
}

// snapshotVirtualDebian is the metadata of distribution that a snapshot of
// the virtual repository c copies: its members merged and signed as a read
// of c composes them (buildVirtualDebian), built for the snapshot rather
// than taken from the merged metadata cache, since a snapshot keeps its
// own immutable copy of the state it records (JFrog's Debian Snapshots).
// A queued snapshot runs outside a request, so the walk gets one that
// carries the caller and its decider.
func (s DebianAPI) snapshotVirtualDebian(
	ctx context.Context, st itemkit.Store, c repo.Config, distribution string,
	p kernel.Principal, acc itemkit.Access, checks *snapshotAuthority,
) (map[string][]byte, error) {
	k, err := s.Packages(debianProtocol(s.Kit), false)
	if err != nil {
		return nil, fmt.Errorf("snapshot virtual metadata: %w", err)
	}
	r, err := http.NewRequestWithContext(accessapi.WithCaller(ctx, p, acc.Decider),
		http.MethodGet, "/", nil)
	if err != nil {
		return nil, fmt.Errorf("snapshot virtual metadata: %w", err)
	}
	// The snapshot has always read c's members whatever c's own patterns
	// say, so the walk does not check them.
	open := c
	open.IncludesPattern, open.ExcludesPattern = nil, nil
	return s.buildVirtualDebian(k.Bind(r, open), k, st, c, distribution, p, acc, checks)
}

// snapshotReadError answers a read of the source that the caller may not
// make as snapshotRepos answers a Release the caller may not read: 403, or
// 401 to an anonymous caller (#1258). A Release that the caller may read can
// still declare an index that a permission target excludes, and the bare
// source.ErrDenied that debianMemberBytes or a remote source's package check
// returns then would answer 500. A download policy refusal carries
// source.ErrDenied as well, so that a virtual merge passes over the member,
// but it keeps the policy's 404 and message (pkgroute.IsRefusal): read
// permission was settled before the policy was asked (DV-057).
func snapshotReadError(err error, p kernel.Principal) error {
	if errors.Is(err, source.ErrDenied) && !pkgroute.IsRefusal(err) {
		return httpkit.Denied(p)
	}
	return err
}

// RegisterDebianSnapshotRoutes mounts the snapshot reads, GET and HEAD of
// /artifactory/api/deb/{repoKey}/snapshots/{tag}/*, on r. Debian snapshots
// have a separate client root: metadata lives in the target repository, and
// packages continue to resolve from the recorded source.
func (s DebianAPI) RegisterDebianSnapshotRoutes(r chi.Router) {
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		r.MethodFunc(
			method,
			"/artifactory/api/deb/{repoKey}/snapshots/{tag}/*",
			s.getDebianSnapshot,
		)
	}
}

func (s DebianAPI) getDebianSnapshot(w http.ResponseWriter, r *http.Request) {
	st, err := s.Content()
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	p, acc, err := s.ItemCaller(r.Context(), st)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	key, tag := chi.URLParam(r, "repoKey"), chi.URLParam(r, "tag")
	if !debianSnapshotSegment.MatchString(tag) {
		httpkit.WriteErr(w, r, itemkit.ItemNotFound())
		return
	}
	c, err := st.Repos().Get(r.Context(), key)
	if err != nil || c.PackageType != repo.Debian || c.Class != repo.Local {
		httpkit.WriteErr(w, r, itemkit.ItemNotFound())
		return
	}
	root := "snapshots/" + tag
	marker, err := st.Items().Get(r.Context(), key, false, root)
	if err != nil || !marker.Folder {
		httpkit.WriteErr(w, r, itemkit.ItemNotFound())
		return
	}
	props, err := st.Items().Properties(r.Context(), marker.ID)
	if err != nil || len(props["deb.snapshot.source"]) != 1 {
		httpkit.WriteErr(w, r, itemkit.ItemNotFound())
		return
	}
	sourceKey := props["deb.snapshot.source"][0]
	sourceRepo, err := st.Repos().Get(r.Context(), sourceKey)
	if err != nil || sourceRepo.PackageType != repo.Debian {
		httpkit.WriteErr(w, r, itemkit.ItemNotFound())
		return
	}
	rel := strings.TrimPrefix(chi.URLParam(r, "*"), "/")
	if rel == "" || path.Clean(rel) != rel || strings.HasPrefix(rel, "../") {
		httpkit.WriteErr(w, r, itemkit.ItemNotFound())
		return
	}
	if !acc.File(c, root+"/"+rel, accessapi.ActionRead) ||
		!acc.File(sourceRepo, rel, accessapi.ActionRead) {
		httpkit.WriteErr(w, r, httpkit.Denied(p))
		return
	}
	if strings.HasPrefix(rel, "dists/") {
		// The snapshot's metadata is a stored file of the target, so it is
		// read under the target's download policy, as the item route reads
		// it: a blacked-out target is "not available for download" (JFrog's
		// local repositories page), and patterns changed since the snapshot
		// was written can reject it. A package path only redirects, and the
		// source's policy answers the redirected request.
		if err := generic.CheckDownload(c, root+"/"+rel, false); err != nil {
			httpkit.WriteErr(w, r, s.ItemError(r.Context(), "Debian snapshot index download", err))
			return
		}
		it, err := st.Items().Get(r.Context(), key, false, root+"/"+rel)
		if err != nil || it.Folder {
			httpkit.WriteErr(w, r, itemkit.ItemNotFound())
			return
		}
		if err := s.checkDebianSnapshotIndex(r.Context(), rel, it, sourceRepo, p, acc); err != nil {
			httpkit.WriteErr(w, r, s.ItemError(r.Context(), "Debian snapshot index", err))
			return
		}
		s.ServeFile(w, r, st, itemkit.Found{Repo: c, Item: it}, p)
		return
	}
	if !debian.ValidBinaryPath(rel) && !debian.ValidSourcePath(rel) &&
		!strings.HasPrefix(rel, "pool/") {
		httpkit.WriteErr(w, r, itemkit.ItemNotFound())
		return
	}
	w.Header().Set("Location", "/artifactory/"+sourceKey+"/"+httpkit.EscapePath(rel))
	w.WriteHeader(http.StatusFound)
}

// checkDebianSnapshotIndex refuses a snapshot's index to a caller who may
// not read every package it lists in the recorded source. The source's
// download policy is not applied: the index is the target's stored file,
// and a package the source's patterns reject, or every package of a
// blacked-out source, stays listed, refused only when the redirected
// download reaches the source (RTFACT-30830).
func (s DebianAPI) checkDebianSnapshotIndex(
	ctx context.Context, rel string, it model.Item, sourceRepo repo.Config,
	p kernel.Principal, acc itemkit.Access,
) error {
	_, byHash := debian.ByHashMetadataPath(rel)
	if !debian.PackagesIndexPath(rel) && !debian.SourcesIndexPath(rel) && !byHash {
		return nil
	}
	body, err := s.readDebianBlob(ctx, it.Actual.SHA256)
	if err != nil {
		return err
	}
	paths, err := debianIndexPaths(ctx, rel, body)
	if err != nil {
		return err
	}
	for _, artifact := range paths {
		if !acc.File(sourceRepo, artifact, accessapi.ActionRead) {
			return httpkit.Denied(p)
		}
	}
	return nil
}

package huggingfacehttp

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // the Hub revision is a Git-compatible protocol identifier.
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	formatapi "github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	format "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/huggingface"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
)

const (
	maxMetadataBody  = 1 << 20
	maxUploadFiles   = 256
	maxSnapshotFiles = 10000
	maxCommitBody    = 64 << 20
	maxRegularFile   = 1 << 20
)

type preuploadFile struct {
	Path   string `json:"path"`
	Sample string `json:"sample"`
	Size   int64  `json:"size"`
}

type preuploadRequest struct {
	Files     []preuploadFile `json:"files"`
	GitIgnore string          `json:"gitIgnore,omitempty"` //nolint:tagliatelle // Hub preupload wire key.
}

// targetRequest is the request a write of id lands in: the repository's
// own for a local or federated repository, with Write asked on the model's
// folder, and a virtual repository's deployment target (deployTarget). A
// remote repository takes no write.
func (h handler) targetRequest(r *http.Request, id format.Identity) (*http.Request, error) {
	c := pkgroute.RequestFrom(r).Repo
	if c.Class == repo.Virtual {
		return h.deployTarget(r, id)
	}
	if !h.k.CanFolder(r, id.Prefix(), api.ActionWrite) {
		return nil, apierror.New(http.StatusForbidden, "model deployment is not authorized")
	}
	if c.Class == repo.Remote {
		return nil, apierror.New(
			http.StatusMethodNotAllowed,
			"cannot deploy to a remote model repository",
		)
	}
	return r, nil
}

func (h handler) preupload(w http.ResponseWriter, r *http.Request) {
	id, ok := identity(r)
	rev := chi.URLParam(r, "revision")
	if !ok || !format.RefName(rev) || r.URL.RawQuery != "" {
		h.k.Error(w, r, badIdentity())
		return
	}
	target, err := h.targetRequest(r, id)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	var request preuploadRequest
	if err := boundedJSON(r, maxMetadataBody, &request); err != nil || len(request.Files) == 0 ||
		len(request.Files) > maxUploadFiles {
		h.k.Error(w, r, apierror.New(http.StatusBadRequest, "invalid preupload request"))
		return
	}
	seen := map[string]bool{}
	response := make([]map[string]any, 0, len(request.Files))
	for _, f := range request.Files {
		pathRev := rev
		if !format.Revision(pathRev) {
			pathRev = strings.Repeat("0", 40)
		}
		path, valid := format.SnapshotPath(id, pathRev, f.Path)
		decoded, err := base64.StdEncoding.DecodeString(f.Sample)
		if !valid || seen[f.Path] || f.Size < 0 || f.Size > 10<<30 || err != nil ||
			len(decoded) > 512 || !h.k.Can(target, path, api.ActionWrite) {
			h.k.Error(w, r, apierror.New(http.StatusBadRequest, "invalid preupload file"))
			return
		}
		seen[f.Path] = true
		mode := "regular"
		if f.Size > maxRegularFile {
			mode = "lfs"
		}
		response = append(response, map[string]any{
			"path": f.Path, "uploadMode": mode, "shouldIgnore": false,
		})
	}
	h.writeJSON(w, map[string]any{"files": response})
}

type commitLine struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

type commitFile struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
	Algo     string `json:"algo"`
	OID      string `json:"oid"`
	Size     int64  `json:"size"`
}

type commitOp struct {
	name               string
	data               []byte
	oid                string
	size               int64
	shouldDeleteFile   bool
	shouldDeleteFolder bool
}

//nolint:gocyclo // The commit is one atomic validation and immutable publication path.
func (h handler) commit(w http.ResponseWriter, r *http.Request) {
	id, ok := identity(r)
	rev := chi.URLParam(r, "revision")
	if !ok || !format.RefName(rev) || r.URL.RawQuery != "" {
		h.k.Error(w, r, badIdentity())
		return
	}
	target, err := h.targetRequest(r, id)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	media := r.Header.Get("Content-Type")
	if !strings.HasPrefix(media, "application/x-ndjson") || r.ContentLength > maxCommitBody {
		h.k.Error(w, r, apierror.New(http.StatusBadRequest, "invalid Hugging Face commit media"))
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxCommitBody+1))
	if err != nil || len(body) == 0 || len(body) > maxCommitBody {
		h.k.Error(
			w,
			r,
			apierror.New(http.StatusRequestEntityTooLarge, "Hugging Face commit too large"),
		)
		return
	}
	ops, err := parseCommit(body)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	refPath := ""
	if !format.Revision(rev) {
		refPath, _ = format.RefPath(id, rev)
		if !h.k.Can(target, refPath, api.ActionWrite) {
			h.k.Error(w, r, apierror.New(http.StatusForbidden, "model revision is not writable"))
			return
		}
	}
	storedRev, err := h.publishCommit(target, id, rev, refPath, body, ops)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	// Hub 2.x derives the repository URL by removing /commit/{oid} from
	// commitUrl. Return a repository page URL, not the API revision route.
	repoPath := id.RepoID()
	if id.Kind == "datasets" {
		repoPath = "datasets/" + repoPath
	}
	repoURL := baseurl.From(r.Context()) + "/artifactory/api/huggingfaceml/" +
		url.PathEscape(pkgroute.RequestFrom(r).Repo.Key) + "/" + repoPath
	_ = json.NewEncoder(w).Encode(map[string]any{
		"commitOid": storedRev,
		"commitUrl": repoURL + "/commit/" + storedRev,
	})
}

// publishCommit reads the mutable ref and publishes its new immutable snapshot
// in one transaction. Only item references are copied; the blobs stay shared.
func (h handler) publishCommit(
	target *http.Request,
	id format.Identity,
	rev, refPath string,
	body []byte,
	ops []commitOp,
) (string, error) {
	var storedRev string
	if err := h.gateCommit(target, id, rev, refPath, body, ops); err != nil {
		return "", err
	}
	// MemberRequest derives the deployment member from target; keep it in the
	// transaction context when publishing through a virtual repository.
	//nolint:contextcheck // target.Context inherits the selected member.
	err := h.k.Tx(item.WithCreatesGated(target.Context()), func(ctx context.Context) error {
		target := target.WithContext(format.DeferReindex(ctx))
		parent, err := h.commitParent(target, refPath)
		if err != nil {
			return err
		}
		parentFiles, err := h.commitParentFiles(target, id, parent)
		if err != nil {
			return err
		}
		if parent != "" && len(parentFiles) == 0 {
			return apierror.New(http.StatusConflict, "parent model snapshot is missing")
		}
		if refPath != "" && parent != "" && !commitChanges(parentFiles, ops) {
			for _, op := range ops {
				path, _ := format.SnapshotPath(id, parent, op.name)
				action := api.ActionWrite
				if op.shouldDeleteFile || op.shouldDeleteFolder {
					action = api.ActionDelete
				}
				if !h.k.Can(target, path, action) {
					return apierror.New(http.StatusForbidden, "model operation is not authorized")
				}
			}
			storedRev = parent
			return nil
		}
		storedRev = commitRevision(id, rev, refPath, parent, body)
		for _, it := range parentFiles {
			name := strings.TrimPrefix(it.FullPath(), id.Prefix()+"/snapshots/"+parent+"/")
			if commitReplaces(name, ops) {
				if !h.k.Can(target, it.FullPath(), api.ActionDelete) {
					return apierror.New(http.StatusForbidden, "parent model file is not deletable")
				}
				continue
			}
			if err := h.carryParentFile(target, id, storedRev, name, it); err != nil {
				return err
			}
		}
		for _, op := range ops {
			if op.shouldDeleteFile || op.shouldDeleteFolder {
				continue
			}
			path, _ := format.SnapshotPath(id, storedRev, op.name)
			if !h.k.Can(target, path, api.ActionWrite) {
				return apierror.New(http.StatusForbidden, "model file is not writable")
			}
			if err := h.storeCommitFile(target, path, op); err != nil {
				return err
			}
		}
		if err := (format.Handler{}).Reindex(ctx, formatapi.Env{Store: h.k.DB()},
			pkgroute.RequestFrom(target).Repo); err != nil {
			return fmt.Errorf("huggingface: index committed snapshot: %w", err)
		}
		if refPath != "" {
			if _, err := h.k.Store(target, refPath, bytes.NewReader([]byte(storedRev)), nil,
				kernel.Checksums{}); err != nil {
				return fmt.Errorf("huggingface: move revision ref: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("huggingface: publish commit: %w", err)
	}
	return storedRev, nil
}

// commitRevision is the revision a commit of body on parent publishes: rev
// itself for a revision, otherwise a Git-compatible hash of the commit.
func commitRevision(id format.Identity, rev, refPath, parent string, body []byte) string {
	if refPath == "" {
		return rev
	}
	hash := sha1.New() //nolint:gosec // Git-compatible 40-hex protocol revision.
	_, _ = io.WriteString(hash, id.Kind+"/"+id.RepoID()+"\n"+parent+"\n")
	_, _ = hash.Write(body)
	return fmt.Sprintf("%x", hash.Sum(nil))
}

// gateCommit runs BEFORE_CREATE (HOOK-03) for each file the commit adds,
// before the transaction that publishes them, where no worker may run. It
// names each file at the revision the parent read here gives [I]: a
// commit that races another on the same ref publishes under the revision
// its transaction reads. The parent's files the snapshot carries over are
// the server's copies, which no item gate covers.
func (h handler) gateCommit(
	target *http.Request, id format.Identity, rev, refPath string, body []byte, ops []commitOp,
) error {
	parent, err := h.commitParent(target, refPath)
	if err != nil {
		return err
	}
	at := commitRevision(id, rev, refPath, parent, body)
	for _, op := range ops {
		if op.shouldDeleteFile || op.shouldDeleteFolder {
			continue
		}
		p, _ := format.SnapshotPath(id, at, op.name)
		if err := h.k.GateCreate(target, p, op.size); err != nil {
			return err //nolint:wrapcheck // the worker's refusal is the answer
		}
	}
	return nil
}

func (h handler) carryParentFile(
	target *http.Request,
	id format.Identity,
	revision, name string,
	parent model.Item,
) error {
	ctx := target.Context()
	path, _ := format.SnapshotPath(id, revision, name)
	if !h.k.Can(target, path, api.ActionWrite) {
		return apierror.New(http.StatusForbidden, "inherited model file is not writable")
	}
	existing, err := h.k.DB().Items().Get(ctx,
		pkgroute.RequestFrom(target).Repo.Key, false, path)
	switch {
	case err == nil && existing.Actual.SHA256 == parent.Actual.SHA256 &&
		existing.Size == parent.Size:
		return nil
	case err == nil:
		return apierror.New(http.StatusConflict, "immutable model revision differs")
	case !errors.Is(err, kernel.ErrNotFound):
		return fmt.Errorf("huggingface: check inherited file: %w", err)
	}
	info, err := h.k.Blobs().Stat(ctx, parent.Actual.SHA256)
	if err != nil || info.Size != parent.Size || info.Digests.SHA256 != parent.Actual.SHA256 {
		return apierror.New(http.StatusConflict, "parent model file is missing or corrupt")
	}
	info.Digests.SHA1 = parent.Actual.SHA1
	info.Digests.SHA512 = parent.Actual.SHA512
	info.Digests.MD5 = parent.Actual.MD5
	_, err = h.k.StoreNew(target, path, info, nil, kernel.Checksums{}, func() error {
		stored, getErr := h.k.DB().Items().Get(ctx,
			pkgroute.RequestFrom(target).Repo.Key, false, path)
		if getErr == nil && stored.Actual.SHA256 == parent.Actual.SHA256 &&
			stored.Size == parent.Size {
			return nil
		}
		return apierror.New(http.StatusConflict, "immutable model revision differs")
	})
	if err != nil {
		return fmt.Errorf("huggingface: carry parent file: %w", err)
	}
	return nil
}

func (h handler) commitParent(target *http.Request, refPath string) (string, error) {
	if refPath == "" {
		return "", nil
	}
	ctx := target.Context()
	marker, err := h.k.DB().Items().Get(ctx, pkgroute.RequestFrom(target).Repo.Key,
		false, refPath)
	if errors.Is(err, kernel.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("huggingface: read parent ref: %w", err)
	}
	if marker.Folder || !h.k.Can(target, refPath, api.ActionRead) {
		return "", apierror.New(http.StatusForbidden, "parent model revision is not readable")
	}
	reader, _, err := h.k.Blobs().Open(ctx, marker.Actual.SHA256)
	if err != nil {
		return "", fmt.Errorf("huggingface: open parent ref: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(reader, 41))
	_ = reader.Close()
	if err != nil || !format.Revision(string(data)) {
		return "", apierror.New(http.StatusConflict, "invalid parent model revision")
	}
	return string(data), nil
}

func (h handler) commitParentFiles(
	target *http.Request,
	id format.Identity,
	parent string,
) ([]model.Item, error) {
	if parent == "" {
		return nil, nil
	}
	ctx := target.Context()
	repoKey := pkgroute.RequestFrom(target).Repo.Key
	prefix := id.Prefix() + "/snapshots/" + parent
	page := kernel.Page{Limit: kernel.MaxLimit}
	files := make([]model.Item, 0)
	for {
		items, next, err := h.k.DB().Items().Descendants(ctx, repoKey, false, prefix, page)
		if err != nil {
			return nil, fmt.Errorf("huggingface: list parent snapshot: %w", err)
		}
		for _, it := range items {
			if it.Folder {
				continue
			}
			candidateID, candidate, _, valid := format.ParseSnapshotPath(it.FullPath())
			if !valid || candidateID.Prefix() != id.Prefix() || candidate != parent {
				return nil, apierror.New(http.StatusConflict, "invalid parent model snapshot")
			}
			if !h.k.Can(target, it.FullPath(), api.ActionRead) {
				return nil, apierror.New(http.StatusForbidden, "parent model file is not readable")
			}
			files = append(files, it)
			if len(files) > maxSnapshotFiles {
				return nil, apierror.New(http.StatusRequestEntityTooLarge,
					"parent model snapshot has too many files")
			}
		}
		if next == "" {
			return files, nil
		}
		page.After = next
	}
}

func commitChanges(parent []model.Item, ops []commitOp) bool {
	seen := make(map[string]bool, len(ops))
	changed := false
	for _, it := range parent {
		_, _, name, _ := format.ParseSnapshotPath(it.FullPath())
		for _, op := range ops {
			if op.name != name &&
				(!op.shouldDeleteFolder || !strings.HasPrefix(name, op.name+"/")) {
				continue
			}
			seen[op.name] = true
			if op.shouldDeleteFile || op.shouldDeleteFolder || commitSize(op) != it.Size ||
				commitDigest(op) != it.Actual.SHA256 {
				changed = true
			}
		}
	}
	for _, op := range ops {
		if !seen[op.name] && !op.shouldDeleteFile && !op.shouldDeleteFolder {
			return true
		}
	}
	return changed
}

func commitReplaces(name string, ops []commitOp) bool {
	for _, op := range ops {
		if op.name == name || op.shouldDeleteFolder && strings.HasPrefix(name, op.name+"/") {
			return true
		}
	}
	return false
}

func commitDigest(op commitOp) string {
	if op.oid != "" {
		return op.oid
	}
	digest := sha256.Sum256(op.data)
	return fmt.Sprintf("%x", digest)
}

func commitSize(op commitOp) int64 {
	if op.oid != "" {
		return op.size
	}
	return int64(len(op.data))
}

func (h handler) storeCommitFile(target *http.Request, path string, op commitOp) error {
	ctx := target.Context()
	if op.oid == "" {
		digest := commitDigest(op)
		_, err := h.k.StoreOnce(target, path, bytes.NewReader(op.data), nil,
			kernel.Checksums{}, func(existing model.Item) error {
				if existing.Actual.SHA256 == digest && existing.Size == int64(len(op.data)) {
					return nil
				}
				return apierror.New(http.StatusConflict, "immutable model revision differs")
			})
		if err != nil {
			return fmt.Errorf("huggingface: store regular file: %w", err)
		}
		return nil
	}
	existing, getErr := h.k.DB().Items().Get(ctx,
		pkgroute.RequestFrom(target).Repo.Key, false, path)
	switch {
	case getErr == nil && existing.Actual.SHA256 == op.oid && existing.Size == op.size:
		return nil
	case getErr == nil:
		return apierror.New(http.StatusConflict, "immutable model revision differs")
	case !errors.Is(getErr, kernel.ErrNotFound):
		return fmt.Errorf("huggingface: check existing lfs file: %w", getErr)
	}
	info, err := h.k.Blobs().Stat(ctx, op.oid)
	if err != nil || info.Size != op.size || info.Digests.SHA256 != op.oid {
		return apierror.New(http.StatusConflict, "large model file is missing or corrupt")
	}
	if err := h.authorizeXetCommit(target, path, op.oid); err != nil {
		return err
	}
	// Stat knows the SHA-256 alone; the upload kept the SHA-1 and MD5 it
	// computed (lfsUpload), so the file is stored with all three, as a 7.x
	// deploy stores every file. An object no upload recorded, such as one
	// a Xet upload stored, keeps the SHA-256 alone and its downloads leave
	// the other two headers out.
	switch digests, err := h.k.DB().UploadDigests().Get(ctx, op.oid); {
	case err == nil:
		info.Digests.SHA1, info.Digests.MD5 = digests.SHA1, digests.MD5
	case !errors.Is(err, kernel.ErrNotFound):
		return fmt.Errorf("huggingface: read lfs upload digests: %w", err)
	}
	_, err = h.k.StoreNew(target, path, info, nil,
		kernel.Checksums{SHA256: op.oid}, func() error {
			it, getErr := h.k.DB().Items().Get(ctx,
				pkgroute.RequestFrom(target).Repo.Key, false, path)
			if getErr == nil && it.Actual.SHA256 == op.oid {
				return nil
			}
			return apierror.New(http.StatusConflict, "immutable model revision differs")
		})
	if err != nil {
		return fmt.Errorf("huggingface: store lfs file: %w", err)
	}
	return nil
}

func parseCommit(body []byte) ([]commitOp, error) {
	lines := bytes.Split(bytes.TrimSpace(body), []byte{'\n'})
	if len(lines) < 2 || len(lines) > maxUploadFiles+1 {
		return nil, apierror.New(http.StatusBadRequest, "invalid Hugging Face commit")
	}
	var header commitLine
	if json.Unmarshal(lines[0], &header) != nil || header.Key != "header" ||
		len(header.Value) == 0 {
		return nil, apierror.New(http.StatusBadRequest, "missing Hugging Face commit header")
	}
	seen := map[string]bool{}
	ops := make([]commitOp, 0, len(lines)-1)
	for _, line := range lines[1:] {
		var entry commitLine
		var file commitFile
		if json.Unmarshal(line, &entry) != nil ||
			(entry.Key != "file" && entry.Key != "lfsFile" &&
				entry.Key != "deletedFile" && entry.Key != "deletedFolder") ||
			json.Unmarshal(entry.Value, &file) != nil {
			return nil, apierror.New(http.StatusBadRequest, "invalid model file operation")
		}
		name := strings.TrimSuffix(file.Path, "/")
		if !format.FilePath(name) || seen[name] ||
			(entry.Key != "deletedFolder" && name != file.Path) {
			return nil, apierror.New(http.StatusBadRequest, "invalid model file path")
		}
		seen[name] = true
		op := commitOp{name: name}
		switch entry.Key {
		case "file":
			if file.Encoding != "base64" || len(file.Content) > 2*maxRegularFile {
				return nil, apierror.New(http.StatusBadRequest, "invalid regular model file")
			}
			data, err := base64.StdEncoding.DecodeString(file.Content)
			if err != nil || len(data) > maxRegularFile {
				return nil, apierror.New(http.StatusBadRequest, "invalid regular model bytes")
			}
			op.data = data
		case "lfsFile":
			if file.Algo != "sha256" || !formatSHA256(file.OID) || file.Size <= maxRegularFile ||
				file.Size > 10<<30 {
				return nil, apierror.New(http.StatusBadRequest, "invalid LFS model reference")
			}
			op.oid, op.size = file.OID, file.Size
		default:
			op.shouldDeleteFile = entry.Key == "deletedFile"
			op.shouldDeleteFolder = entry.Key == "deletedFolder"
		}
		ops = append(ops, op)
	}
	return ops, nil
}

var errInvalidJSON = errors.New("huggingface: invalid hugging face json request")

func boundedJSON(r *http.Request, limit int64, dest any) error {
	media := r.Header.Get("Content-Type")
	if r.ContentLength > limit ||
		!strings.HasPrefix(media, "application/json") &&
			!strings.HasPrefix(media, "application/vnd.git-lfs+json") {
		return errInvalidJSON
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return errInvalidJSON
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dest); err != nil || !errors.Is(dec.Decode(new(any)), io.EOF) {
		return errInvalidJSON
	}
	return nil
}

type lfsObject struct {
	OID  string `json:"oid"`
	Size int64  `json:"size"`
}

type lfsBatchRequest struct {
	Operation string      `json:"operation"`
	Objects   []lfsObject `json:"objects"`
	Transfers []string    `json:"transfers"`
	HashAlgo  string      `json:"hash_algo"`
	Ref       struct {
		Name string `json:"name"`
	} `json:"ref"`
}

func (h handler) lfsBatch(w http.ResponseWriter, r *http.Request) {
	id, ok := lfsIdentity(r)
	if !ok || r.URL.RawQuery != "" {
		h.k.Error(w, r, badIdentity())
		return
	}
	target, err := h.targetRequest(r, id)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	var request lfsBatchRequest
	if boundedJSON(r, maxMetadataBody, &request) != nil || request.Operation != "upload" ||
		len(request.Objects) == 0 || len(request.Objects) > maxUploadFiles || h.o.Keys == nil {
		h.k.Error(w, r, apierror.New(http.StatusBadRequest, "invalid LFS batch"))
		return
	}
	p, _ := kernel.FromContext(r.Context())
	credential, err := p.DownloadReference()
	if err != nil || h.o.Authenticator == nil || h.o.Keys == nil {
		h.k.Error(
			w,
			r,
			apierror.New(http.StatusForbidden, "LFS upload requires a current model credential"),
		)
		return
	}
	now := h.now().Unix()
	claim := xetClaim{
		Repo:       pkgroute.RequestFrom(r).Repo.Key,
		Member:     pkgroute.RequestFrom(target).Repo.Key,
		Kind:       id.Kind,
		Owner:      id.Owner,
		Name:       id.Name,
		Reference:  "main",
		Revision:   "main",
		Write:      true,
		Subject:    p.Name,
		Credential: credential,
		Issued:     now,
		Expires:    now + int64(xetTTL/time.Second),
	}
	grant := h.signXet(claim)
	if grant == "" {
		h.k.Error(
			w,
			r,
			apierror.New(
				http.StatusBadRequest,
				"model capability metadata exceeds the supported size",
			),
		)
		return
	}
	checkPath, _ := format.SnapshotPath(id, strings.Repeat("0", 40), "content")
	repoKey := pkgroute.RequestFrom(r).Repo.Key
	exp := claim.Expires
	objects := make([]map[string]any, 0, len(request.Objects))
	for _, obj := range request.Objects {
		if !formatSHA256(obj.OID) || obj.Size <= maxRegularFile || obj.Size > 10<<30 {
			h.k.Error(w, r, apierror.New(http.StatusBadRequest, "invalid LFS object"))
			return
		}
		entry := map[string]any{"oid": obj.OID, "size": obj.Size}
		info, err := h.k.Blobs().Stat(r.Context(), obj.OID)
		if err == nil && info.Size == obj.Size &&
			h.authorizeXetCommit(target, checkPath, obj.OID) == nil {
			objects = append(objects, entry)
			continue
		}
		if err != nil && !errors.Is(err, blob.ErrNotFound) {
			h.k.Error(w, r, fmt.Errorf("huggingface: check lfs object: %w", err))
			return
		}
		query := url.Values{}
		query.Set("size", strconv.FormatInt(obj.Size, 10))
		query.Set("exp", strconv.FormatInt(exp, 10))
		query.Set("grant", grant)
		query.Set("sig", h.signedUpload(repoKey, obj.OID, obj.Size, exp))
		href := baseurl.From(r.Context()) + "/artifactory/api/huggingfaceml/" +
			url.PathEscape(repoKey) + "/lfs/upload/" + obj.OID + "?" + query.Encode()
		entry["actions"] = map[string]any{"upload": map[string]any{"href": href}}
		objects = append(objects, entry)
	}
	h.writeJSON(w, map[string]any{"transfer": "basic", "objects": objects})
}

func lfsIdentity(r *http.Request) (format.Identity, bool) {
	kind := "models"
	if strings.HasPrefix(pkgroute.RequestFrom(r).Rest, "datasets/") {
		kind = "datasets"
	}
	name := strings.TrimSuffix(chi.URLParam(r, "name"), ".git")
	return format.ParseIdentity(kind, chi.URLParam(r, "owner"), name)
}

func (h handler) lfsUpload(w http.ResponseWriter, r *http.Request) {
	oid := chi.URLParam(r, "oid")
	size, ok := h.verifyUpload(r, oid)
	if !ok || r.ContentLength != size {
		h.k.Error(w, r, apierror.New(http.StatusForbidden, "invalid LFS upload authority"))
		return
	}
	claim, valid := h.verifyXet(r.URL.Query().Get("grant"))
	if !valid {
		h.k.Error(w, r, apierror.New(http.StatusForbidden, "invalid LFS model grant"))
		return
	}
	target, err := h.restoreXetClaim(r, claim, true)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	middleware.ContentBody(r)
	r.Body = http.MaxBytesReader(w, r.Body, size+1)
	info, err := h.k.Upload(r, r.Body)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	if info.Digests.SHA256 != oid || info.Size != size {
		h.k.Error(
			w,
			r,
			apierror.New(http.StatusUnprocessableEntity, "LFS object integrity mismatch"),
		)
		return
	}
	// The commit that names this object's path stores its item from the
	// blob store's Stat, which knows the SHA-256 alone; keep the SHA-1 and
	// MD5 computed here for it (storeCommitFile).
	if err := h.k.DB().UploadDigests().Put(r.Context(), info.Digests); err != nil {
		h.k.Error(w, r, err)
		return
	}
	if _, err = h.storeXet(
		target,
		xetStagePath(claimIdentity(claim), claim.Subject, oid),
		[]byte(oid),
	); err != nil {
		h.k.Error(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

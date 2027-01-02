package cargohttp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/cargo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
)

const maxPublishMetadata = 1 << 20

// Protocol returns the Cargo sparse registry and web API for the router kit,
// under /artifactory/api/cargo/{repoKey}: GET and HEAD of the sparse
// index's config.json and index files (index/...), the native publish (PUT
// api/v1/crates/new), GET and HEAD of a version's crate
// (api/v1/crates/{name}/{version}/download), yank (DELETE .../yank) and
// unyank (PUT .../unyank), and GET of a crate's versions
// (api/v1/crates/{name}). Local and federated repositories are served from
// their items, and remote ones through sources when it is not nil; any
// other class answers 501. {repoKey}/reindex is reserved for JFrog's
// reindex operation, which the server serves beside the protocol.
func Protocol(sources *source.Service) pkgroute.Protocol {
	classes := map[repo.Class]pkgroute.Source{
		repo.Local:     pkgroute.Local{},
		repo.Federated: pkgroute.Local{},
	}
	if sources != nil {
		classes[repo.Remote] = pkgroute.Remote{Service: sources}
	}
	return pkgroute.Protocol{
		Name:         "cargo",
		Types:        []repo.PackageType{repo.Cargo},
		ErrorProfile: apierror.ProfileArtifactory,
		Sources:      classes,
		Reserved:     []string{"{repoKey}/reindex"},
		Routes: func(r chi.Router, k *pkgroute.Kit) {
			h := handler{k}
			r.Get("/index/config.json", h.config)
			r.Head("/index/config.json", h.config)
			r.Get("/index/*", h.index)
			r.Head("/index/*", h.index)
			r.Put("/api/v1/crates/new", h.publish)
			r.Get("/api/v1/crates/{name}/{version}/download", h.download)
			r.Head("/api/v1/crates/{name}/{version}/download", h.download)
			r.Delete("/api/v1/crates/{name}/{version}/yank", h.yank)
			r.Put("/api/v1/crates/{name}/{version}/unyank", h.yank)
			r.Get("/api/v1/crates/{name}", h.versions)
		},
	}
}

type handler struct{ k *pkgroute.Kit }

func failure(status int, message string) error { return apierror.New(status, message) }

func (h handler) replyError(w http.ResponseWriter, r *http.Request, err error) {
	if pkgroute.IsRefusal(err) {
		// The download policy's refusal is the kit's, so it keeps
		// Artifactory's envelope: 7.x answered a refused index/config.json
		// in it (RTFACT-29873). A remote's refusal that a revalidation
		// returns unmapped answers its own 404 and message, not a fault
		// (R4); other errors keep their answers.
		h.k.Error(w, r, pkgroute.SourceError(err, false))
		return
	}
	err = pkgroute.FillAnswer(r, err)
	var api *apierror.Error
	if errors.As(err, &api) {
		w.Header().Set("Content-Type", "application/json")
		if api.Status == http.StatusUnauthorized && !api.NoChallenge {
			// This envelope bypasses apierror.Write, which adds the challenge a
			// client waits for before it sends credentials.
			w.Header().Set("WWW-Authenticate", apierror.BasicChallenge)
		}
		w.WriteHeader(api.Status)
		_ = json.NewEncoder(w).
			Encode(map[string]any{"errors": []map[string]string{{"detail": api.Message}}})
		return
	}
	h.k.Error(w, r, err)
}

func configURL(r *http.Request) string {
	return baseurl.From(r.Context()) + "/artifactory/api/cargo/" + pkgroute.RequestFrom(r).Repo.Key
}

func (h handler) config(w http.ResponseWriter, r *http.Request) {
	if !h.k.RequireFolder(w, r, "", api.ActionRead) {
		return
	}
	// 7.x reads config.json through the download path at the repository's
	// root (RTFACT-29873 names '<repo>:config.json'), so its blackout and a
	// pattern on that path refuse it, though this server computes it (R1,
	// [I], #216).
	if err := h.k.CheckDocument(r, "config.json"); err != nil {
		h.replyError(w, r, err)
		return
	}
	if pkgroute.RequestFrom(r).Repo.Class == repo.Remote {
		_, result, err := h.remoteDocument(r, "index/config.json", "", false)
		// Nothing of the upstream's document is in the answer, so a caller who
		// may not fill the cache with it is still served, as on JFrog 7.184.0.
		// The refusal says that the upstream has one.
		if err != nil && !pkgroute.IsFillRefusal(err) {
			h.replyError(w, r, err)
			return
		}
		if result.Revalidate != nil {
			if err := result.Revalidate(r.Context()); err != nil {
				h.replyError(w, r, err)
				return
			}
		}
		if result.Used != nil {
			_ = result.Used(r.Context())
		}
	}
	c := pkgroute.RequestFrom(r).Repo
	authRequired := c.CargoAnonymousAccess == nil || !*c.CargoAnonymousAccess
	base := configURL(r)
	respond(
		w,
		r,
		map[string]any{"dl": base + "/api/v1/crates", "api": base, "auth-required": authRequired},
	)
}

func respond(w http.ResponseWriter, r *http.Request, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_ = json.NewEncoder(w).Encode(value)
}

func recordFor(ctx context.Context, st format.Store, it model.Item) (cargo.Record, error) {
	props, err := st.Items().Properties(ctx, it.ID)
	if err != nil {
		return cargo.Record{}, fmt.Errorf("cargo: read index properties: %w", err)
	}
	if len(props[cargo.RecordProperty]) != 1 {
		return cargo.Record{}, cargo.ErrInvalid
	}
	var rec cargo.Record
	if err = json.Unmarshal(
		[]byte(props[cargo.RecordProperty][0]),
		&rec,
	); err != nil || !rec.IsValid() ||
		rec.Checksum != it.Actual.SHA256 {
		return cargo.Record{}, cargo.ErrInvalid
	}
	return rec, nil
}

// localRecords returns the records of name's versions the caller may read.
// The caller has checked read permission on the crate's folder and the
// download policy of the document the records answer.
func (h handler) localRecords(r *http.Request, name string) ([]cargo.Record, error) {
	c := pkgroute.RequestFrom(r).Repo
	var out []cargo.Record
	after := ""
	for {
		items, next, err := h.k.DB().
			Items().
			Descendants(r.Context(), c.Key, false, "crates/"+name, kernel.Page{After: after, Limit: 100})
		if err != nil {
			return nil, fmt.Errorf("cargo: list crate versions: %w", err)
		}
		for _, it := range items {
			if it.Folder || !h.k.Can(r, it.FullPath(), api.ActionRead) {
				continue
			}
			n, v, ok := cargo.ParseCratePath(it.FullPath())
			if !ok || !strings.EqualFold(n, name) {
				continue
			}
			rec, err := recordFor(r.Context(), h.k.DB(), it)
			if err != nil || rec.Name != n || rec.Version != v {
				return nil, failure(http.StatusBadGateway, "invalid stored Cargo metadata")
			}
			out = append(out, rec)
			if len(out) > 10000 {
				return nil, failure(http.StatusBadGateway, "Cargo index exceeds limit")
			}
		}
		if next == "" {
			break
		}
		after = next
	}
	return out, nil
}

func (h handler) index(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(pkgroute.RequestFrom(r).Rest, "index/")
	parts := strings.Split(path, "/")
	name := parts[len(parts)-1]
	if !cargo.ValidName(name) || path != cargo.IndexPath(name) || strings.ToLower(name) != name {
		h.replyError(w, r, failure(http.StatusNotFound, "Cargo index path not found"))
		return
	}
	if !h.k.RequireFolder(w, r, "crates/"+name, api.ActionRead) {
		return
	}
	// 7.x keeps a crate's index file at index/<prefix>/<name> (RTFACT-30356)
	// and reads it through the download path, so the blackout and a pattern
	// on that path refuse it, and a pattern on one crate leaves its line
	// listed (R1, R3).
	if err := h.k.CheckDocument(r, "index/"+path); err != nil {
		h.replyError(w, r, err)
		return
	}
	if pkgroute.RequestFrom(r).Repo.Class == repo.Remote {
		data, result, err := h.remoteDocument(r, "index/"+path, name, false)
		if err != nil {
			h.replyError(w, r, err)
			return
		}
		data, result, err = h.filterRemoteIndex(r, name, data, result)
		if err != nil {
			h.replyError(w, r, err)
			return
		}
		h.serveRemoteBytes(w, r, data, result, "text/plain; charset=utf-8")
		return
	}
	records, err := h.localRecords(r, name)
	if err != nil {
		h.replyError(w, r, err)
		return
	}
	if len(records) == 0 {
		h.replyError(w, r, failure(http.StatusNotFound, "Cargo crate not found"))
		return
	}
	var out bytes.Buffer
	for _, rec := range records {
		line, _ := cargo.Encode(rec)
		out.WriteString(line)
		out.WriteByte('\n')
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	itemkit.ServeContent(w, r, name, model.Item{}.Updated, bytes.NewReader(out.Bytes()))
}

func (h handler) filterRemoteIndex(
	r *http.Request,
	name string,
	data []byte,
	result source.Result,
) ([]byte, source.Result, error) {
	records, err := parseIndex(data, name)
	if err != nil {
		return nil, result, err
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte{'\n'}), []byte{'\n'})
	var out bytes.Buffer
	paths := make([]string, 0, len(records))
	for i, rec := range records {
		cratePath := cargo.CratePath(rec.Name, rec.Version)
		if !h.k.Can(r, cratePath, api.ActionRead) {
			continue
		}
		// Compact the validated original line so versioned Cargo fields that
		// this server does not interpret remain intact.
		if err := json.Compact(&out, lines[i]); err != nil {
			return nil, result, source.ErrInvalidResult
		}
		out.WriteByte('\n')
		paths = append(paths, cratePath)
	}
	if len(paths) == 0 {
		return nil, result, failure(http.StatusNotFound, "Cargo crate not found")
	}
	prior := result.Revalidate
	// Read permission only: a crate the remote's patterns reject keeps its
	// line, and only its download refuses (R3).
	checkPermission := result.CheckPermission
	result.Revalidate = func(ctx context.Context) error {
		if prior != nil {
			if err := prior(ctx); err != nil {
				return err
			}
		}
		if checkPermission == nil {
			return source.ErrDenied
		}
		for _, path := range paths {
			if err := checkPermission(ctx, path); err != nil {
				return err
			}
		}
		return nil
	}
	return out.Bytes(), result, nil
}

type publishDependency struct {
	Name            string   `json:"name"`
	VersionReq      string   `json:"version_req"`
	Features        []string `json:"features"`
	Optional        bool     `json:"optional"`
	DefaultFeatures bool     `json:"default_features"`
	Target          *string  `json:"target"`
	Kind            string   `json:"kind"`
	Registry        *string  `json:"registry"`
	ExplicitName    *string  `json:"explicit_name_in_toml"`
}
type publishMetadata struct {
	Name        string              `json:"name"`
	Version     string              `json:"vers"`
	Deps        []publishDependency `json:"deps"`
	Features    map[string][]string `json:"features"`
	Links       *string             `json:"links"`
	RustVersion *string             `json:"rust_version"`
}

func decodePublish(body io.Reader) (publishMetadata, []byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(body, header[:]); err != nil {
		return publishMetadata{}, nil, cargo.ErrInvalid
	}
	n := binary.LittleEndian.Uint32(header[:])
	if n == 0 || n > maxPublishMetadata {
		return publishMetadata{}, nil, cargo.ErrInvalid
	}
	metaBytes := make([]byte, n)
	if _, err := io.ReadFull(body, metaBytes); err != nil {
		return publishMetadata{}, nil, cargo.ErrInvalid
	}
	var meta publishMetadata
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return meta, nil, cargo.ErrInvalid
	}
	if _, err := io.ReadFull(body, header[:]); err != nil {
		return meta, nil, cargo.ErrInvalid
	}
	n = binary.LittleEndian.Uint32(header[:])
	if n == 0 || n > cargo.MaxCrate {
		return meta, nil, cargo.ErrInvalid
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(body, data); err != nil {
		return meta, nil, cargo.ErrInvalid
	}
	var trailing [1]byte
	if got, _ := body.Read(trailing[:]); got != 0 {
		return meta, nil, cargo.ErrInvalid
	}
	return meta, data, nil
}

func (h handler) publish(w http.ResponseWriter, r *http.Request) {
	if pkgroute.RequestFrom(r).Repo.Class == repo.Remote {
		h.replyError(
			w,
			r,
			failure(http.StatusMethodNotAllowed, "remote Cargo repository is read-only"),
		)
		return
	}
	middleware.ContentBody(r)
	meta, data, err := decodePublish(io.LimitReader(r.Body, cargo.MaxCrate+maxPublishMetadata+16))
	if err != nil || !cargo.ValidName(meta.Name) || !cargo.ValidVersion(meta.Version) {
		h.replyError(w, r, failure(http.StatusBadRequest, "invalid Cargo publish body"))
		return
	}
	path := cargo.CratePath(meta.Name, meta.Version)
	if _, _, err = cargo.Inspect(
		r.Context(),
		bytes.NewReader(data),
		int64(len(data)),
		path,
	); err != nil {
		h.replyError(
			w,
			r,
			failure(http.StatusBadRequest, "crate manifest does not match publish metadata"),
		)
		return
	}
	if !h.k.Require(w, r, path, api.ActionWrite) {
		return
	}
	digest := sha256.Sum256(data)
	rec := cargo.Record{
		Name:        meta.Name,
		Version:     meta.Version,
		Deps:        []cargo.Dependency{},
		Checksum:    hex.EncodeToString(digest[:]),
		Features:    meta.Features,
		Links:       meta.Links,
		RustVersion: meta.RustVersion,
	}
	if rec.Features == nil {
		rec.Features = map[string][]string{}
	}
	for _, d := range meta.Deps {
		name := d.Name
		var actual *string
		if d.ExplicitName != nil {
			name = *d.ExplicitName
			actual = &d.Name
		}
		if d.Features == nil {
			d.Features = []string{}
		}
		kind := d.Kind
		if kind == "" {
			kind = "normal"
		}
		rec.Deps = append(
			rec.Deps,
			cargo.Dependency{
				Name:            name,
				Req:             d.VersionReq,
				Features:        d.Features,
				Optional:        d.Optional,
				DefaultFeatures: d.DefaultFeatures,
				Target:          d.Target,
				Kind:            kind,
				Registry:        d.Registry,
				Package:         actual,
			},
		)
	}
	line, err := cargo.Encode(rec)
	if err != nil {
		h.replyError(w, r, failure(http.StatusBadRequest, "invalid Cargo metadata"))
		return
	}
	info, err := h.k.Upload(r, bytes.NewReader(data))
	if err != nil {
		h.replyError(w, r, err)
		return
	}
	_, err = h.k.StoreNew(
		r,
		path,
		info,
		model.Properties{cargo.RecordProperty: {line}},
		kernel.Checksums{},
		func() error { return failure(http.StatusConflict, "Cargo version already exists") },
	)
	if err != nil {
		h.replyError(w, r, err)
		return
	}
	respond(
		w,
		r,
		map[string]any{
			"warnings": map[string]any{
				"invalid_categories": []string{},
				"invalid_badges":     []string{},
				"other":              []string{},
			},
		},
	)
}

func (h handler) download(w http.ResponseWriter, r *http.Request) {
	name, version := chi.URLParam(r, "name"), chi.URLParam(r, "version")
	if !cargo.ValidName(name) || !cargo.ValidVersion(version) {
		h.replyError(w, r, failure(http.StatusNotFound, "Cargo crate not found"))
		return
	}
	path := cargo.CratePath(name, version)
	if pkgroute.RequestFrom(r).Repo.Class != repo.Remote {
		h.k.ServeItem(w, r, path)
		return
	}
	h.remoteCrate(w, r, name, version, path)
}

func (h handler) yank(w http.ResponseWriter, r *http.Request) {
	if pkgroute.RequestFrom(r).Repo.Class == repo.Remote {
		h.replyError(
			w,
			r,
			failure(http.StatusMethodNotAllowed, "remote Cargo repository is read-only"),
		)
		return
	}
	name, version := chi.URLParam(r, "name"), chi.URLParam(r, "version")
	if !cargo.ValidName(name) || !cargo.ValidVersion(version) {
		h.replyError(w, r, failure(http.StatusBadRequest, "invalid Cargo crate identity"))
		return
	}
	path := cargo.CratePath(name, version)
	if !h.k.Require(w, r, path, api.ActionAnnotate) {
		return
	}
	it, err := h.k.DB().Items().Get(r.Context(), pkgroute.RequestFrom(r).Repo.Key, false, path)
	if err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			err = failure(http.StatusNotFound, "Cargo version not found")
		}
		h.replyError(w, r, err)
		return
	}
	rec, err := recordFor(r.Context(), h.k.DB(), it)
	if err != nil {
		h.replyError(w, r, failure(http.StatusBadGateway, "invalid stored Cargo metadata"))
		return
	}
	rec.Yanked = r.Method == http.MethodDelete
	line, _ := cargo.Encode(rec)
	if err = h.k.Annotate(
		r,
		it,
		model.Properties{
			cargo.RecordProperty: {line},
			cargo.YankedProperty: {fmt.Sprint(rec.Yanked)},
		},
		nil,
	); err != nil {
		h.replyError(w, r, err)
		return
	}
	respond(w, r, map[string]bool{"ok": true})
}

func (h handler) versions(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if !cargo.ValidName(name) {
		h.replyError(w, r, failure(http.StatusNotFound, "Cargo crate not found"))
		return
	}
	if pkgroute.RequestFrom(r).Repo.Class == repo.Remote {
		h.replyError(
			w,
			r,
			failure(http.StatusMethodNotAllowed, "remote Cargo versions API unavailable"),
		)
		return
	}
	if !h.k.CanFolder(r, "crates/"+name, api.ActionRead) {
		h.replyError(w, r, failure(http.StatusForbidden, "Cargo crate read denied"))
		return
	}
	// 7.x ignores a blacked-out repository and serves no download from it;
	// where it would keep this answer is not documented, so its patterns
	// do not refuse it (R2a, [I], #216).
	if err := h.k.CheckBlackedOut(r, "api/v1/crates/"+name); err != nil {
		h.replyError(w, r, err)
		return
	}
	records, err := h.localRecords(r, name)
	if err != nil {
		h.replyError(w, r, err)
		return
	}
	if len(records) == 0 {
		h.replyError(w, r, failure(http.StatusNotFound, "Cargo crate not found"))
		return
	}
	respond(w, r, map[string]any{"crate": map[string]any{"name": name}, "versions": records})
}

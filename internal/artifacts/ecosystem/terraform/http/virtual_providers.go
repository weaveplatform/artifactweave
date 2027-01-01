package terraformhttp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	tf "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraform"
)

func (h handler) virtualProvider(w http.ResponseWriter, r *http.Request, q providerOp) {
	members, err := h.k.MergeMembers(r, "")
	if err != nil {
		h.virtualModuleError(w, r, err)
		return
	}
	parts := []virtual.Part[[]tf.ProviderVersion[virtualProviderVersion]]{}
	mirror := virtualMirror{archives: map[string]remoteMirrorArchive{}}
	for _, mr := range members {
		c := pkgroute.RequestFrom(mr).Repo
		if !providerMember(c) {
			continue
		}
		if !q.isList && !q.isMirror {
			doc, reads, paths, e := h.virtualProviderDownload(r, mr, q)
			if e != nil {
				if modulePassedOver(e) {
					continue
				}
				h.k.Error(w, r, e)
				return
			}
			h.serveProviderJSON(w, r, doc, reads, paths)
			return
		}
		versions, e := h.virtualProviderPart(r, mr, q)
		if e != nil {
			if modulePassedOver(e) {
				continue
			}
			h.k.Error(w, r, e)
			return
		}
		if !q.isList {
			for _, version := range versions {
				if version.Version != q.version {
					continue
				}
				archives, reads, paths, e := h.virtualMirrorVersion(r, q, version.Value, mirror.archives)
				if e != nil {
					if modulePassedOver(e) {
						continue
					}
					h.k.Error(w, r, e)
					return
				}
				mirror.add(archives, reads, paths)
			}
			continue
		}
		parts = append(parts, virtual.Part[[]tf.ProviderVersion[virtualProviderVersion]]{Member: c, Doc: versions})
	}
	if !q.isList {
		if len(mirror.archives) == 0 {
			h.k.Error(w, r, missing())
			return
		}
		h.serveProviderJSON(w, r, map[string]any{"archives": mirror.archives}, mirror.reads, mirror.paths)
		return
	}
	h.virtualProviderList(w, r, q, parts)
}

// virtualMirror is the union of the members' archives of one version, the
// first member holding a platform supplying it.
type virtualMirror struct {
	archives map[string]remoteMirrorArchive
	reads    []source.Result
	paths    []disclosed
}

func (m *virtualMirror) add(archives map[string]remoteMirrorArchive, reads []source.Result, paths []disclosed) {
	maps.Copy(m.archives, archives)
	m.reads = append(m.reads, reads...)
	m.paths = append(m.paths, paths...)
}

// providerSuppliers groups the members' records of each version in member
// order.
func providerSuppliers(parts []virtual.Part[[]tf.ProviderVersion[virtualProviderVersion]]) map[string][]virtualProviderVersion {
	out := map[string][]virtualProviderVersion{}
	for _, part := range parts {
		for _, v := range part.Doc {
			out[v.Version] = append(out[v.Version], v.Value)
		}
	}
	return out
}

// unionPlatforms is the listing row of a version several members hold: the
// first member's, with the platforms of them all, as JFrog 7.184.0 was
// captured answering. A download of each platform finds its own holder. An
// upstream may leave platforms out, and the row then leaves them out too,
// since a partial list would deny what a download serves.
//
// used are the members the row is made from. Only they are fenced before
// delivery: one that adds nothing cannot fail the listing.
func unionPlatforms(suppliers []virtualProviderVersion) (row remoteProviderVersion, used []virtualProviderVersion) {
	first := suppliers[0]
	row, used = first.wire, []virtualProviderVersion{first}
	row.Platforms = slices.Clone(row.Platforms)
	if len(row.Platforms) == 0 {
		return row, used
	}
	for _, s := range suppliers[1:] {
		if len(s.wire.Platforms) == 0 {
			row.Platforms = s.wire.Platforms
			return row, []virtualProviderVersion{first, s}
		}
		held := len(row.Platforms)
		for _, p := range s.wire.Platforms {
			if !slices.Contains(row.Platforms, p) {
				row.Platforms = append(row.Platforms, p)
			}
		}
		if len(row.Platforms) > held {
			used = append(used, s)
		}
	}
	return row, used
}

func (h handler) virtualProviderList(w http.ResponseWriter, r *http.Request, q providerOp, parts []virtual.Part[[]tf.ProviderVersion[virtualProviderVersion]]) {
	for {
		versions, err := (tf.ProviderMerger[virtualProviderVersion]{}).Merge(r.Context(), parts)
		if err != nil {
			h.k.Error(w, r, err)
			return
		}
		if len(versions) == 0 {
			h.k.Error(w, r, missing())
			return
		}
		suppliers := providerSuppliers(parts)
		rows := []remoteProviderVersion{}
		mirror := map[string]any{}
		for _, v := range versions {
			row, used := unionPlatforms(suppliers[v.Version])
			if q.isMirror {
				// A mirror's index names the version alone.
				used = used[:1]
			}
			rows, suppliers[v.Version] = append(rows, row), used
			mirror[v.Version] = struct{}{}
		}
		var doc any = map[string]any{"versions": rows}
		if q.isMirror {
			doc = map[string]any{"versions": mirror}
		}
		// Rendering precedes the last ownership fence; a failed supplier is
		// removed before the union is recomputed.
		if _, err := json.Marshal(doc); err != nil {
			h.k.Error(w, r, fmt.Errorf("terraform provider response: %w", err))
			return
		}
		retry := false
		reads := []source.Result{}
		for _, v := range versions {
			for _, value := range suppliers[v.Version] {
				if err := h.virtualProviderVersionFence(r, value); err != nil {
					if !modulePassedOver(err) {
						h.k.Error(w, r, err)
						return
					}
					dropProviderVersion(parts, pkgroute.RequestFrom(value.member).Repo.Key, v.Version)
					retry = true
					continue
				}
				reads = append(reads, value.reads...)
				reads = append(reads, source.Result{Revalidate: func(ctx context.Context) error { return h.virtualProviderVersionFence(r.WithContext(ctx), value) }})
			}
		}
		if retry {
			continue
		}
		h.serveProviderJSON(w, r, doc, reads, nil)
		return
	}
}

// dropProviderVersion removes member owner's record of version from parts.
func dropProviderVersion(parts []virtual.Part[[]tf.ProviderVersion[virtualProviderVersion]], owner, version string) {
	for i := range parts {
		if parts[i].Member.Key == owner {
			parts[i].Doc = slices.DeleteFunc(parts[i].Doc, func(candidate tf.ProviderVersion[virtualProviderVersion]) bool {
				return candidate.Version == version
			})
		}
	}
}

func (h handler) virtualProviderDownload(r, mr *http.Request, q providerOp) (any, []source.Result, []disclosed, error) {
	if pkgroute.RequestFrom(mr).Repo.Class == repo.Remote {
		return h.virtualRemoteProviderDownload(r, mr, q)
	}
	if !h.k.CanFolder(mr, "", api.ActionRead) {
		return nil, nil, nil, missing()
	}
	versions, err := h.providerVersions(mr, q.name, false, false)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, v := range versions {
		if v.version != q.version {
			continue
		}
		for _, a := range v.archives {
			if a.os != q.os || a.arch != q.arch {
				continue
			}
			items := []model.Item{a.item, v.sums, v.signature}
			paths := []string{a.item.FullPath(), v.sums.FullPath(), v.signature.FullPath()}
			if err := h.virtualProviderAdmit(r, mr, paths); err != nil {
				if modulePassedOver(err) {
					continue
				}
				return nil, nil, nil, err
			}
			// Optional protocol metadata obeys the same visibility as the
			// version list; a hidden manifest cannot reappear in a descriptor.
			if v.manifest.ID != 0 {
				allowed, err := h.virtualProviderAllowed(r, mr, v.manifest.FullPath())
				if err != nil {
					return nil, nil, nil, err
				}
				if allowed {
					paths = append(paths, v.manifest.FullPath())
				} else {
					v.manifest = model.Item{}
				}
			}
			doc, err := h.providerDownloadData(mr, v, a)
			if err != nil {
				return nil, nil, nil, err
			}
			for index, key := range []string{"download_url", "shasums_url", "shasums_signature_url"} {
				doc[key], err = h.virtualLocalProviderURL(r, mr, q, items[index], index)
				if err != nil {
					return nil, nil, nil, err
				}
			}
			if err := h.virtualProviderFileFence(r, mr, paths); err != nil {
				return nil, nil, nil, err
			}
			read := source.Result{Revalidate: func(ctx context.Context) error { return h.virtualProviderFileFence(r.WithContext(ctx), mr, paths) }}
			return doc, []source.Result{read}, nil, nil
		}
	}
	return nil, nil, nil, missing()
}

func (h handler) virtualRemoteProviderDownload(r, mr *http.Request, q providerOp) (any, []source.Result, []disclosed, error) {
	if !h.k.Can(mr, providerDocument(q), api.ActionRead) {
		return nil, nil, nil, missing()
	}
	if err := h.k.CheckDocument(mr, providerDocument(q)); err != nil {
		return nil, nil, nil, fmt.Errorf("terraform provider metadata policy: %w", err)
	}
	versions, index, err := h.upstreamProviderVersions(mr, q)
	if err != nil {
		return nil, nil, nil, err
	}
	if !slices.ContainsFunc(versions, func(v remoteProviderVersion) bool { return v.Version == q.version }) {
		return nil, nil, nil, missing()
	}
	bundle, err := h.providerBundle(mr, q, func(paths []string) error { return h.virtualProviderAdmit(r, mr, paths) })
	defer bundle.close()
	if err != nil {
		return nil, nil, nil, err
	}
	doc := map[string]json.RawMessage{}
	for key, value := range bundle.metadata.doc {
		doc[key] = value
	}
	for index, key := range []string{"download_url", "shasums_url", "shasums_signature_url"} {
		target, err := h.virtualRemoteProviderURL(r, mr, bundle, index)
		if err != nil {
			return nil, nil, nil, err
		}
		doc[key], _ = json.Marshal(target)
	}
	reads := append([]source.Result{index}, bundle.results...)
	if err := combineModuleFences(reads, permissionCheck, bundle.disclosed())(r.Context()); err != nil {
		return nil, nil, nil, err
	}
	if err := h.virtualProviderFileFence(r, mr, bundle.paths); err != nil {
		return nil, nil, nil, err
	}
	paths := append([]string(nil), bundle.paths...)
	reads = append(reads, source.Result{Revalidate: func(ctx context.Context) error { return h.virtualProviderFileFence(r.WithContext(ctx), mr, paths) }})
	return doc, reads, bundle.disclosed(), nil
}

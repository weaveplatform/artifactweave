package terraformhttp

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// adds reports whether v may hold a platform that have lacks; one whose
// upstream names no platforms may.
func (v virtualProviderVersion) adds(have map[string]remoteMirrorArchive) bool {
	if v.upstreamMirror {
		for platform := range v.mirror {
			if _, ok := have[platform]; !ok {
				return true
			}
		}
		return false
	}
	return len(v.wire.Platforms) == 0 || slices.ContainsFunc(v.wire.Platforms, func(p remotePlatform) bool {
		_, ok := have[p.OS+"_"+p.Arch]
		return !ok
	})
}

// virtualMirrorVersion is one member's archives of a version, without the
// platforms an earlier member already supplied (have). The platforms a later
// remote member adds are listed without downloading their archives: one the
// cache does not hold has its zh hash alone, from the verified SHA256SUMS,
// which Terraform takes as it takes h1.
func (h handler) virtualMirrorVersion(
	r *http.Request,
	q providerOp,
	v virtualProviderVersion,
	have map[string]remoteMirrorArchive,
) (map[string]remoteMirrorArchive, []source.Result, []disclosed, error) {
	// A member that adds no platform is not fenced, so it cannot fail the
	// answer the earlier members give.
	if !v.adds(have) {
		return nil, nil, nil, missing()
	}
	if err := h.virtualProviderVersionFence(r, v); err != nil {
		return nil, nil, nil, err
	}
	q.isCachedOnly = len(have) > 0
	out := map[string]remoteMirrorArchive{}
	reads := append([]source.Result(nil), v.reads...)
	paths := []disclosed{}
	if v.local != nil {
		for _, a := range v.local.archives {
			if _, ok := have[a.os+"_"+a.arch]; ok {
				continue
			}
			q.os, q.arch = a.os, a.arch
			target, err := h.virtualLocalProviderURL(r, v.member, q, a.item, 0)
			if err != nil {
				return nil, nil, nil, err
			}
			entry := remoteMirrorArchive{URL: target}
			if a.h1 != "" {
				entry.Hashes = []string{a.h1}
			}
			out[a.os+"_"+a.arch] = entry
		}
	} else {
		platforms := v.wire.Platforms
		if v.upstreamMirror {
			platforms = []remotePlatform{}
			for platform := range v.mirror {
				os, arch, _ := strings.Cut(platform, "_")
				platforms = append(platforms, remotePlatform{OS: os, Arch: arch})
			}
		}
		if len(platforms) == 0 {
			platforms = providerPlatforms
		}
		for _, platform := range platforms {
			if _, ok := have[platform.OS+"_"+platform.Arch]; ok {
				continue
			}
			q.os, q.arch = platform.OS, platform.Arch
			q.isUpstreamMirror = v.upstreamMirror
			var bundle providerBundle
			var err error
			if v.upstreamMirror {
				entry := v.mirror[platform.OS+"_"+platform.Arch]
				if err = h.virtualProviderAdmit(r, v.member, []string{entry.path}); err == nil {
					bundle, err = h.providerMirrorArchive(v.member, q, entry, v.mirrorMetadata, v.mirrorDigest)
				}
			} else {
				bundle, err = h.providerBundle(v.member, q, func(paths []string) error { return h.virtualProviderAdmit(r, v.member, paths) })
			}
			defer bundle.close()
			if err != nil {
				var answer *apierror.Error
				if errors.As(err, &answer) && answer.Status == 404 {
					continue
				}
				return nil, nil, nil, err
			}
			target, err := h.virtualRemoteProviderURL(r, v.member, bundle, 0)
			if err != nil {
				return nil, nil, nil, err
			}
			entry := remoteMirrorArchive{URL: target, Hashes: []string{"zh:" + strings.ToLower(bundle.metadata.Shasum)}}
			if bundle.h1 != "" {
				entry.Hashes = append([]string{bundle.h1}, entry.Hashes...)
			}
			if v.upstreamMirror {
				entry = v.mirror[platform.OS+"_"+platform.Arch]
				entry.URL = target
				if len(entry.Hashes) == 0 {
					entry.Hashes = []string{bundle.h1}
				}
			}
			out[platform.OS+"_"+platform.Arch] = entry
			if bundle.isDeferred {
				// No read fences the archive, so its path is checked here.
				member, files := v.member, bundle.paths
				reads = append(reads, source.Result{Revalidate: func(ctx context.Context) error {
					return h.virtualProviderFileFence(r.WithContext(ctx), member, files)
				}})
			}
			reads = append(reads, bundle.results...)
			paths = append(paths, bundle.disclosed()...)
			if err := h.virtualProviderFileFence(r, v.member, bundle.paths); err != nil {
				return nil, nil, nil, err
			}
		}
	}
	if len(out) == 0 {
		return nil, nil, nil, missing()
	}
	value := v
	reads = append(reads, source.Result{Revalidate: func(ctx context.Context) error { return h.virtualProviderVersionFence(r.WithContext(ctx), value) }})
	return out, reads, paths, nil
}

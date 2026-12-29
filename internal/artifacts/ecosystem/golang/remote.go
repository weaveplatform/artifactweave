package golang

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	modzip "golang.org/x/mod/zip"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
)

// GoSource is the GOPROXY reader for the P10 virtual resolver and the reader
// of the checksum database. It never falls back to a VCS.
// Source must be the application's authority-fenced source service, not a raw
// transport or cache backend. Callers retain the result's delivery/usage hooks.
type GoSource struct {
	Source interface {
		Read(context.Context, source.Request) (source.Result, error)
	}
	// SumDB says where the checksum database is, and whether it is relayed.
	SumDB SumDB
}

// Read fetches the GOPROXY resource that q.Resource.Path names (a module's
// @v/list or @latest, or a version's .info, .mod or .zip, with the module
// path case-escaped or not), or the checksum database path below
// SumDBPrefix, from the remote repository q.Repo through Source.
// GoResource, or SumDB.Resource, rebuilds the resource from the path and method alone,
// keeping only the caller's range and conditional fields, so a caller
// cannot choose the upstream target or validation. The rest of q (subject,
// access, project, visited incarnations) passes through to Source's fences.
// It returns source.ErrUnsupported when Source is nil or q.Repo is not a
// remote Go repository, source.ErrInvalidRequest when the path or method
// names no Go read, and otherwise Source's error wrapped with "go upstream
// source", which errors.Is still matches.
func (g GoSource) Read(ctx context.Context, q source.Request) (source.Result, error) {
	if g.Source == nil || q.Repo.Class != repo.Remote || q.Repo.PackageType != repo.Go {
		return source.Result{}, source.ErrUnsupported
	}
	resource, err := g.resource(q.Resource.Path, q.Resource.Method)
	if err != nil {
		return source.Result{}, err
	}
	resource.Range, resource.IfRange = q.Resource.Range, q.Resource.IfRange
	resource.IfNoneMatch, resource.IfModifiedSince = q.Resource.IfNoneMatch, q.Resource.IfModifiedSince
	q.Resource = resource
	out, err := g.Source.Read(ctx, q)
	if err != nil {
		return out, fmt.Errorf("go upstream source: %w", err)
	}
	return out, nil
}

func (g GoSource) resource(path, method string) (source.Resource, error) {
	if !strings.HasPrefix(path, SumDBPrefix) {
		return GoResource(path, method)
	}
	r, err := g.SumDB.Resource(path, method)
	if errors.Is(err, ErrSumDBPath) {
		return r, source.ErrInvalidRequest
	}
	return r, err
}

// GoResource separates the case-decoded storage/permission identity from the
// escaped GOPROXY target. Module ZIPs and go.mod files are immutable. Info,
// list and latest retain the existing format's metadata classification and
// remain authoritative upstream bytes, independent of downloaded cache items.
// The resource's Validate checks the complete body before it is admitted
// (ErrGoResponse). An empty method means GET; any method but GET and HEAD,
// and a path that names no Go read or cannot be case-escaped, answer
// source.ErrInvalidRequest.
func GoResource(path, method string) (source.Resource, error) {
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodHead {
		return source.Resource{}, source.ErrInvalidRequest
	}
	q, err := ParseRequest(path)
	if err != nil {
		return source.Resource{}, source.ErrInvalidRequest
	}
	escaped, err := module.EscapePath(q.Module)
	if err != nil {
		return source.Resource{}, source.ErrInvalidRequest
	}
	r := source.Resource{
		Kind:          source.ResourceKindArtifact,
		Method:        method,
		Variant:       "goproxy-v1",
		GoneIsMissing: true,
	}
	switch q.Kind {
	case KindList:
		r.Kind, r.Path, r.UpstreamPath = source.ResourceKindVersions, q.Module+"/@v/list", escaped+"/@v/list"
		r.Accept = "text/plain"
	case KindLatest:
		r.Kind, r.Path, r.UpstreamPath = source.ResourceKindMetadata, q.Module+"/@latest", escaped+"/@latest"
		r.Accept = "application/json"
	default:
		version, escapeErr := module.EscapeVersion(q.Version)
		if escapeErr != nil {
			return source.Resource{}, source.ErrInvalidRequest
		}
		if q.Kind == KindInfo {
			r.Kind = source.ResourceKindMetadata
		}
		f := q.File()
		r.Path, r.UpstreamPath = f.Path(), escaped+"/@v/"+version+"."+f.Ext
		r.Accept = map[Kind]string{
			KindInfo: "application/json", KindMod: "text/plain",
			KindZip: "application/zip",
		}[q.Kind]
	}
	r.UpstreamPath = (&url.URL{Path: r.UpstreamPath}).EscapedPath()
	r.Validate = func(ctx context.Context, body io.ReadSeeker, size int64) error {
		return validateGoResource(ctx, q, body, size)
	}
	return r, nil
}

func validateGoResource(
	ctx context.Context,
	q Request,
	body io.ReadSeeker,
	size int64,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("validate go response: %w", err)
	}
	if q.Kind == KindZip {
		return validateGoZip(ctx, q.File(), body, size)
	}
	limit := int64(MaxInfo)
	switch q.Kind {
	case KindMod:
		limit = modzip.MaxGoMod
	case KindList:
		limit = 4 << 20
	}
	if size < 0 || size > limit {
		return ErrGoResponse
	}
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || int64(len(data)) != size {
		return ErrGoResponse
	}
	switch q.Kind {
	case KindList:
		return validateGoList(q.Module, data)
	case KindMod:
		f, parseErr := modfile.ParseLax("go.mod", data, nil)
		if parseErr != nil || f.Module == nil || f.Module.Mod.Path != q.Module {
			return ErrGoResponse
		}
		return nil
	case KindLatest:
		var fields map[string]json.RawMessage
		var version string
		if json.Unmarshal(data, &fields) != nil ||
			json.Unmarshal(fields["Version"], &version) != nil {
			return ErrGoResponse
		}
		selected, parseErr := ParseRequest(q.Module + "/@v/" + version + ".info")
		if parseErr != nil {
			return ErrGoResponse
		}
		q = selected
	}
	if err = CheckInfo(q.File(), data); err != nil {
		return ErrGoResponse
	}
	return nil
}

func validateGoList(modulePath string, data []byte) error {
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) > 2 {
			return ErrGoResponse
		}
		if _, err := ParseRequest(modulePath + "/@v/" + fields[0] + ".info"); err != nil {
			return ErrGoResponse
		}
		// Artifactory's optional timestamp extension is preserved byte-for-byte.
		if len(fields) == 2 {
			if _, err := time.Parse(time.RFC3339, fields[1]); err != nil {
				return ErrGoResponse
			}
		}
	}
	return nil
}

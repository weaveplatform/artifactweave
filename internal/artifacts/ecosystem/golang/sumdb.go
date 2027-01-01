package golang

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/tlog"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
)

// The paths of the checksum database below a repository key.
const (
	// SumDBPrefix starts every checksum database path. The first element of
	// a module path contains a dot, so it never names a module.
	SumDBPrefix = "sumdb/"
	// SumDBRoot is the one database artifactweave relays, which is the go
	// command's default.
	SumDBRoot = SumDBPrefix + "sum.golang.org"
	// SumDBSupported is the go command's probe. The proxy answers it itself:
	// the database serves no such path.
	SumDBSupported = SumDBRoot + "/supported"
	// DefaultSumDBURL is where the database is asked.
	DefaultSumDBURL = "https://sum.golang.org"
)

// Limits of what is accepted from the database. A signed tree head is about
// 200 bytes and a lookup adds one module version's two hash lines, so either
// limit leaves room for many signatures and long module paths.
const (
	maxSumDBTreeHead = 64 << 10
	maxSumDBLookup   = 128 << 10
	// sumDBTileHeight is the only tile height the database serves.
	sumDBTileHeight = 8
)

// ErrSumDBPath is a path that names nothing the checksum database proxy
// serves. It is refused without asking the database.
var ErrSumDBPath = errors.New("golang: no checksum database path")

// errSumDBURL leaves the URL out, since it may hold credentials.
var errSumDBURL = errors.New("golang: the checksum database URL must be an http or https URL " +
	"without credentials, a query or a fragment")

// Settings are the Go format's server-wide options. The zero value is the
// default.
type Settings struct {
	// SumDB is the checksum database proxy's.
	SumDB SumDB
}

// SumDB configures the checksum database proxy. The zero value serves
// DefaultSumDBURL, as 7.x does.
type SumDB struct {
	// Disabled turns the proxy off, as artifactory.go.sumdb.enabled=false
	// does (go.sumdb.enabled, negated).
	Disabled bool
	// URL replaces DefaultSumDBURL, as artifactory.go.sumdb.url.override does
	// (go.sumdb.url).
	URL string
}

// CheckSumDBURL refuses a database URL the proxy could not use: one that is
// not absolute HTTP or HTTPS, and one with credentials, a query or a
// fragment, which would be kept in the cache key or lost.
func CheckSumDBURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errSumDBURL
	}
	return nil
}

// Serves reports whether path, below a repository key, is one the proxy
// serves: SumDBSupported, or a path Resource relays.
func (s SumDB) Serves(path string) bool {
	if s.Disabled {
		return false
	}
	_, err := sumDBCheck(path)
	return path == SumDBSupported || err == nil
}

// Resource is the trusted resource for a checksum database path that is
// relayed: the signed tree head, a lookup or a hash tile. The target is the
// database's own host, because a module proxy need not serve its database
// (proxy.golang.org answers 404 for sum.golang.org). The host gets none of
// the remote's credentials unless it is the remote's own origin, and its
// failures leave the remote's availability alone. Only the repository's
// blackout refuses it (BlackoutOnly). Like any other remote file it enters
// the cache only for a caller with Deploy/Cache, as captured on JFrog
// 7.184.0.
//
// A path the proxy does not relay answers ErrSumDBPath, and a method other
// than GET and HEAD source.ErrInvalidRequest.
func (s SumDB) Resource(path, method string) (source.Resource, error) {
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodHead {
		return source.Resource{}, source.ErrInvalidRequest
	}
	if s.Disabled {
		return source.Resource{}, ErrSumDBPath
	}
	check, err := sumDBCheck(path)
	if err != nil {
		return source.Resource{}, err
	}
	base := s.URL
	if base == "" {
		base = DefaultSumDBURL
	}
	r := source.Resource{
		Kind:   source.ResourceKindArtifact,
		Method: method,
		Path:   path,
		// A path that passed the check holds no character a URL path
		// escapes, and the go command sends "!" as it is.
		ExternalURL:       strings.TrimRight(base, "/") + strings.TrimPrefix(path, SumDBRoot),
		NoCrossOriginAuth: true,
		SeparateHost:      true,
		BlackoutOnly:      true,
		GoneIsMissing:     true,
		Variant:           "gosumdb-v1",
		Validate: func(ctx context.Context, body io.ReadSeeker, size int64) error {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("validate checksum database response: %w", err)
			}
			return check(body, size)
		},
	}
	if path == SumDBRoot+"/latest" {
		r.Kind = source.ResourceKindMetadata
	}
	return r, nil
}

// sumDBCheck is the shape check for the relayed path's body, or ErrSumDBPath.
// Only the shape is checked: the go command verifies the signature with the
// key built into it.
func sumDBCheck(path string) (func(io.Reader, int64) error, error) {
	rel, ok := strings.CutPrefix(path, SumDBRoot+"/")
	if !ok {
		return nil, ErrSumDBPath
	}
	if rel == "latest" {
		return bounded(maxSumDBTreeHead, checkTreeHead), nil
	}
	if key, ok := strings.CutPrefix(rel, "lookup/"); ok {
		if !validSumDBKey(key) {
			return nil, ErrSumDBPath
		}
		return bounded(maxSumDBLookup, checkSumDBRecord), nil
	}
	// ParseTilePath accepts a tile's canonical spelling alone. Level -1 is a
	// data tile, which the go command never asks for.
	tile, err := tlog.ParseTilePath(rel)
	if err != nil || tile.H != sumDBTileHeight || tile.L < 0 {
		return nil, ErrSumDBPath
	}
	want := int64(tile.W) * tlog.HashSize
	return func(_ io.Reader, size int64) error {
		if size != want {
			return ErrGoResponse
		}
		return nil
	}, nil
}

// validSumDBKey reports whether key is <module>@<version> as the go command
// sends it: both case-encoded and the version canonical.
func validSumDBKey(key string) bool {
	escapedPath, escapedVersion, ok := strings.Cut(key, "@")
	if !ok {
		return false
	}
	path, err := module.UnescapePath(escapedPath)
	if err != nil {
		return false
	}
	version, err := module.UnescapeVersion(escapedVersion)
	return err == nil && module.Check(path, version) == nil && module.CanonicalVersion(version) == version
}

// bounded reads a body of at most limit bytes for check.
func bounded(limit int64, check func([]byte) error) func(io.Reader, int64) error {
	return func(body io.Reader, size int64) error {
		if size < 0 || size > limit {
			return ErrGoResponse
		}
		data, err := io.ReadAll(io.LimitReader(body, limit+1))
		if err != nil || int64(len(data)) != size {
			return ErrGoResponse
		}
		return check(data)
	}
}

func checkSumDBRecord(data []byte) error {
	_, _, head, err := tlog.ParseRecord(data)
	if err != nil {
		return ErrGoResponse
	}
	return checkTreeHead(head)
}

// checkTreeHead requires what tlog.ParseTree does not: it ignores everything
// after the hash, so an unsigned head, which the go command refuses, would
// be cached and break builds until it expired.
func checkTreeHead(data []byte) error {
	// The signatures follow the last blank line, as note.Open splits a note.
	split := bytes.LastIndex(data, []byte("\n\n"))
	if split < 0 {
		return ErrGoResponse
	}
	if _, err := tlog.ParseTree(data[:split+1]); err != nil {
		return ErrGoResponse
	}
	signatures, ok := strings.CutSuffix(string(data[split+2:]), "\n")
	if !ok {
		return ErrGoResponse
	}
	for _, line := range strings.Split(signatures, "\n") {
		rest, ok := strings.CutPrefix(line, "— ")
		name, signature, separated := strings.Cut(rest, " ")
		if !ok || !separated || name == "" || signature == "" {
			return ErrGoResponse
		}
		if _, err := base64.StdEncoding.DecodeString(signature); err != nil {
			return ErrGoResponse
		}
	}
	return nil
}

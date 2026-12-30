package register

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
)

const (
	// slugLimit is the longest slug (research 46).
	slugLimit = 64
	// fallbackSlug names a predicate type that leaves nothing to name it by.
	fallbackSlug = "evidence"
	// slsaProvenance is the one predicate type whose slug a source gives:
	// the general rule would answer "provenance".
	slsaProvenance     = "https://slsa.dev/provenance/v1"
	slsaProvenanceSlug = "slsa-provenance"
	// workflow is the one category a source maps a slug to.
	workflow = "Workflow"
)

// AttachmentsFolder is the folder of a document's attachments, beside it.
const AttachmentsFolder = "attachments"

var (
	// versionSegment is a trailing segment that versions a predicate type,
	// such as v1, v0.1 or 1.0.
	versionSegment = regexp.MustCompile(`^[vV]?[0-9]+(\.[0-9]+)*$`)
	notSlug        = regexp.MustCompile(`[^a-z0-9]+`)
)

// Slug is the short name of a predicate type: its last path segment that is
// not a version, in lower case, with every run of other characters as one
// "-".
func Slug(predicateType string) string {
	if predicateType == slsaProvenance {
		return slsaProvenanceSlug
	}
	segments := strings.FieldsFunc(typePath(predicateType), func(r rune) bool { return r == '/' })
	for len(segments) > 0 && versionSegment.MatchString(segments[len(segments)-1]) {
		segments = segments[:len(segments)-1]
	}
	if len(segments) == 0 {
		return fallbackSlug
	}
	slug := strings.Trim(notSlug.ReplaceAllString(strings.ToLower(segments[len(segments)-1]), "-"), "-")
	if len(slug) > slugLimit {
		slug = strings.Trim(slug[:slugLimit], "-")
	}
	if slug == "" {
		return fallbackSlug
	}
	return slug
}

// typePath is the path of a predicate type that is a URL with a host, and
// the whole text of any other: a URN or a bare name has no host to drop.
func typePath(predicateType string) string {
	u, err := url.Parse(predicateType)
	if err != nil || u.Host == "" {
		return predicateType
	}
	return u.Path
}

// Category is the category of a slug, empty for every slug no source maps.
func Category(slug string) string {
	switch slug {
	case "promotion", slsaProvenanceSlug:
		return workflow
	default:
		return ""
	}
}

// ID is an evidence's identifier: the SHA-256, in hexadecimal, of the
// repository and the document's path in it.
func ID(repository, documentPath string) string {
	return hexSHA256(repository + ":" + documentPath)
}

// Folder is where the evidence of one content of one subject is kept:
// .evidence/<SHA-256 of the subject's path>/<the subject's SHA-256>.
func Folder(subjectPath, subjectSHA256 string) string {
	return path.Join(artifactsapi.EvidenceFolder, hexSHA256(subjectPath), subjectSHA256)
}

// FileName is a document's file name: <slug>-<millis>-<8 hex>.json, the
// upload time and the start of the document's SHA-256, and .sigstore.json
// for a Sigstore bundle.
func FileName(slug string, at time.Time, documentSHA256 string, bundle bool) string {
	ext := ".json"
	if bundle {
		ext = ".sigstore.json"
	}
	return fmt.Sprintf("%s-%d-%.8s%s", slug, at.UnixMilli(), documentSHA256, ext)
}

// AttachmentPath is where an attachment is kept below folder:
// attachments/<its SHA-256>-<the first 32 hex of it>-<its file name>.
func AttachmentPath(folder, attachmentSHA256, name string) string {
	return path.Join(folder, AttachmentsFolder, fmt.Sprintf("%s-%.32s-%s", attachmentSHA256, attachmentSHA256, path.Base(name)))
}

func hexSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

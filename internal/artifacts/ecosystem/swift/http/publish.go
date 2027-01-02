package swifthttp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	swiftfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/swift"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
)

const maxPublishMetadata = 64 << 10

// invalidArchive refuses a source archive that holds no valid package. The
// registry specification (4.6.1) gives 422 for a release the server will not
// publish.
func invalidArchive() error {
	return bad(http.StatusUnprocessableEntity, "invalid Swift source archive")
}

// decodeReader retains a malformed transfer encoding error even when the
// upload service translates its read error into a generic item error.
type decodeReader struct {
	io.Reader
	err error
}

func (d *decodeReader) Read(p []byte) (int, error) {
	n, err := d.Reader.Read(p)
	if err == nil {
		return n, nil
	}
	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}
	d.err = err
	return n, fmt.Errorf("swift: decode source archive: %w", err)
}

func (h handler) localPublish(w http.ResponseWriter, r *http.Request, p swiftfmt.Package) {
	path := p.ArchivePath()
	if !h.k.Require(w, r, path, api.ActionWrite) {
		return
	}
	info, metadata, err := h.uploadRelease(w, r)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	rc, _, err := h.k.Blobs().Open(r.Context(), info.Digests.SHA256)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	_, inspectErr := swiftfmt.InspectArchive(r.Context(), rc, info.Size)
	_ = rc.Close()
	if inspectErr != nil {
		h.k.Error(w, r, invalidArchive())
		return
	}
	props := model.Properties{}
	if len(metadata) > 0 {
		props[swiftfmt.MetadataProperty] = []string{string(metadata)}
	}
	_, err = h.k.StoreNew(r, path, info, props, kernel.Checksums{}, func() error {
		return bad(http.StatusConflict, "Swift release already exists")
	})
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	w.Header().Set("Content-Version", "1")
	w.Header().Set("Location", releaseURL(r, p))
	w.WriteHeader(http.StatusCreated)
}

func (h handler) uploadRelease(w http.ResponseWriter, r *http.Request) (blob.Info, []byte, error) {
	if r.Header.Get("X-Swift-Package-Signature-Format") != "" {
		return blob.Info{}, nil, bad(http.StatusUnprocessableEntity,
			"signed Swift archives are not accepted without signature validation")
	}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return blob.Info{}, nil, bad(http.StatusUnsupportedMediaType,
			"Swift publishing requires multipart/form-data")
	}
	middleware.ContentBody(r)
	r.Body = http.MaxBytesReader(w, r.Body, swiftfmt.MaxArchiveBytes+maxPublishMetadata+(1<<20))
	mr := multipart.NewReader(r.Body, params["boundary"])
	var info blob.Info
	var metadata []byte
	gotArchive, gotMetadata := false, false
	for {
		// NextPart silently decodes quoted-printable and removes its transfer
		// header, which would bypass the explicit Swift publish encoding policy.
		part, err := mr.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return blob.Info{}, nil, bad(http.StatusBadRequest, "malformed Swift publish form")
		}
		switch part.FormName() {
		case "source-archive":
			if gotArchive {
				return blob.Info{}, nil, bad(http.StatusBadRequest, "duplicate source archive")
			}
			gotArchive = true
			body := io.Reader(part)
			var decoded *decodeReader
			switch strings.ToLower(part.Header.Get("Content-Transfer-Encoding")) {
			case "", "binary", "8bit":
			case "base64":
				decoded = &decodeReader{Reader: base64.NewDecoder(base64.StdEncoding, part)}
				body = decoded
			default:
				return blob.Info{}, nil, bad(
					http.StatusBadRequest,
					"unsupported archive transfer encoding",
				)
			}
			info, err = h.k.Upload(r, io.LimitReader(body, swiftfmt.MaxArchiveBytes+1))
			if err != nil {
				if decoded != nil {
					var corrupt base64.CorruptInputError
					if errors.As(decoded.err, &corrupt) ||
						errors.Is(decoded.err, io.ErrUnexpectedEOF) {
						return blob.Info{}, nil, bad(
							http.StatusBadRequest,
							"invalid base64 source archive",
						)
					}
				}
				return blob.Info{}, nil, fmt.Errorf("swift: upload source archive: %w", err)
			}
			if info.Size > swiftfmt.MaxArchiveBytes {
				return blob.Info{}, nil, bad(
					http.StatusRequestEntityTooLarge,
					"Swift source archive exceeds limit",
				)
			}
			// An empty archive is not too large but holds no package, so it
			// gets the answer of any other archive that is not one (#1235).
			// Refusing it here, as the size check did, keeps the order in
			// which a form's faults are found.
			if info.Size == 0 {
				return blob.Info{}, nil, invalidArchive()
			}
		case "metadata":
			if gotMetadata {
				return blob.Info{}, nil, bad(http.StatusBadRequest, "duplicate Swift metadata")
			}
			gotMetadata = true
			metadata, err = io.ReadAll(io.LimitReader(part, maxPublishMetadata+1))
			if err != nil || len(metadata) > maxPublishMetadata {
				return blob.Info{}, nil, bad(
					http.StatusRequestEntityTooLarge,
					"Swift metadata exceeds limit",
				)
			}
			if len(metadata) > 0 {
				var value map[string]any
				if err := json.Unmarshal(metadata, &value); err != nil || value == nil {
					return blob.Info{}, nil, bad(
						http.StatusBadRequest,
						"invalid Swift metadata JSON",
					)
				}
				metadata, err = json.Marshal(value)
				if err != nil {
					return blob.Info{}, nil, fmt.Errorf("swift: metadata normalization: %w", err)
				}
			}
		case "source-archive-signature", "metadata-signature":
			return blob.Info{}, nil, bad(http.StatusUnprocessableEntity,
				"signed Swift releases require signature validation")
		default:
			return blob.Info{}, nil, bad(http.StatusBadRequest, "unknown Swift publish part")
		}
		if err := part.Close(); err != nil {
			return blob.Info{}, nil, bad(http.StatusBadRequest, "malformed Swift publish form")
		}
	}
	if !gotArchive {
		return blob.Info{}, nil, bad(http.StatusBadRequest, "missing source-archive part")
	}
	return info, metadata, nil
}

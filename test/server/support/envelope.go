package support

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// ErrEnvelope is wrapped by every CheckEnvelope failure.
var ErrEnvelope = errors.New("error envelope")

// CheckEnvelope reports whether body, answered with status and contentType,
// is an error document of profile's shape: the keys apierror.Write renders
// for the profile and no others, each of its type, and the status wherever
// the profile carries one. ProfileText has no structure, so its check is a
// text/plain content type and a body that is not empty. The shapes are read
// from apierror's envelope, not from a client: a client that decodes
// leniently would pass a body of another service's shape, which is the
// fault the check exists to catch.
func CheckEnvelope(profile apierror.Profile, status int, contentType string, body []byte) error {
	if profile == apierror.ProfileText {
		media, _, err := mime.ParseMediaType(contentType)
		switch {
		case err != nil || media != "text/plain":
			return fmt.Errorf("%w: content type %q, want text/plain", ErrEnvelope, contentType)
		case len(bytes.TrimSpace(body)) == 0:
			return fmt.Errorf("%w: empty text body", ErrEnvelope)
		}
		return nil
	}
	if profile == apierror.ProfileSCIM {
		// RFC 7644 section 3.1 names this media type for every SCIM answer, and
		// Entra requires it on all of them.
		if media, _, err := mime.ParseMediaType(contentType); err != nil || media != "application/scim+json" {
			return fmt.Errorf("%w: content type %q, want application/scim+json", ErrEnvelope, contentType)
		}
	}
	var doc map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil || doc == nil {
		return fmt.Errorf("%w: body is not a JSON object: %q", ErrEnvelope, clip(body))
	}
	shape, ok := envelopeShapes[profile]
	if !ok {
		return fmt.Errorf("%w: no shape for profile %d", ErrEnvelope, profile)
	}
	if err := shape(doc, status); err != nil {
		return fmt.Errorf("%w: %w: %q", ErrEnvelope, err, clip(body))
	}
	return nil
}

func clip(body []byte) string {
	const limit = 300
	if len(body) > limit {
		return string(body[:limit]) + "..."
	}
	return string(body)
}

// field is one key of an envelope object and the rule its value meets.
type field struct {
	name     string
	optional bool
	check    func(v any, status int) error
}

// envelopeShapes are the documents apierror's envelope function renders,
// key for key. A profile renders "detail" or "details" only when the error
// carries one, so those keys are optional.
var envelopeShapes = map[apierror.Profile]func(map[string]any, int) error{
	apierror.ProfileArtifactory: object(
		field{name: "errors", check: items(statusItem)},
	),
	apierror.ProfileAccess: object(
		field{name: "errors", check: items(codeItem(false))},
	),
	apierror.ProfileOCI: object(
		field{name: "errors", check: items(codeItem(true))},
	),
	apierror.ProfileXray: object(field{name: "error", check: str}),
	apierror.ProfileNPM:  object(field{name: "error", check: str}),
	apierror.ProfileTerraformRegistry: object(field{name: "errors", check: list(func(v any, _ int) error {
		return str(v, 0)
	})}),
	apierror.ProfileTerraformBackend: object(field{name: "errors", check: items(object(
		field{name: "status", check: func(v any, status int) error {
			if v != strconv.Itoa(status) {
				return fmt.Errorf("status %v, want %q", v, strconv.Itoa(status))
			}
			return nil
		}},
		field{name: "title", check: str},
		field{name: "detail", check: str},
	))}),
	apierror.ProfileJFrogDistribution: object(
		field{name: "status_code", check: statusNumber},
		field{name: "message", check: str},
		field{name: "errors", check: items(statusItem)},
		field{name: "detail", optional: true, check: anything},
	),
	apierror.ProfileArtifactoryLegacy: object(
		field{name: "errors", check: items(statusItem)},
		field{name: "error", check: str},
		field{name: "message", check: str},
	),
	apierror.ProfileImportExport: object(
		field{name: "errors", check: items(statusItem)},
		field{name: "error", check: str},
	),
	apierror.ProfilePlatformFederation: object(
		field{name: "code", check: nonEmpty},
		field{name: "message", check: str},
		field{name: "details", optional: true, check: func(v any, _ int) error {
			details, ok := v.(map[string]any)
			if !ok {
				return fmt.Errorf("details %T, want an object", v)
			}
			for k, d := range details {
				if _, ok := d.(string); !ok {
					return fmt.Errorf("details.%s %T, want a string", k, d)
				}
			}
			return nil
		}},
	),
	apierror.ProfileGrid: object(
		field{name: "code", check: str},
		field{name: "message", check: str},
		field{name: "details", optional: true, check: anything},
	),
	apierror.ProfileOneModel: object(
		field{name: "code", check: func(v any, status int) error {
			if v != http.StatusText(status) {
				return fmt.Errorf("code %v, want %q", v, http.StatusText(status))
			}
			return nil
		}},
		field{name: "message", check: nonEmpty},
	),
	apierror.ProfileAPM:           problemShape,
	apierror.ProfileSwiftRegistry: problemShape,
	apierror.ProfileSCIM:          scimShape,
	apierror.ProfileEvidence:      object(field{name: "errors", check: items(evidenceItem)}),
	apierror.ProfilePub: object(field{name: "error", check: func(v any, status int) error {
		inner, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("error %T, want an object", v)
		}
		return object(field{name: "code", check: str}, field{name: "message", check: str})(inner, status)
	}}),
}

// scimShape is the RFC 7644 section 3.12 error body: the error schema URN,
// the status as a string, and a scimType only as a string.
var scimShape = object(
	field{name: "schemas", check: list(func(v any, _ int) error {
		if v != "urn:ietf:params:scim:api:messages:2.0:Error" {
			return fmt.Errorf("schema %v, want the SCIM error URN", v)
		}
		return nil
	})},
	field{name: "status", check: func(v any, status int) error {
		if s, ok := v.(string); !ok || s != strconv.Itoa(status) {
			return fmt.Errorf("status %v, want the string %q", v, strconv.Itoa(status))
		}
		return nil
	}},
	field{name: "detail", check: str},
	field{name: "scimType", optional: true, check: nonEmpty},
)

// evidenceItem is the Evidence service's {"message":"..."}, which never
// carries the status. Only a 503 may add code, the documented
// REVOCATION_NOT_PROPAGATED; a code on any other status is a fault.
func evidenceItem(item map[string]any, status int) error {
	fields := []field{{name: "message", check: nonEmpty}}
	if status == 503 {
		fields = append(fields, field{name: "code", optional: true, check: nonEmpty})
	}
	return object(fields...)(item, status)
}

// problemShape is RFC 7807 problem JSON as the APM and Swift profiles
// render it.
var problemShape = object(
	field{name: "title", check: str},
	field{name: "status", check: statusNumber},
	field{name: "detail", check: str},
	field{name: "extensions", optional: true, check: func(v any, status int) error {
		ext, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("extensions %T, want an object", v)
		}
		return object(field{name: "errors", check: anything})(ext, status)
	}},
)

// statusItem is Artifactory's {"status":<status>,"message":"..."}, whose
// message is never empty: jf and the Terraform provider print it as the
// whole explanation.
var statusItem = object(
	field{name: "status", check: statusNumber},
	field{name: "message", check: nonEmpty},
)

// codeItem is the {"code":"...","message":"..."} item of Access and OCI;
// OCI adds detail when the error carries one.
func codeItem(detail bool) func(map[string]any, int) error {
	fields := []field{{name: "code", check: nonEmpty}, {name: "message", check: str}}
	if detail {
		fields = append(fields, field{name: "detail", optional: true, check: anything})
	}
	return object(fields...)
}

// object checks that a document has exactly fields: every one that is not
// optional, each meeting its rule, and no key the profile never renders.
func object(fields ...field) func(map[string]any, int) error {
	return func(doc map[string]any, status int) error {
		for _, f := range fields {
			v, ok := doc[f.name]
			if !ok {
				if f.optional {
					continue
				}
				return fmt.Errorf("no %q", f.name)
			}
			if err := f.check(v, status); err != nil {
				return fmt.Errorf("%s: %w", f.name, err)
			}
		}
		for k := range doc {
			if !slices.ContainsFunc(fields, func(f field) bool { return f.name == k }) {
				return fmt.Errorf("key %q is not in the profile's envelope", k)
			}
		}
		return nil
	}
}

// list checks a non-empty array whose every element meets each.
func list(each func(any, int) error) func(any, int) error {
	return func(v any, status int) error {
		elems, ok := v.([]any)
		if !ok || len(elems) == 0 {
			return fmt.Errorf("%T, want a non-empty array", v)
		}
		for i, e := range elems {
			if err := each(e, status); err != nil {
				return fmt.Errorf("[%d]: %w", i, err)
			}
		}
		return nil
	}
}

// items is list over objects of one shape.
func items(shape func(map[string]any, int) error) func(any, int) error {
	return list(func(v any, status int) error {
		item, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%T, want an object", v)
		}
		return shape(item, status)
	})
}

func str(v any, _ int) error {
	if _, ok := v.(string); !ok {
		return fmt.Errorf("%T, want a string", v)
	}
	return nil
}

func nonEmpty(v any, _ int) error {
	if s, ok := v.(string); !ok || strings.TrimSpace(s) == "" {
		return fmt.Errorf("%v, want a non-empty string", v)
	}
	return nil
}

func statusNumber(v any, status int) error {
	if n, ok := v.(json.Number); !ok || n.String() != strconv.Itoa(status) {
		return fmt.Errorf("%v, want %d", v, status)
	}
	return nil
}

func anything(any, int) error { return nil }

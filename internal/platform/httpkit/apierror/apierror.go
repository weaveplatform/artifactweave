package apierror

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

// Profile selects the error envelope, content type, and default authentication
// challenge. The zero value is ProfileArtifactory, the default under /artifactory.
type Profile int

const (
	// ProfileArtifactory is {"errors":[{"status":404,"message":"..."}]}.
	ProfileArtifactory Profile = iota
	// ProfileAccess is {"errors":[{"code":"NOT_FOUND","message":"..."}]}, used by
	// /access and the Projects API, with detail when Detail is a string.
	ProfileAccess
	// ProfileOCI is {"errors":[{"code":"BLOB_UNKNOWN","message":"...","detail":...}]}.
	ProfileOCI
	// ProfileXray is {"error":"..."}; served only by the 501 stubs.
	ProfileXray
	// ProfileNPM is {"error":"..."}; npm prints the field verbatim.
	ProfileNPM
	// ProfileTerraformRegistry is {"errors":["..."]}.
	ProfileTerraformRegistry
	// ProfileTerraformBackend is the JSON:API error document read by go-tfe.
	ProfileTerraformBackend
	// ProfileJFrogDistribution is {"status_code":404,"message":"...","errors":[{"status":404,"message":"..."}]},
	// the shape JFrog Distribution documents; detail is added when set.
	ProfileJFrogDistribution
	// ProfileArtifactoryLegacy is the Artifactory envelope plus top-level error and
	// message, documented for cold storage retention:
	// {"errors":[{"status":400,"message":"..."}],"error":"Bad Request","message":"..."}.
	ProfileArtifactoryLegacy
	// ProfileImportExport is the Artifactory envelope plus a top-level error that
	// carries the message, documented for import and export:
	// {"errors":[{"status":400,"message":"..."}],"error":"..."}.
	ProfileImportExport
	// ProfilePlatformFederation is {"code":"NOT_FOUND","message":"..."}, a
	// symbolic code, with details when Detail is a map of strings, used by the
	// platform federation service (/pfed).
	ProfilePlatformFederation
	// ProfileGrid is {"code":"NOT_FOUND","message":"..."}, a symbolic code, with
	// details when set, used by the topology service (/grid) and by the peer
	// API (/artifactweave/peer/v1, decision 0021).
	ProfileGrid
	// ProfileText is a plain-text body, used by the Go proxy: the go command shows
	// an error's body only when it is plain text (decision 0035).
	ProfileText
	// ProfileAPM is RFC 7807 problem JSON for the native Agent Package Manager.
	ProfileAPM
	// ProfileSwiftRegistry is RFC 7807 problem JSON for SwiftPM's registry API.
	ProfileSwiftRegistry
	// ProfilePub is the hosted Dart pub v2 error document.
	ProfilePub
	// ProfileSCIM is the RFC 7644 section 3.12 error body,
	// {"schemas":["urn:ietf:params:scim:api:messages:2.0:Error"],"status":"404","detail":"..."},
	// as application/scim+json, with scimType when the error has one.
	ProfileSCIM
	// ProfileEvidence is {"errors":[{"message":"..."}]}, the Evidence
	// service's envelope (/evidence), which carries no status (research 46,
	// "REST reads"). A 503 whose error names a code of its own adds it as
	// code: the documented REVOCATION_NOT_PROPAGATED, which a client reads
	// to know the revocation can be retried. The documented details member
	// is never sent.
	ProfileEvidence
	// ProfileOneModel is {"code":"Bad Request","message":"..."}, the
	// OneModel service's envelope (/onemodel): code is the text of the
	// status, where ProfileGrid's is a symbol. It is the last profile:
	// tests iterate to it by name, and one added in the middle would
	// renumber the profiles other packages name.
	ProfileOneModel
)

// Error carries everything needed to render with any profile. Code is the
// symbolic code of the Access, OCI, Grid, platform federation and Pub
// envelopes; the others ignore it.
type Error struct {
	Status  int
	Code    string
	Message string
	Detail  any
	// Title replaces the status's text as the title of a problem document
	// (ProfileAPM and ProfileSwiftRegistry); the other profiles ignore it.
	Title string
	// NoChallenge withholds the challenge, whatever the status. It
	// distinguishes an upstream refusal from a request to authenticate
	// against this server: never turn upstream credentials into a local
	// challenge. It also marks the answers 7.x's entry point gives its own
	// UI, which carry none (sendErrorResponse, 7.161.26).
	NoChallenge bool
	// Challenge gives a status other than 401 the profile's challenge too:
	// 7.x's ArtifactoryBasicAuthenticationEntryPoint adds its Basic
	// challenge to every answer it gives, so the credentials it refuses
	// with 403 rather than 401, a refused API key's and a NuGet client's, a
	// locked account's, an expired password's and a suspended login's,
	// still carry one (sendErrorResponse, 7.161.26).
	Challenge         bool
	RetryAfterSeconds int
	// Allow, when set, is the Allow header of the answer: the methods the
	// resource takes, which a 405 names. 7.x's
	// UploadServiceImpl.sendInvalidTargetRepositoryError sends "GET" with
	// its 405 for a deploy to a virtual repository that has no local
	// deployment repository (7.161.26, 337-352).
	Allow string
	// ByProfile, when it names the route's profile, is the answer Write
	// gives there in place of this one. A kernel sentinel keeps one identity
	// for errors.Is and for code that reads its fields, while the surface
	// whose 7.x answer is known gives that answer and the others keep the
	// local one: a hard project storage quota is 7.x's 413 in Artifactory's
	// envelope and the earlier 403 elsewhere (decision 0013, #1881). Only
	// one level is followed; an override's own ByProfile is ignored.
	ByProfile map[Profile]*Error
	// More are further entries of the answer's errors list, after this
	// one, each with its own status and message: 7.x answers a release
	// bundle whose sources fail in several ways with one entry for each
	// (research 47, "Create"). The answer's status stays this error's.
	// Only the Artifactory envelope lists them; every other profile
	// answers this error alone.
	More []*Error
}

// Hideable is a refusal with the answer that hides it: 7.x answers a
// download it refuses with 401 or 403 as 404 "Resource not found" while the
// security configuration's hideUnauthorizedResources is on
// (DownloadServiceImpl.respondResourceNotFound and
// shouldHideUnauthorisedResponse, 7.161.26). It unwraps to Refusal, so
// errors.Is and errors.As, Write among them, see the refusal alone: only
// httpkit.Hidden, which reads the setting for the request, gives Hidden.
type Hideable struct {
	Refusal error
	Hidden  *Error
}

// Hide returns refusal with hidden as the answer that hides it.
func Hide(refusal error, hidden *Error) error { return &Hideable{Refusal: refusal, Hidden: hidden} }

func (h *Hideable) Error() string { return h.Refusal.Error() }

// Unwrap returns the refusal.
func (h *Hideable) Unwrap() error { return h.Refusal }

// Error returns Message alone, without Status or Code, so an Error that is
// wrapped or logged reads as the text its envelope gives the client; Write
// reads the other fields from the struct.
func (e *Error) Error() string { return e.Message }

// New builds an Error for a status with a message.
func New(status int, message string) *Error {
	return &Error{Status: status, Code: defaultCode(status), Message: message}
}

// ErrNotImplemented is returned by generated UnimplementedStrict stubs for
// operations the spec declares but no service implements yet. The strict
// response error handler renders it as 501 with the selected profile, so a
// scaffolded operation is visibly absent rather than a 500.
var ErrNotImplemented = &Error{
	Status:  http.StatusNotImplemented,
	Code:    "NOT_IMPLEMENTED",
	Message: "not implemented by artifactweave yet",
}

// NotSupported is the 501 answer for stubbed JFrog products. The message names
// artifactweave so operators reading a Terraform or jf error know the product
// is absent rather than broken.
func NotSupported(product string) *Error {
	return &Error{
		Status:  http.StatusNotImplemented,
		Code:    "UNSUPPORTED",
		Message: product + " is not supported by artifactweave",
	}
}

// BasicChallenge is the WWW-Authenticate value of a 401: Artifactory's realm.
const BasicChallenge = `Basic realm="Artifactory Realm"`

// Write renders err with the given profile. Errors that are not *Error become a
// 500 with a generic message so internal details never reach a client.
func Write(w http.ResponseWriter, s Profile, err error) {
	var e *Error
	if !errors.As(err, &e) {
		e = New(http.StatusInternalServerError, "internal error")
	}
	if answer := e.ByProfile[s]; answer != nil {
		e = answer
	}
	// Clients send credentials only after a challenge. A handler that needs
	// another scheme (the Docker token flow's Bearer) sets its own first.
	if e.RetryAfterSeconds > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(e.RetryAfterSeconds))
	}
	if e.Allow != "" {
		w.Header().Set("Allow", e.Allow)
	}
	if challenged(s, e) && w.Header().Get("WWW-Authenticate") == "" {
		challenge := BasicChallenge
		if s == ProfilePub {
			challenge = pubChallenge(e.Message)
		}
		w.Header().Set("WWW-Authenticate", challenge)
	}
	if s == ProfileText {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(e.Status)
		_, _ = w.Write([]byte(e.Message + "\n"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if s == ProfileTerraformBackend {
		w.Header().Set("Content-Type", "application/vnd.api+json")
	}
	if s == ProfileAPM || s == ProfileSwiftRegistry {
		w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	}
	if s == ProfileSwiftRegistry {
		// The registry specification (3.5) requires Content-Version on every
		// answer, and its error examples carry it. SwiftPM reads an error's
		// detail only after its validateAPIVersion accepts this header;
		// without it SwiftPM prints its own text for the status instead
		// (#1278). 1 is the version the Swift handlers give their successful
		// answers, the only one SwiftPM speaks.
		w.Header().Set("Content-Version", "1")
	}
	if s == ProfilePub {
		w.Header().Set("Content-Type", "application/vnd.pub.v2+json")
	}
	if s == ProfileSCIM {
		w.Header().Set("Content-Type", "application/scim+json")
	}
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(envelope(s, e))
}

// challenged reports whether e's answer under s carries a challenge: a
// 401, an error that asks for one (Challenge), and under ProfilePub a 403
// too, unless the error is an upstream's (NoChallenge). The hosted pub
// repository specification v2 requires one on both: a server "must
// respond" to a missing or invalid token with 401 and to a token without
// permission with 403, each with WWW-Authenticate: Bearer realm="pub",
// message="<message>" (doc/repository-spec-v2.md in dart-lang/pub).
func challenged(s Profile, e *Error) bool {
	if e.NoChallenge {
		return false
	}
	return e.Status == http.StatusUnauthorized || e.Challenge ||
		s == ProfilePub && e.Status == http.StatusForbidden
}

// pubChallenge is the challenge the pub specification requires, carrying
// message: dart pub prints only a message it finds in a Bearer challenge
// whose realm is pub (_throwAuthException in lib/src/authentication/
// client.dart), after its own text. The message is an RFC 9110
// quoted-string, which holds printable ASCII alone: a quote or a backslash
// is escaped, a control character such as the newline in a locked
// account's message becomes a space, and any other character a question
// mark, so the header stays one valid line that the client parses.
func pubChallenge(message string) string {
	var b strings.Builder
	b.WriteString(`Bearer realm="pub", message="`)
	for _, r := range message {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < ' ' || r == 0x7f:
			b.WriteByte(' ')
		case r > '~':
			b.WriteByte('?')
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func envelope(s Profile, e *Error) any {
	switch s {
	case ProfileAccess:
		item := map[string]any{"code": e.Code, "message": e.Message}
		if detail, ok := e.Detail.(string); ok {
			item["detail"] = detail
		}
		return map[string]any{"errors": []map[string]any{item}}
	case ProfileOCI:
		item := map[string]any{"code": ociCode(e), "message": e.Message}
		if e.Detail != nil {
			item["detail"] = e.Detail
		}
		return map[string]any{"errors": []map[string]any{item}}
	case ProfileXray, ProfileNPM:
		return map[string]any{"error": e.Message}
	case ProfileTerraformRegistry:
		return map[string]any{"errors": []string{e.Message}}
	case ProfileTerraformBackend:
		return map[string]any{
			"errors": []map[string]string{
				{
					"status": strconv.Itoa(e.Status),
					"title":  http.StatusText(e.Status),
					"detail": e.Message,
				},
			},
		}
	case ProfileJFrogDistribution:
		body := map[string]any{
			"status_code": e.Status,
			"message":     e.Message,
			"errors":      []map[string]any{{"status": e.Status, "message": e.Message}},
		}
		if e.Detail != nil {
			body["detail"] = e.Detail
		}
		return body
	case ProfileArtifactoryLegacy:
		return map[string]any{
			"errors":  []map[string]any{{"status": e.Status, "message": e.Message}},
			"error":   http.StatusText(e.Status),
			"message": e.Message,
		}
	case ProfileImportExport:
		return map[string]any{
			"errors": []map[string]any{{"status": e.Status, "message": e.Message}},
			"error":  e.Message,
		}
	case ProfilePlatformFederation:
		body := map[string]any{"code": e.Code, "message": e.Message}
		if e.Code == "" {
			body["code"] = defaultCode(e.Status)
		}
		// /pfed documents details as an object of strings; any other shape
		// would break that contract, so it is left out rather than sent.
		if details, ok := e.Detail.(map[string]string); ok && len(details) > 0 {
			body["details"] = details
		}
		return body
	case ProfileGrid:
		body := map[string]any{"code": e.Code, "message": e.Message}
		if e.Detail != nil {
			body["details"] = e.Detail
		}
		return body
	case ProfileAPM, ProfileSwiftRegistry:
		body := map[string]any{
			"title": http.StatusText(e.Status), "status": e.Status, "detail": e.Message,
		}
		if e.Title != "" {
			body["title"] = e.Title
		}
		if e.Detail != nil {
			body["extensions"] = map[string]any{"errors": e.Detail}
		}
		return body
	case ProfileSCIM:
		return scimEnvelope(e)
	case ProfileEvidence:
		item := map[string]any{"message": e.Message}
		// Only a code the handler chose: the status's own name
		// (SERVICE_UNAVAILABLE, which New gives the request limiter's 503)
		// is this project's symbol, not one the Evidence service sends.
		if e.Status == http.StatusServiceUnavailable && e.Code != "" && e.Code != defaultCode(e.Status) {
			item["code"] = e.Code
		}
		return map[string]any{"errors": []map[string]any{item}}
	case ProfileOneModel:
		return map[string]any{"code": http.StatusText(e.Status), "message": e.Message}
	case ProfilePub:
		return map[string]any{"error": map[string]any{
			"code": e.Code, "message": e.Message,
		}}
	default:
		items := make([]map[string]any, 0, 1+len(e.More))
		items = append(items, map[string]any{"status": e.Status, "message": e.Message})
		for _, more := range e.More {
			items = append(items, map[string]any{"status": more.Status, "message": more.Message})
		}
		return map[string]any{"errors": items}
	}
}

// ociStatusCodes are the distribution specification's codes for a status
// that has a single one (decision 0031). Docker's client reads a code the
// specification does not name as unknown, and the Docker daemon retries a
// layer that failed with unknown, where it gives up at once on UNAUTHORIZED,
// DENIED or TOOMANYREQUESTS (retryOnError in moby).
var ociStatusCodes = map[int]string{
	http.StatusUnauthorized:    "UNAUTHORIZED",
	http.StatusForbidden:       "DENIED",
	http.StatusTooManyRequests: "TOOMANYREQUESTS",
}

// ociCode is e's code in the OCI envelope. An error built with New, such as
// the request limiter's 429 or the authentication middleware's 403, carries
// its status's JAX-RS name, which no registry client knows, so the
// specification's code for the status replaces it. A code a registry
// handler chose is kept. e is never changed: kernel's errors are shared by
// every surface, and a code written into one would reach them all.
func ociCode(e *Error) string {
	if e.Code != "" && e.Code != defaultCode(e.Status) {
		return e.Code
	}
	if code, ok := ociStatusCodes[e.Status]; ok {
		return code
	}
	return e.Code
}

// defaultCode is the code New gives a status: the name of the status's
// constant in JAX-RS's Response.Status, which is Go's status text in upper
// case with underscores for spaces. 7.x Access names its codes so: its 401
// pairs UNAUTHORIZED with JAX-RS's default message "HTTP 401 Unauthorized"
// (RTFACT-23421, on 7.5.7), and the Projects and Grid specs give
// BAD_REQUEST, NOT_FOUND and CONFLICT as examples. Pub takes the same names,
// since the Dart client reads only the message. Under the OCI envelope,
// ociCode gives a 401, 403 or 429 the specification's code instead.
//
// 500 is INTERNAL_ERROR until the P19 comparison on #216 settles it:
// RTFACT-30977 shows 7.x Access sending INTERNAL_SERVER_ERROR. 501 is
// UNSUPPORTED, NotSupported's code, because a 501 built with New is something
// artifactweave does not support. A status Go has no text for, such as a 520
// that a remote relays from its upstream, gets INTERNAL_ERROR.
//
// A status JAX-RS has no constant for takes only the letters of Go's text,
// so 418 is IM_A_TEAPOT, not I'M_A_TEAPOT: every code these envelopes carry
// is upper-case letters and underscores, which is all the distribution
// specification allows a code to contain.
func defaultCode(status int) string {
	switch status {
	case http.StatusInternalServerError:
		return "INTERNAL_ERROR"
	case http.StatusNotImplemented:
		return "UNSUPPORTED"
	}
	text := http.StatusText(status)
	if text == "" {
		return "INTERNAL_ERROR"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == ' ':
			return '_'
		case r >= 'A' && r <= 'Z':
			return r
		default:
			return -1
		}
	}, strings.ToUpper(text))
}

// scimErrorSchema is the URN of RFC 7644's error message.
const scimErrorSchema = "urn:ietf:params:scim:api:messages:2.0:Error"

// scimTypes are the detail error keywords of RFC 7644 section 3.12 that the
// SCIM operations answer (research 45 SR-04).
// Only these are written as scimType: every other Code is this project's own
// symbol for a status (NOT_FOUND), which a SCIM client would not know.
var scimTypes = map[string]bool{
	"invalidFilter": true, "tooMany": true, "uniqueness": true, "mutability": true,
	"invalidSyntax": true, "invalidPath": true, "noTarget": true, "invalidValue": true,
}

// scimEnvelope is the SCIM error body. status is a string, as RFC 7644
// section 3.12 defines it and as the provisioning clients' examples show it.
func scimEnvelope(e *Error) any {
	body := map[string]any{
		"schemas": []string{scimErrorSchema},
		"status":  strconv.Itoa(e.Status),
		"detail":  e.Message,
	}
	if scimTypes[e.Code] {
		body["scimType"] = e.Code
	}
	return body
}

package delivery

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"text/template"

	"go.yaml.in/yaml/v3"
	"golang.org/x/net/http/httpguts"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
)

// AuthHeader carries a predefined handler's secret, raw when
// use_secret_for_signing is false and as the lowercase hex HMAC-SHA256 of
// the body when it is true [D]; that the signed mode uses the same header
// is [I] (research S1, owner ruling 2026-12-17).
const AuthHeader = "X-JFrog-Event-Auth"

// The Event service's documented content limits (system.yaml,
// event.webhooks and event.customWebhooks sizeLimits) [D].
const (
	MaxHeaders      = 50
	MaxHeaderBytes  = 5120
	MaxSecrets      = 50
	MaxSecretBytes  = 5120
	MaxPayloadBytes = 51200
)

// ErrContent is a request the subscription's templates or limits cannot
// produce. It is final: sending the same configuration again fails again.
var ErrContent = errors.New("webhook content refused")

// Origin is what identifies this instance in every payload.
type Origin struct {
	// JPDOrigin is the configured platform URL (jpd_origin).
	JPDOrigin string
	// InstanceID is the instance's jfrt@<id>; source is jfrog/<InstanceID>,
	// as the troubleshooting example shows [D].
	InstanceID string
}

// Source is the payload's source field.
func (o Origin) Source() string { return "jfrog/" + o.InstanceID }

// issuer is the access token issuer, jfac@<id>, that a token subject
// starts with.
func (o Origin) issuer() string { return "jfac@" + strings.TrimPrefix(o.InstanceID, "jfrt@") }

// UserContext is the payload's userContext [D].
type UserContext struct {
	ID      string `json:"id"`
	IsToken bool   `json:"isToken"` //nolint:tagliatelle // the documented userContext name
	Realm   string `json:"realm"`
}

// userContext follows the documented rule: the user name, or the token
// subject when a token was used [D]. Without a user it is _system_ or
// anonymous with an empty realm, as Workers events name them [S]
// (UnifiedEventContextProvider.getUserContext, SecurityServiceImpl
// .currentUsername) [I]. A named user without a recorded realm is
// internal [I].
func (o Origin) userContext(f Facts) UserContext {
	a := f.Actor
	switch {
	case a.System || a.Name == "" && !a.Anonymous:
		return UserContext{ID: "_system_"}
	case a.Anonymous:
		return UserContext{ID: kernel.AnonymousUser}
	case a.ViaToken:
		return UserContext{ID: o.issuer() + "/users/" + a.Name, IsToken: true, Realm: realmOr(a.Realm)}
	default:
		return UserContext{ID: a.Name, Realm: realmOr(a.Realm)}
	}
}

func realmOr(realm string) string {
	if realm == "" {
		return "internal"
	}
	return realm
}

// envelope is a predefined handler's body, in the documented field order
// [D].
type envelope struct {
	Domain          string          `json:"domain"`
	EventType       string          `json:"event_type"`
	Data            json.RawMessage `json:"data"`
	SubscriptionKey string          `json:"subscription_key"`
	JPDOrigin       string          `json:"jpd_origin"`
	Source          string          `json:"source"`
	UserContext     UserContext     `json:"userContext"` //nolint:tagliatelle // the documented root name
}

// Body is the predefined JSON payload of f for subscription key.
func (o Origin) Body(key string, f Facts) []byte {
	raw, _ := json.Marshal(envelope{
		Domain: string(f.Domain), EventType: f.EventType, Data: f.Data, SubscriptionKey: key,
		JPDOrigin: o.JPDOrigin, Source: o.Source(), UserContext: o.userContext(f),
	})
	return raw
}

// Sign is the lowercase hex HMAC-SHA256 of body under secret, which
// `echo -n '<payload>' | openssl sha256 -hmac "<secret>"` prints [D].
func Sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// Request is one rendered delivery, before transport.
type Request struct {
	Method string
	URL    string
	Header http.Header
	Body   []byte
	// Proxy is the handler's named proxy, empty for a direct connection.
	Proxy string
	// secrets are the values Mask hides from the troubleshooting record.
	secrets []string
}

// Build renders the request subscription w's single handler sends for f.
func (o Origin) Build(w model.WebhookSubscription, f Facts) (Request, error) {
	if len(w.Handlers) != 1 {
		return Request{}, fmt.Errorf("%w: a subscription has exactly one handler", ErrContent)
	}
	h := w.Handlers[0]
	body := o.Body(w.Key, f)
	switch h.Type {
	case model.HandlerWebhook:
		return o.predefined(h, body)
	case model.HandlerCustomWebhook:
		return o.custom(w.Key, h, f, body)
	default:
		return Request{}, fmt.Errorf("%w: unknown handler type", ErrContent)
	}
}

func (o Origin) predefined(h model.WebhookHandler, body []byte) (Request, error) {
	req := Request{Method: http.MethodPost, URL: h.URL, Header: http.Header{}, Body: body, Proxy: h.Proxy}
	req.Header.Set("Content-Type", "application/json")
	if err := addHeaders(req.Header, h.Headers, nil); err != nil {
		return Request{}, err
	}
	if h.Secret != "" {
		value := h.Secret
		if h.UseSecretForSigning {
			value = Sign(h.Secret, body)
		}
		// Set by its documented spelling, which Header.Set would
		// canonicalise to X-Jfrog-Event-Auth on the wire and in the record.
		req.Header[AuthHeader] = []string{value}
		req.secrets = []string{h.Secret, value}
	}
	return req, checkURL(req.URL)
}

// custom renders a custom handler's URL, headers and payload. It sends no
// authentication header: its secrets reach the request only through its
// templates [D]. An empty payload sends the predefined JSON body [I], and
// a request without a Content-Type header has none [I].
func (o Origin) custom(key string, h model.WebhookHandler, f Facts, body []byte) (Request, error) {
	if len(h.Secrets) > MaxSecrets {
		return Request{}, fmt.Errorf("%w: more than %d secrets", ErrContent, MaxSecrets)
	}
	secrets, size := map[string]any{}, 0
	var values []string
	for _, s := range h.Secrets {
		size += len(s.Name) + len(s.Value)
		secrets[s.Name] = s.Value
		values = append(values, s.Value)
	}
	if size > MaxSecretBytes {
		return Request{}, fmt.Errorf("%w: secrets exceed %d bytes", ErrContent, MaxSecretBytes)
	}
	root, err := templateRoot(body, secrets)
	if err != nil {
		return Request{}, err
	}
	method := h.Method
	if method == "" {
		method = http.MethodPost
	}
	req := Request{Method: method, Header: http.Header{}, Proxy: h.Proxy, secrets: values}
	if req.URL, err = Render(h.URL, root); err != nil {
		return Request{}, err
	}
	if err := addHeaders(req.Header, h.Headers, root); err != nil {
		return Request{}, err
	}
	payload := string(body)
	if h.Payload != "" {
		if payload, err = Render(h.Payload, root); err != nil {
			return Request{}, err
		}
	}
	if len(payload) > MaxPayloadBytes {
		return Request{}, fmt.Errorf("%w: payload exceeds %d bytes", ErrContent, MaxPayloadBytes)
	}
	req.Body = []byte(payload)
	return req, checkURL(req.URL)
}

// templateRoot is the template's root object: the payload's own top-level
// fields and secrets (owner decision S2). Numbers stay as written, so a
// size renders as an integer.
func templateRoot(body []byte, secrets map[string]any) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	root := map[string]any{}
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("%w: event payload: %w", ErrContent, err)
	}
	root["secrets"] = secrets
	return root, nil
}

// funcs are the documented template functions, json and yaml [D].
var funcs = template.FuncMap{
	"json": func(v any) (string, error) {
		raw, err := json.Marshal(v)
		return string(raw), err
	},
	"yaml": func(v any) (string, error) {
		raw, err := yaml.Marshal(plain(v))
		return string(raw), err
	},
}

// Funcs returns the template functions, for administration's parse check.
func Funcs() template.FuncMap { return funcs }

// plain turns json.Number values back into numbers, which YAML writes
// without quotes.
func plain(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		f, _ := t.Float64()
		return f
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = plain(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = plain(x)
		}
		return out
	default:
		return v
	}
}

// Render executes one template over root. A missing key renders Go's
// "<no value>" (owner decision S2) [J] (RTFACT-29750). Errors never quote
// the template, which can hold a secret.
func Render(source string, root map[string]any) (string, error) {
	t, err := template.New("webhook").Funcs(funcs).Parse(source)
	if err != nil {
		return "", fmt.Errorf("%w: template syntax is invalid", ErrContent)
	}
	var out strings.Builder
	if err := t.Execute(&out, root); err != nil {
		return "", fmt.Errorf("%w: template could not be rendered", ErrContent)
	}
	return out.String(), nil
}

// addHeaders adds each configured header, its value rendered when root is
// set, within the documented count and size limits.
func addHeaders(dst http.Header, headers []model.Header, root map[string]any) error {
	if len(headers) > MaxHeaders {
		return fmt.Errorf("%w: more than %d headers", ErrContent, MaxHeaders)
	}
	size := 0
	for _, h := range headers {
		value := h.Value
		if root != nil {
			var err error
			if value, err = Render(h.Value, root); err != nil {
				return err
			}
		}
		size += len(h.Name) + len(value)
		if !httpguts.ValidHeaderFieldName(h.Name) || !httpguts.ValidHeaderFieldValue(value) {
			return fmt.Errorf("%w: a header is not valid", ErrContent)
		}
		dst.Set(h.Name, value)
	}
	if size > MaxHeaderBytes {
		return fmt.Errorf("%w: headers exceed %d bytes", ErrContent, MaxHeaderBytes)
	}
	return nil
}

func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Opaque != "" {
		return fmt.Errorf("%w: the URL is not absolute HTTP or HTTPS", ErrContent)
	}
	return nil
}

// masked replaces a secret in a troubleshooting record [I]: the record's
// format is documented, its masking is not.
const masked = "*****"

// Mask hides every secret value the request carries in s.
func (r Request) Mask(s string) string {
	for _, secret := range r.secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, masked)
		}
	}
	return s
}

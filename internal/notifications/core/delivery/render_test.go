package delivery_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery/deliverytest"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

func artifactFacts(t *testing.T) delivery.Facts {
	t.Helper()
	e := producerEvents(t)["artifact"]
	f, _, err := delivery.FactsOf(e.topic, e.payload, at)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func sub(h model.WebhookHandler) model.WebhookSubscription {
	return model.WebhookSubscription{
		Key: "sub", Enabled: true, Domain: model.DomainArtifact, EventTypes: []string{"deployed"},
		Criteria: model.WebhookCriteria{AnyLocal: true}, Handlers: []model.WebhookHandler{h},
	}
}

func TestUnitDeliveryPredefinedAuthHeader(t *testing.T) {
	f := artifactFacts(t)
	for _, signed := range []bool{false, true} {
		req, err := origin.Build(sub(model.WebhookHandler{
			Type: model.HandlerWebhook, URL: "https://hooks.example/in", Secret: "s3cret", UseSecretForSigning: signed,
			Headers: []model.Header{{Name: "X-Team", Value: "ci"}},
		}), f)
		if err != nil {
			t.Fatal(err)
		}
		if req.Method != "POST" || req.Header.Get("Content-Type") != "application/json" || req.Header.Get("X-Team") != "ci" {
			t.Errorf("request %s %v", req.Method, req.Header)
		}
		got := strings.Join(req.Header[delivery.AuthHeader], "")
		if err := deliverytest.Verify("s3cret", req.Body, got, signed); err != nil {
			t.Errorf("signed=%v: %v (header %q)", signed, err, got)
		}
		if signed && (got == "s3cret" || len(got) != 64 || strings.ToLower(got) != got) {
			t.Errorf("signature %q is not lowercase hex", got)
		}
		if masked := req.Mask(got + " " + string(req.Body)); strings.Contains(masked, "s3cret") || strings.Contains(masked, got) {
			t.Errorf("mask left a secret: %s", masked)
		}
	}
	req, _ := origin.Build(sub(model.WebhookHandler{Type: model.HandlerWebhook, URL: "https://hooks.example/in"}), f)
	if _, ok := req.Header[delivery.AuthHeader]; ok {
		t.Error("a handler without a secret sent the auth header")
	}
	if err := deliverytest.Verify("x", []byte("{}"), "y", true); err == nil {
		t.Error("a wrong signature verified")
	}
}

func TestUnitDeliveryEnvelope(t *testing.T) {
	f := artifactFacts(t)
	var got map[string]any
	if err := json.Unmarshal(origin.Body("sub", f), &got); err != nil {
		t.Fatal(err)
	}
	if got["subscription_key"] != "sub" || got["jpd_origin"] != "https://aw.example" || got["source"] != "jfrog/jfrt@0001" {
		t.Errorf("envelope %v", got)
	}
	for name, c := range map[string]struct {
		actor outbox.Actor
		want  string
	}{
		"user":      {outbox.Actor{Name: "alice"}, `{"id":"alice","isToken":false,"realm":"internal"}`},
		"ldap":      {outbox.Actor{Name: "carol", Realm: "ldap"}, `{"id":"carol","isToken":false,"realm":"ldap"}`},
		"token":     {outbox.Actor{Name: "alice", ViaToken: true, Realm: "internal"}, `{"id":"jfac@0001/users/alice","isToken":true,"realm":"internal"}`},
		"anonymous": {outbox.Actor{Name: "anonymous", Anonymous: true}, `{"id":"anonymous","isToken":false,"realm":""}`},
		"system":    {outbox.Actor{System: true}, `{"id":"_system_","isToken":false,"realm":""}`},
	} {
		f.Actor = c.actor
		var e struct {
			UserContext json.RawMessage `json:"userContext"`
		}
		_ = json.Unmarshal(origin.Body("sub", f), &e)
		if string(e.UserContext) != c.want {
			t.Errorf("%s: %s, want %s", name, e.UserContext, c.want)
		}
	}
}

func custom(payload string, headers ...model.Header) model.WebhookHandler {
	return model.WebhookHandler{
		Type: model.HandlerCustomWebhook, URL: "https://hooks.example/{{.data.repo_key}}?t={{.secrets.token}}",
		Method: "PUT", Payload: payload, Headers: headers, Secrets: []model.NamedSecret{{Name: "token", Value: "tok"}},
	}
}

func TestUnitDeliveryCustomTemplates(t *testing.T) {
	f := artifactFacts(t)
	req, err := origin.Build(sub(custom(
		`{"ref":"main","artifact":"{{.data.repo_key}}/{{.data.path}}","size":{{.data.size}},"data":{{ json .data }},"user":"{{.userContext.id}}","missing":"{{.data.nope}}"}`,
		model.Header{Name: "Authorization", Value: "Bearer {{.secrets.token}}"},
	)), f)
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != "PUT" || req.URL != "https://hooks.example/libs-local?t=tok" || req.Header.Get("Authorization") != "Bearer tok" {
		t.Errorf("request %s %s %v", req.Method, req.URL, req.Header)
	}
	if _, ok := req.Header[delivery.AuthHeader]; ok {
		t.Error("a custom handler sent the predefined auth header")
	}
	want := `{"ref":"main","artifact":"libs-local/org/app.jar","size":3,"data":{"name":"app.jar","path":"org/app.jar","repo_key":"libs-local","sha256":"e3b0","size":3},"user":"alice","missing":"<no value>"}`
	if string(req.Body) != want {
		t.Errorf("payload\n got %s\nwant %s", req.Body, want)
	}
	if masked := req.Mask(req.URL); masked != "https://hooks.example/libs-local?t=*****" {
		t.Errorf("masked URL %s", masked)
	}

	yamlReq, err := origin.Build(sub(custom("{{ yaml .data }}")), f)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(yamlReq.Body); !strings.Contains(got, "repo_key: libs-local\n") || !strings.Contains(got, "size: 3\n") {
		t.Errorf("yaml payload %q", got)
	}

	empty, err := origin.Build(sub(custom("")), f)
	if err != nil || string(empty.Body) != string(origin.Body("sub", f)) {
		t.Errorf("an empty payload sent %s, %v", empty.Body, err)
	}
}

func TestUnitDeliveryContentRefusals(t *testing.T) {
	f := artifactFacts(t)
	many := make([]model.Header, delivery.MaxHeaders+1)
	for i := range many {
		many[i] = model.Header{Name: "X-H" + strings.Repeat("a", i), Value: "v"}
	}
	big := strings.Repeat("x", delivery.MaxPayloadBytes+1)
	secrets := make([]model.NamedSecret, delivery.MaxSecrets+1)
	for i := range secrets {
		secrets[i] = model.NamedSecret{Name: "s", Value: "v"}
	}
	cases := map[string]model.WebhookSubscription{
		"too many headers": sub(custom("{}", many...)),
		"headers too big":  sub(custom("{}", model.Header{Name: "X-Big", Value: strings.Repeat("v", delivery.MaxHeaderBytes)})),
		"payload too big":  sub(custom(big)),
		"bad template":     sub(custom("{{ .data")),
		"failing template": sub(custom("{{ index .data 3 }}")),
		"rendered URL":     sub(model.WebhookHandler{Type: model.HandlerCustomWebhook, URL: "{{.data.repo_key}}"}),
		"bad header":       sub(custom("{}", model.Header{Name: "X-Bad", Value: "{{.data.repo_key}}\n"})),
		"too many secrets": sub(model.WebhookHandler{Type: model.HandlerCustomWebhook, URL: "https://h.example", Secrets: secrets}),
		"secrets too big": sub(model.WebhookHandler{
			Type: model.HandlerCustomWebhook, URL: "https://h.example",
			Secrets: []model.NamedSecret{{Name: "s", Value: strings.Repeat("v", delivery.MaxSecretBytes)}},
		}),
		"no handler":     {Key: "sub"},
		"unknown type":   sub(model.WebhookHandler{Type: "other", URL: "https://h.example"}),
		"predefined URL": sub(model.WebhookHandler{Type: model.HandlerWebhook, URL: "ftp://h.example"}),
	}
	for name, w := range cases {
		if _, err := origin.Build(w, f); !errors.Is(err, delivery.ErrContent) {
			t.Errorf("%s: %v", name, err)
		} else if strings.Contains(err.Error(), "tok") {
			t.Errorf("%s: the error names a secret: %v", name, err)
		}
	}
}

func TestUnitDeliveryEventIDIsAStableULID(t *testing.T) {
	a, b := delivery.EventID(at, "k1"), delivery.EventID(at, "k1")
	c := delivery.EventID(at, "k2")
	if a != b || a == c || len(a) != 26 || strings.Trim(a, "0123456789ABCDEFGHJKMNPQRSTVWXYZ") != "" {
		t.Errorf("ids %s %s %s", a, b, c)
	}
	if later := delivery.EventID(at.Add(1e6), "k1"); later <= a {
		t.Errorf("a later event's id %s sorts before %s", later, a)
	}
	if zero := delivery.EventID(at.AddDate(-100, 0, 0), "k"); zero[:10] != "0000000000" {
		t.Errorf("a time before 1970 gave %s", zero)
	}
}

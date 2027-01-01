package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/weaveplatform/artifactweave/internal/platform/gen/operations"
	accessclient "github.com/weaveplatform/artifactweave/pkg/client/access"
	artclient "github.com/weaveplatform/artifactweave/pkg/client/artifactory"
	distributionclient "github.com/weaveplatform/artifactweave/pkg/client/distribution"
	eventclient "github.com/weaveplatform/artifactweave/pkg/client/event"
	evidenceclient "github.com/weaveplatform/artifactweave/pkg/client/evidence"
	gridclient "github.com/weaveplatform/artifactweave/pkg/client/grid"
	lifecycleclient "github.com/weaveplatform/artifactweave/pkg/client/lifecycle"
	onemodelclient "github.com/weaveplatform/artifactweave/pkg/client/onemodel"
	pfedclient "github.com/weaveplatform/artifactweave/pkg/client/pfed"
	workerclient "github.com/weaveplatform/artifactweave/pkg/client/worker"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// specOperation is one operation of a bundled spec: the document's server
// URL, the spec path and its path item, and the operation.
type specOperation struct {
	prefix, path string
	item         *openapi3.PathItem
	op           *openapi3.Operation
}

// specOperationIndex indexes every operation of the bundled specs by
// "METHOD pattern", the key operations.Table uses.
func specOperationIndex(t *testing.T) map[string]specOperation {
	t.Helper()
	ops := map[string]specOperation{}
	for _, name := range specFiles {
		doc := loadSpec(t, name)
		prefix := doc.Servers[0].URL
		for path, item := range doc.Paths.Map() {
			for method, op := range item.Operations() {
				ops[method+" "+prefix+path] = specOperation{prefix: prefix, path: path, item: item, op: op}
			}
		}
	}
	return ops
}

// clientMethod is the generated client's method name for an operation, and
// the variant that takes a raw body when the operation has one.
// oapi-codegen upper-cases the operationId's first letter; every operation
// of the bundled specs keeps the rest as it is, and the check for client
// methods no row accounts for would show an exception.
func clientMethod(operationID string, body bool) string {
	name := strings.ToUpper(operationID[:1]) + operationID[1:]
	if body {
		return name + "WithBodyWithResponse"
	}
	return name + "WithResponse"
}

// clientAnswer is what one generated client call gave back.
type clientAnswer struct {
	status      int
	contentType string
	body        []byte
	// typed lists the response's typed fields for the status, and parsed
	// whether the client filled one of them.
	typed  []string
	parsed bool
	header http.Header
}

var pathParamName = regexp.MustCompile(`\{([^{}]+)\}`)

// callGenerated calls the spec operation so through client, a generated
// *ClientWithResponses, by reflection: each path parameter from
// plausibleValue, a params struct with every required query and header
// parameter set the same way, and body with its content type when the
// operation takes one. An error names what could not be built or the
// client's own transport or decode failure.
func callGenerated(
	ctx context.Context,
	client any,
	operationID string,
	so specOperation,
	body io.Reader,
	contentType string,
) (clientAnswer, error) {
	hasBody := so.op.RequestBody != nil
	name := clientMethod(operationID, hasBody)
	m := reflect.ValueOf(client).MethodByName(name)
	if !m.IsValid() {
		return clientAnswer{}, fmt.Errorf("the client has no method %s", name)
	}
	params := append(append(openapi3.Parameters{}, so.item.Parameters...), so.op.Parameters...)
	param := func(in, name string) *openapi3.Parameter {
		for _, p := range params {
			if p.Value.In == in && p.Value.Name == name {
				return p.Value
			}
		}
		return nil
	}
	mt := m.Type()
	fixed := mt.NumIn()
	if mt.IsVariadic() {
		fixed-- // the request editors
	}
	args := []reflect.Value{reflect.ValueOf(ctx)}
	for _, match := range pathParamName.FindAllStringSubmatch(so.path, -1) {
		if len(args) >= fixed {
			return clientAnswer{}, fmt.Errorf("%s takes fewer arguments than the path's parameters", name)
		}
		p := param(openapi3.ParameterInPath, match[1])
		if p == nil {
			return clientAnswer{}, fmt.Errorf("path parameter %s is not declared", match[1])
		}
		v := reflect.New(mt.In(len(args))).Elem()
		if err := setPlausible(v, plausibleValue(p)); err != nil {
			return clientAnswer{}, fmt.Errorf("path parameter %s: %w", match[1], err)
		}
		args = append(args, v)
	}
	if len(args) < fixed {
		if in := mt.In(len(args)); in.Kind() == reflect.Pointer && in.Elem().Kind() == reflect.Struct &&
			strings.HasSuffix(in.Elem().Name(), "Params") {
			v := reflect.New(in.Elem())
			if err := fillRequired(v.Elem(), param); err != nil {
				return clientAnswer{}, err
			}
			args = append(args, v)
		}
	}
	if hasBody {
		if len(args)+2 != fixed {
			return clientAnswer{}, fmt.Errorf("%s does not end with a content type and a body", name)
		}
		args = append(args, reflect.ValueOf(contentType), reflect.ValueOf(body))
	}
	if len(args) != fixed {
		return clientAnswer{}, fmt.Errorf("%s takes %d arguments, %d were built", name, fixed, len(args))
	}
	out := m.Call(args)
	if err, _ := out[1].Interface().(error); err != nil {
		return clientAnswer{}, fmt.Errorf("the client failed: %w", err)
	}
	resp := out[0].Elem()
	httpResp, _ := resp.FieldByName("HTTPResponse").Interface().(*http.Response)
	answer := clientAnswer{
		status:      httpResp.StatusCode,
		contentType: httpResp.Header.Get("Content-Type"),
		body:        resp.FieldByName("Body").Bytes(),
		header:      httpResp.Header,
	}
	suffix := strconv.Itoa(answer.status)
	for i := range resp.NumField() {
		f := resp.Type().Field(i)
		if !strings.HasSuffix(f.Name, suffix) || strings.HasPrefix(f.Name, "Headers") ||
			f.Type.Kind() != reflect.Pointer {
			continue
		}
		answer.typed = append(answer.typed, f.Name)
		if !resp.Field(i).IsNil() {
			answer.parsed = true
		}
	}
	return answer, nil
}

// fillRequired sets each field of a generated params struct whose
// parameter is required, found by the field's form or json tag.
func fillRequired(v reflect.Value, param func(in, name string) *openapi3.Parameter) error {
	for i := range v.NumField() {
		f := v.Type().Field(i)
		tag := f.Tag.Get("form")
		if tag == "" {
			tag = f.Tag.Get("json")
		}
		name, _, _ := strings.Cut(tag, ",")
		var p *openapi3.Parameter
		for _, in := range []string{openapi3.ParameterInQuery, openapi3.ParameterInHeader, openapi3.ParameterInCookie} {
			if p = param(in, name); p != nil {
				break
			}
		}
		if p == nil {
			return fmt.Errorf("params field %s names no declared parameter", f.Name)
		}
		if !p.Required {
			continue
		}
		if err := setPlausible(v.Field(i), plausibleValue(p)); err != nil {
			return fmt.Errorf("parameter %s: %w", name, err)
		}
	}
	return nil
}

// setPlausible stores s, a value plausibleValue gave, in v by v's kind.
func setPlausible(v reflect.Value, s string) error {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		return setPlausible(v.Elem(), s)
	case reflect.String:
		v.SetString(s)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			n = 1
		}
		v.SetInt(n)
	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(s, 64)
		if err != nil {
			n = 1
		}
		v.SetFloat(n)
	case reflect.Bool:
		v.SetBool(s != "false")
	case reflect.Slice:
		elem := reflect.New(v.Type().Elem()).Elem()
		if err := setPlausible(elem, s); err != nil {
			return err
		}
		v.Set(reflect.Append(reflect.MakeSlice(v.Type(), 0, 1), elem))
	default:
		return fmt.Errorf("a %s cannot be built", v.Type())
	}
	return nil
}

// declares reports whether the spec operation declares status.
func declares(op *openapi3.Operation, status int) bool {
	if op.Responses == nil {
		return false
	}
	code := strconv.Itoa(status)
	for key := range op.Responses.Map() {
		if key == code || key == "default" || strings.EqualFold(key, code[:1]+"XX") {
			return true
		}
	}
	return false
}

// TestAccGeneratedClientsDriveEveryFlatOperation calls every operation the
// generated clients cover, each flat operation of operations.Table but the
// peer service's, through pkg/client/<service> against the assembled server
// over HTTP, as the administrator. Each answer must come from the
// operation, not the catch-all or a 405; carry a status the spec declares;
// be parsed into the client's typed field for that status, when it has
// one; and be 501 exactly when the operation is not in implemented, the
// registry TestAccUnimplementedOperationsAnswer501 reads. The peer
// operations need a paired peer's signature, so
// TestAccPeerOperationsSignedBetweenInstances sends them through
// pkg/client/peer; the two counts and flatCallExempt's together are the
// table's flat rows.
func TestAccGeneratedClientsDriveEveryFlatOperation(t *testing.T) {
	server := httptest.NewServer(statusFixture(t, false))
	t.Cleanup(server.Close)
	clients := flatClients(t, server)
	spec := specOperationIndex(t)
	called, peers := 0, 0
	accounted := map[string]map[string]bool{}
	exempted := map[string]bool{}
	for _, row := range operations.Table {
		key := row.Method + " " + row.Pattern
		if row.Handwritten {
			continue
		}
		if row.Service == "peer" {
			peers++
			continue
		}
		client, ok := clients[row.Service]
		if !ok {
			t.Errorf("%s: no generated client for service %s", key, row.Service)
			continue
		}
		so, ok := spec[key]
		if !ok {
			t.Errorf("%s: no spec operation", key)
			continue
		}
		if accounted[row.Service] == nil {
			accounted[row.Service] = map[string]bool{}
		}
		accounted[row.Service][clientMethod(row.OperationID, so.op.RequestBody != nil)] = true
		if _, ok := flatCallExempt[row.Service+" "+row.OperationID]; ok {
			exempted[row.Service+" "+row.OperationID] = true
			continue
		}
		if _, ok := isolatedOperations[row.Service+" "+row.OperationID]; ok {
			// A server of its own, so the change cannot reach the other
			// calls.
			own := httptest.NewServer(statusFixture(t, false))
			client = flatClients(t, own)[row.Service]
			t.Cleanup(own.Close)
		}
		body, contentType := plausibleBody(so.op.RequestBody)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		answer, err := callGenerated(ctx, client, row.OperationID, so, body, contentType)
		cancel()
		if err != nil {
			t.Errorf("%s (%s): %v", key, row.OperationID, err)
			continue
		}
		called++
		checkFlatAnswer(t, key, row, so, answer, !implemented[key])
		// Every later call is the administrator's: one that cost the
		// administrator its access would pass the rest on a 401 or 403.
		if status := adminProbe(t, server); status != http.StatusOK {
			t.Fatalf("after %s (%s) the administrator's probe answers %d; list it in isolatedOperations",
				key, row.OperationID, status)
		}
	}
	for service, client := range clients {
		v := reflect.ValueOf(client)
		for i := range v.NumMethod() {
			name := v.Type().Method(i).Name
			if strings.HasSuffix(name, "WithResponse") && !accounted[service][name] &&
				!typedBodyVariant(name, accounted[service]) {
				t.Errorf("%s client: %s is no flat operation of operations.Table", service, name)
			}
		}
	}
	for op := range flatCallExempt {
		if !exempted[op] {
			t.Errorf("flatCallExempt names %s, which is no flat operation of operations.Table", op)
		}
	}
	if sent := len(peerSignedCalls(t)); peers != sent {
		t.Errorf("the table has %d peer operations, TestAccPeerOperationsSignedBetweenInstances sends %d",
			peers, sent)
	}
	t.Logf("flat operations: %d called, %d exempt", called, len(exempted))
}

// flatCallExempt are the flat operations the test does not call, each with
// the open bug that keeps the generated client from reading the answer.
// Each must still name an operation of operations.Table.
var flatCallExempt = map[string]string{}

// isolatedOperations change the administrator's own access with plausible
// arguments, so each runs against a server of its own; the value says how.
var isolatedOperations = map[string]string{
	"access expirePasswordForAllUsers":      "expires the administrator's password",
	"artifactory expirePasswordForAllUsers": "expires the administrator's password",
}

// adminProbe is the status of the administrator's license read on server,
// which needs a valid administrator's credentials.
func adminProbe(t *testing.T, server *httptest.Server) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/artifactory/api/system/license", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", "pw")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// checkFlatAnswer holds one flat operation's answer to its contract.
func checkFlatAnswer(
	t *testing.T,
	key string,
	row operations.Operation,
	so specOperation,
	answer clientAnswer,
	stub bool,
) {
	t.Helper()
	// The catch-all's and the router's 405 messages, which no operation's
	// handler gives: a handler's own 405 reached the operation.
	if strings.Contains(string(answer.body), "not found: "+row.Method+" ") ||
		strings.Contains(string(answer.body), "method not allowed: "+row.Method+" ") {
		t.Errorf("%s (%s): the request did not reach the operation: %d %s",
			key, row.OperationID, answer.status, answer.body)
		return
	}
	checkDeclaredAnswer(t, key, row.OperationID, so, answer)
	if stub != (answer.status == http.StatusNotImplemented) {
		t.Errorf("%s (%s): status %d, implemented %t", key, row.OperationID, answer.status, !stub)
	}
}

// checkDeclaredAnswer requires a status the spec declares for the
// operation, parsed into the client's typed field for it when the client
// has one.
func checkDeclaredAnswer(t *testing.T, key, operationID string, so specOperation, answer clientAnswer) {
	t.Helper()
	switch {
	case !declares(so.op, answer.status):
		t.Errorf("%s (%s): status %d is not declared: %s", key, operationID, answer.status, answer.body)
	case len(answer.typed) > 0 && !answer.parsed:
		t.Errorf("%s (%s): %d %s was parsed into none of %v: %s",
			key, operationID, answer.status, answer.contentType, answer.typed, answer.body)
	}
}

// typedBodyVariant reports whether name is a typed-body method of an
// operation whose raw-body method was called: oapi-codegen adds
// <Op>With<Type>BodyWithResponse beside <Op>WithBodyWithResponse for a
// body it can type.
func typedBodyVariant(name string, called map[string]bool) bool {
	base, ok := strings.CutSuffix(name, "WithResponse")
	if !ok {
		return false
	}
	for m := range called {
		op, isBody := strings.CutSuffix(m, "WithBodyWithResponse")
		if isBody && (base == op || strings.HasPrefix(base, op+"With") && strings.HasSuffix(base, "Body")) {
			return true
		}
	}
	return false
}

// flatClients are the generated clients of the ten services the flat
// test calls, each at its spec's server URL with the administrator's
// Basic credentials, as newLoggerClient builds one.
func flatClients(t *testing.T, server *httptest.Server) map[string]any {
	t.Helper()
	admin := func(_ context.Context, req *http.Request) error {
		req.SetBasicAuth("admin", "pw")
		support.SignInOver(server.Client(), req)
		return nil
	}
	hc := server.Client()
	clients := map[string]any{}
	add := func(service string, c any, err error) {
		if err != nil {
			t.Fatalf("%s client: %v", service, err)
		}
		clients[service] = c
	}
	c1, err := accessclient.NewClientWithResponses(server.URL+"/access",
		accessclient.WithHTTPClient(hc), accessclient.WithRequestEditorFn(admin))
	add("access", c1, err)
	c2, err := artclient.NewClientWithResponses(server.URL+"/artifactory",
		artclient.WithHTTPClient(hc), artclient.WithRequestEditorFn(admin))
	add("artifactory", c2, err)
	c3, err := distributionclient.NewClientWithResponses(server.URL+"/distribution",
		distributionclient.WithHTTPClient(hc), distributionclient.WithRequestEditorFn(admin))
	add("distribution", c3, err)
	c4, err := eventclient.NewClientWithResponses(server.URL+"/event",
		eventclient.WithHTTPClient(hc), eventclient.WithRequestEditorFn(admin))
	add("event", c4, err)
	c8, err := evidenceclient.NewClientWithResponses(server.URL+"/evidence",
		evidenceclient.WithHTTPClient(hc), evidenceclient.WithRequestEditorFn(admin))
	add("evidence", c8, err)
	c9, err := onemodelclient.NewClientWithResponses(server.URL+"/onemodel",
		onemodelclient.WithHTTPClient(hc), onemodelclient.WithRequestEditorFn(admin))
	add("onemodel", c9, err)
	c10, err := lifecycleclient.NewClientWithResponses(server.URL+"/lifecycle",
		lifecycleclient.WithHTTPClient(hc), lifecycleclient.WithRequestEditorFn(admin))
	add("lifecycle", c10, err)
	c5, err := gridclient.NewClientWithResponses(server.URL+"/grid",
		gridclient.WithHTTPClient(hc), gridclient.WithRequestEditorFn(admin))
	add("grid", c5, err)
	c6, err := pfedclient.NewClientWithResponses(server.URL+"/pfed",
		pfedclient.WithHTTPClient(hc), pfedclient.WithRequestEditorFn(admin))
	add("pfed", c6, err)
	c7, err := workerclient.NewClientWithResponses(server.URL+"/worker",
		workerclient.WithHTTPClient(hc), workerclient.WithRequestEditorFn(admin))
	add("worker", c7, err)
	for service := range clients {
		doc := loadSpec(t, service+".openapi.yaml")
		if got := doc.Servers[0].URL; got != "/"+service {
			t.Fatalf("%s's spec serves under %s, the client is built for /%s", service, got, service)
		}
	}
	return clients
}

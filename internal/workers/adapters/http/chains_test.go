package workershttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	wrkinmem "github.com/weaveplatform/artifactweave/internal/workers/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// p2Admin administers project p2 alone.
var p2Admin = caller(kernel.Principal{Name: "pb"}, &accessapitest.Decider{
	ManagesProjectFunc: func(key string, op accessapi.ProjectOperation) bool {
		return key == "p2" && op == accessapi.ProjectManage
	},
})

// chainFixture serves the definitions over store, with projects p1 and
// p2, and saves the GENERIC_EVENT workers w1 and w1b of p1, w2 of p2 and
// g with no project.
func chainFixture(t *testing.T, store port.Store) WorkersAPI {
	t.Helper()
	s := served()
	s.Definitions = definitions.New(definitions.Deps{
		Store: store, Compiler: passCompiler{},
		Projects: &accessapitest.Projects{Projects: map[string]accessapitest.Project{"p1": {}, "p2": {}}},
	})
	for key, project := range map[string]string{"w1": "p1", "w1b": "p1", "w2": "p2", "g": ""} {
		body := decode[workergen.WorkerCreateRequest](t, fmt.Sprintf(
			`{"key":%q,"action":"GENERIC_EVENT","enabled":true,"sourceCode":"export default 1","projectKey":%q,`+
				`"properties":[{"key":"own","value":"worker"}],"secrets":[{"key":"token","value":"worker-secret"}]}`,
			key, project))
		if _, err := s.CreateWorker(admin(t.Context()), workergen.CreateWorkerRequestObject{Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func newChainAPI(t *testing.T) WorkersAPI {
	t.Helper()
	return chainFixture(t, wrkinmem.New(memtx.New()))
}

// chainCall is one Chain operation by a caller, answering the status the
// handler would write.
type chainCall struct {
	name string
	as   func(context.Context) context.Context
	do   func(ctx context.Context, s WorkersAPI) (any, error)
	want int
}

func create(body string) func(context.Context, WorkersAPI) (any, error) {
	return func(ctx context.Context, s WorkersAPI) (any, error) {
		var b *workergen.ChainCreateRequest
		if body != "" {
			b = decodeString[workergen.ChainCreateRequest](body)
		}
		return s.CreateChain(ctx, workergen.CreateChainRequestObject{Body: b})
	}
}

func update(key, body string) func(context.Context, WorkersAPI) (any, error) {
	return func(ctx context.Context, s WorkersAPI) (any, error) {
		var b *workergen.ChainUpdateRequest
		if body != "" {
			b = decodeString[workergen.ChainUpdateRequest](body)
		}
		return s.UpdateChain(ctx, workergen.UpdateChainRequestObject{ChainKey: key, Body: b})
	}
}

func getChain(key string) func(context.Context, WorkersAPI) (any, error) {
	return func(ctx context.Context, s WorkersAPI) (any, error) {
		return s.GetChain(ctx, workergen.GetChainRequestObject{ChainKey: key})
	}
}

func listChains(project *string) func(context.Context, WorkersAPI) (any, error) {
	return func(ctx context.Context, s WorkersAPI) (any, error) {
		return s.ListChains(ctx, workergen.ListChainsRequestObject{Params: workergen.ListChainsParams{ProjectKey: project}})
	}
}

func deleteChain(key string) func(context.Context, WorkersAPI) (any, error) {
	return func(ctx context.Context, s WorkersAPI) (any, error) {
		return s.DeleteChain(ctx, workergen.DeleteChainRequestObject{ChainKey: key})
	}
}

func addMember(key, worker string) func(context.Context, WorkersAPI) (any, error) {
	return func(ctx context.Context, s WorkersAPI) (any, error) {
		return s.AddChainMember(ctx, workergen.AddChainMemberRequestObject{
			ChainKey: key, Body: &workergen.ChainMemberAddRequest{WorkerKey: worker},
		})
	}
}

func removeMember(key, worker string) func(context.Context, WorkersAPI) (any, error) {
	return func(ctx context.Context, s WorkersAPI) (any, error) {
		return s.RemoveChainMember(ctx, workergen.RemoveChainMemberRequestObject{ChainKey: key, WorkerKey: worker})
	}
}

func deleteWorker(key string) func(context.Context, WorkersAPI) (any, error) {
	return func(ctx context.Context, s WorkersAPI) (any, error) {
		return s.DeleteWorker(ctx, workergen.DeleteWorkerRequestObject{WorkerKey: key})
	}
}

func decodeString[T any](doc string) *T {
	var v T
	if err := json.Unmarshal([]byte(doc), &v); err != nil {
		panic(err)
	}
	return &v
}

// status is the status the strict handler writes for res and err: the
// error's, or the response type's code.
func status(t *testing.T, res any, err error) int {
	t.Helper()
	if err != nil {
		var typed *apierror.Error
		if !errors.As(err, &typed) {
			t.Fatalf("untyped error %v", err)
		}
		return typed.Status
	}
	name := fmt.Sprintf("%T", res)
	for _, code := range []int{200, 201, 204} {
		if strings.Contains(name, fmt.Sprint(code)) {
			return code
		}
	}
	t.Fatalf("unknown response %T", res)
	return 0
}

// runCalls runs calls in order, each against s.
func runCalls(t *testing.T, s WorkersAPI, calls []chainCall) {
	t.Helper()
	for i, c := range calls {
		res, err := c.do(c.as(t.Context()), s)
		if got := status(t, res, err); got != c.want {
			t.Fatalf("%d %s: %d (%v), want %d", i, c.name, got, err, c.want)
		}
	}
}

// TestUnitChainsStatus: the seven operations' statuses for every caller,
// in order over one store: anonymous 401; a user, another project's
// administrator, and a project administrator naming no project 403, a
// chain that does not exist included; a platform administrator 404 for a
// chain that does not exist; and the documented 400s and 409s.
func TestUnitChainsStatus(t *testing.T) {
	s := newChainAPI(t)
	p1 := ptr("p1")
	runCalls(t, s, []chainCall{
		// Create.
		{"anonymous create", anonymous, create(`{"key":"c1","projectKey":"p1","workers":["w1"]}`), 401},
		{"user create", user, create(`{"key":"c1","projectKey":"p1","workers":["w1"]}`), 403},
		{"other admin create", p2Admin, create(`{"key":"c1","projectKey":"p1","workers":["w1"]}`), 403},
		{"no projectKey", admin, create(`{"key":"c1","workers":["w1"]}`), 400},
		{"unknown project", admin, create(`{"key":"c1","projectKey":"p9","workers":["w1"]}`), 400},
		{"no workers", admin, create(`{"key":"c1","projectKey":"p1","workers":[]}`), 400},
		{"duplicate workers", admin, create(`{"key":"c1","projectKey":"p1","workers":["w1","w1"]}`), 400},
		{"bad key", admin, create(`{"key":"a/b","projectKey":"p1","workers":["w1"]}`), 400},
		{"unknown worker", admin, create(`{"key":"c1","projectKey":"p1","workers":["nope"]}`), 400},
		{"worker of another project", p1Admin, create(`{"key":"c1","projectKey":"p1","workers":["w2"]}`), 400},
		{"project admin, worker with no project", p1Admin, create(`{"key":"c1","projectKey":"p1","workers":["g"]}`), 403},
		{"no body", admin, create(""), 400},
		{"project admin create", p1Admin, create(`{"key":"c1","projectKey":"p1","workers":["w1"]}`), 201},
		{"key exists", admin, create(`{"key":"c1","projectKey":"p1","workers":["w1b"]}`), 409},
		{"worker in a chain", admin, create(`{"key":"c2","projectKey":"p1","workers":["w1b","w1"]}`), 409},
		{"admin create with a worker with no project", admin, create(`{"key":"c2","projectKey":"p2","workers":["w2","g"]}`), 201},

		// List.
		{"anonymous list", anonymous, listChains(nil), 401},
		{"user list", user, listChains(p1), 403},
		{"project admin without projectKey", p1Admin, listChains(nil), 403},
		{"other admin list", p2Admin, listChains(p1), 403},
		{"project admin list", p1Admin, listChains(p1), 200},
		{"admin list", admin, listChains(nil), 200},

		// Get.
		{"anonymous get", anonymous, getChain("c1"), 401},
		{"user get", user, getChain("c1"), 403},
		{"other admin get", p2Admin, getChain("c1"), 403},
		{"other admin get, no chain", p2Admin, getChain("nope"), 403},
		{"project admin get", p1Admin, getChain("c1"), 200},
		{"admin get", admin, getChain("c2"), 200},
		{"admin get, no chain", admin, getChain("nope"), 404},

		// Update.
		{"anonymous update", anonymous, update("c1", `{"description":"x"}`), 401},
		{"user update", user, update("c1", `{"description":"x"}`), 403},
		{"other admin update", p2Admin, update("c1", `{"description":"x"}`), 403},
		{"admin update, no chain", admin, update("nope", `{"description":"x"}`), 404},
		{"no body update", admin, update("c1", ""), 400},
		{"invalid entry", p1Admin, update("c1", `{"properties":[{"key":"k"}]}`), 400},
		{"project admin update", p1Admin, update("c1", `{"description":"x"}`), 200},

		// Members.
		{"anonymous add", anonymous, addMember("c1", "w1b"), 401},
		{"user add", user, addMember("c1", "w1b"), 403},
		{"other admin add", p2Admin, addMember("c1", "w1b"), 403},
		{"admin add, no chain", admin, addMember("nope", "w1b"), 404},
		{"add unknown worker", p1Admin, addMember("c1", "nope"), 400},
		{"add no worker", p1Admin, addMember("c1", ""), 400},
		{"add worker of another project", admin, addMember("c1", "w2"), 400},
		{"add worker in another chain", admin, addMember("c1", "g"), 409},
		{"project admin add", p1Admin, addMember("c1", "w1b"), 204},
		{"add again", p1Admin, addMember("c1", "w1b"), 204},
		{"anonymous remove", anonymous, removeMember("c1", "w1b"), 401},
		{"user remove", user, removeMember("c1", "w1b"), 403},
		{"other admin remove", p2Admin, removeMember("c1", "w1b"), 403},
		{"admin remove, no chain", admin, removeMember("nope", "w1b"), 404},
		{"remove a non-member", p1Admin, removeMember("c1", "w2"), 404},
		{"project admin remove", p1Admin, removeMember("c1", "w1b"), 204},
		{"remove again", p1Admin, removeMember("c1", "w1b"), 404},

		// Delete Worker of a member, then Delete Chain.
		{"delete a member worker", admin, deleteWorker("w1"), 409},
		{"anonymous delete", anonymous, deleteChain("c1"), 401},
		{"user delete", user, deleteChain("c1"), 403},
		{"other admin delete", p2Admin, deleteChain("c1"), 403},
		{"admin delete, no chain", admin, deleteChain("nope"), 404},
		{"project admin delete", p1Admin, deleteChain("c1"), 204},
		{"delete again", admin, deleteChain("c1"), 404},
		{"delete the freed worker", admin, deleteWorker("w1"), 204},
	})
}

// TestUnitChainsRoundTrip: a created chain answers with its members, its
// properties sorted and its secrets as keys alone, and every read of a
// member carries chainKey.
func TestUnitChainsRoundTrip(t *testing.T) {
	s := newChainAPI(t)
	ctx := admin(t.Context())
	res, err := create(`{"key":"c1","projectKey":"p1","description":"d","workers":["w1b","g","w1"],
		"properties":[{"key":"team","value":"build"},{"key":"env","value":"prod"},{"key":"gone","markedForRemoval":true}],
		"secrets":[{"key":"token","value":"s3cret"},{"key":"empty","value":""}]}`)(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"description":"d","key":"c1","projectKey":"p1",` +
		`"properties":[{"key":"env","value":"prod"},{"key":"team","value":"build"}],` +
		`"secrets":[{"key":"empty"},{"key":"token"}],"workers":["g","w1","w1b"]}`
	if got := encode(t, res); got != want {
		t.Fatalf("create:\n%s\nwant\n%s", got, want)
	}
	got, err := getChain("c1")(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if doc := encode(t, got); doc != want || strings.Contains(doc, "s3cret") {
		t.Fatalf("get:\n%s\nwant\n%s", doc, want)
	}
	list, err := listChains(nil)(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if doc := encode(t, list); doc != "["+want+"]" {
		t.Fatalf("list: %s", doc)
	}
	empty, err := listChains(ptr("p2"))(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if doc := encode(t, empty); doc != "[]" {
		t.Fatalf("list of p2: %s", doc)
	}
	w, err := s.GetWorker(ctx, workergen.GetWorkerRequestObject{WorkerKey: "w1"})
	if err != nil {
		t.Fatal(err)
	}
	if doc := asJSON(t, w); !strings.Contains(doc, `"chainKey":"c1"`) {
		t.Fatalf("a member's read has no chainKey: %s", doc)
	}
	workers, err := s.GetWorkers(ctx, workergen.GetWorkersRequestObject{Params: workergen.GetWorkersParams{ProjectKey: ptr("p2")}})
	if err != nil {
		t.Fatal(err)
	}
	if doc := asJSON(t, workers); strings.Contains(doc, "chainKey") {
		t.Fatalf("a worker in no chain has a chainKey: %s", doc)
	}
	// The last member's removal deletes the chain.
	for _, w := range []string{"g", "w1", "w1b"} {
		if _, err := removeMember("c1", w)(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	_, err = getChain("c1")(ctx, s)
	wantStatus(t, err, http.StatusNotFound)
}

// shared builds n shared entries named prefix0.. with values.
func shared(prefix string, n int) string {
	var b strings.Builder
	b.WriteString("[")
	for i := range n {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"key":"%s%d","value":"v"}`, prefix, i)
	}
	b.WriteString("]")
	return b.String()
}

// TestUnitChainsLimit: properties and secrets together hold at most 50, on
// create and after an update's merge; a removal makes room in the same
// body.
func TestUnitChainsLimit(t *testing.T) {
	s := newChainAPI(t)
	runCalls(t, s, []chainCall{
		{"51 on create", admin, create(`{"key":"c","projectKey":"p1","workers":["w1"],"properties":` +
			shared("p", 30) + `,"secrets":` + shared("s", 21) + `}`), 400},
		{"50 on create", admin, create(`{"key":"c","projectKey":"p1","workers":["w1"],"properties":` +
			shared("p", 30) + `,"secrets":` + shared("s", 20) + `}`), 201},
		{"a 51st property", admin, update("c", `{"properties":[{"key":"extra","value":"v"}]}`), 400},
		{"a 51st secret", admin, update("c", `{"secrets":[{"key":"extra","value":"v"}]}`), 400},
		{"replacing one keeps 50", admin, update("c", `{"properties":[{"key":"p0","value":"new"}]}`), 200},
		{"one out, one in", admin, update("c", `{"properties":[{"key":"p1","markedForRemoval":true},`+
			`{"key":"extra","value":"v"}]}`), 200},
	})
}

// TestUnitChainsMerge: an update merges by key in the order sent. A value
// adds or replaces a property, markedForRemoval deletes a key (a key not
// held changes nothing), keys not sent are kept, and a null or absent list
// leaves its keys alone. A secret is replaced by its removal and its new
// value; markedForRecovery keeps a stored secret an earlier entry removed,
// and is refused on a property or a key the chain did not hold. A property
// needs a non-empty value, a secret any value.
func TestUnitChainsMerge(t *testing.T) {
	store := wrkinmem.New(memtx.New())
	s := chainFixture(t, store)
	ctx := admin(t.Context())
	if _, err := create(`{"key":"c","projectKey":"p1","workers":["w1"],
		"properties":[{"key":"a","value":"1"},{"key":"b","value":"2"}],
		"secrets":[{"key":"x","value":"sx"},{"key":"y","value":"sy"}]}`)(ctx, s); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, body, want string
	}{
		{
			"description alone", `{"description":"d","properties":null}`,
			`"description":"d","key":"c","projectKey":"p1","properties":[{"key":"a","value":"1"},{"key":"b","value":"2"}],` +
				`"secrets":[{"key":"x"},{"key":"y"}]`,
		},
		{
			"properties merge", `{"properties":[{"key":"a","value":"one"},{"key":"b","markedForRemoval":true},` +
				`{"key":"c","value":"3"},{"key":"none","markedForRemoval":true}]}`,
			`"description":"d","key":"c","projectKey":"p1","properties":[{"key":"a","value":"one"},{"key":"c","value":"3"}],` +
				`"secrets":[{"key":"x"},{"key":"y"}]`,
		},
		{
			"secret replaced, removed and recovered", `{"secrets":[{"key":"x","markedForRemoval":true},` +
				`{"key":"x","value":"new"},{"key":"y","markedForRemoval":true},{"key":"y","markedForRecovery":true},` +
				`{"key":"z","value":""}]}`,
			`"description":"d","key":"c","projectKey":"p1","properties":[{"key":"a","value":"one"},{"key":"c","value":"3"}],` +
				`"secrets":[{"key":"x"},{"key":"y"},{"key":"z"}]`,
		},
		{
			"secret removed", `{"secrets":[{"key":"z","markedForRemoval":true}],"properties":[]}`,
			`"description":"d","key":"c","projectKey":"p1","properties":[{"key":"a","value":"one"},{"key":"c","value":"3"}],` +
				`"secrets":[{"key":"x"},{"key":"y"}]`,
		},
	} {
		res, err := update("c", c.body)(ctx, s)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := encode(t, res); got != "{"+c.want+`,"workers":["w1"]}` {
			t.Fatalf("%s:\n%s\nwant\n{%s,...}", c.name, got, c.want)
		}
	}
	secrets, err := store.Workers().ChainSecrets(ctx, "c")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"x": "new", "y": "sy"}; fmt.Sprint(secrets) != fmt.Sprint(want) {
		t.Fatalf("stored secrets %v, want %v", secrets, want)
	}
	for _, body := range []string{
		`{"properties":[{"key":"a","markedForRecovery":true}]}`,
		`{"secrets":[{"key":"never","markedForRecovery":true}]}`,
		`{"secrets":[{"key":"x","markedForRecovery":true,"markedForRemoval":true}]}`,
		`{"properties":[{"key":"a","value":""}]}`,
		`{"properties":[{"key":"a"}]}`,
		`{"secrets":[{"key":"q"}]}`,
		`{"secrets":[{"key":"","value":"v"}]}`,
	} {
		_, err := update("c", body)(ctx, s)
		wantStatus(t, err, http.StatusBadRequest)
	}
	for _, body := range []string{
		`{"key":"d","projectKey":"p1","workers":["w1b"],"properties":[{"key":"a","value":""}]}`,
		`{"key":"d","projectKey":"p1","workers":["w1b"],"properties":[{"key":"a","markedForRecovery":true,"value":"v"}]}`,
		`{"key":"d","projectKey":"p1","workers":["w1b"],"secrets":[{"key":"a"}]}`,
	} {
		_, err := create(body)(ctx, s)
		wantStatus(t, err, http.StatusBadRequest)
	}
}

// overtakingStore lets one UpdateChain be overtaken: before it writes, a
// concurrent update moves the chain's revision on, as a second request
// committing between this one's read and its write would.
type overtakingStore struct{ port.Store }

func (s overtakingStore) Workers() port.WorkerStore {
	return overtakingWorkers{WorkerStore: s.Store.Workers()}
}

type overtakingWorkers struct{ port.WorkerStore }

func (w overtakingWorkers) UpdateChain(ctx context.Context, c model.Chain, put map[string]string, remove []string) error {
	if err := w.WorkerStore.UpdateChain(ctx, c, nil, nil); err != nil {
		return err
	}
	return w.WorkerStore.UpdateChain(ctx, c, put, remove)
}

// TestUnitChainsConcurrentUpdate: an update overtaken between its read and
// its write answers 409, which 7.x documents as safe to retry.
func TestUnitChainsConcurrentUpdate(t *testing.T) {
	s := chainFixture(t, overtakingStore{wrkinmem.New(memtx.New())})
	ctx := admin(t.Context())
	if _, err := create(`{"key":"c","projectKey":"p1","workers":["w1"]}`)(ctx, s); err != nil {
		t.Fatal(err)
	}
	_, err := update("c", `{"description":"x"}`)(ctx, s)
	wantStatus(t, err, http.StatusConflict)
}

// TestUnitChainsMemberProject: a member may move to no project, and to the
// chain's own, but not to another project while it is in the chain.
func TestUnitChainsMemberProject(t *testing.T) {
	s := newChainAPI(t)
	ctx := admin(t.Context())
	if _, err := create(`{"key":"c","projectKey":"p1","workers":["w1"]}`)(ctx, s); err != nil {
		t.Fatal(err)
	}
	move := func(project string) error {
		body := decode[workergen.WorkerUpdateRequest](t, `{"key":"w1","projectKey":"`+project+`"}`)
		_, err := s.UpdateWorker(ctx, workergen.UpdateWorkerRequestObject{Body: body})
		return err
	}
	wantStatus(t, move("p2"), http.StatusBadRequest)
	for _, project := range []string{"", "p1"} {
		if err := move(project); err != nil {
			t.Fatalf("move to %q: %v", project, err)
		}
	}
}

// TestUnitChainsWithoutService: without definitions the seven operations
// answer 501.
func TestUnitChainsWithoutService(t *testing.T) {
	for name, s := range map[string]WorkersAPI{"zero": {}, "no definitions": served()} {
		for _, do := range []func(context.Context, WorkersAPI) (any, error){
			create(`{}`), listChains(nil), getChain("c"), update("c", `{}`), deleteChain("c"),
			addMember("c", "w"), removeMember("c", "w"),
		} {
			_, err := do(admin(t.Context()), s)
			if wantErr(err, http.StatusNotImplemented) {
				t.Errorf("%s: %v, want 501", name, err)
			}
		}
	}
}

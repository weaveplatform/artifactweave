package scim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/access/core/identity"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

var errBoom = errors.New("boom")

// faulty is the in-memory store with one operation that fails: the one
// named in fail, the update numbered failUpdate, or the read of a user or
// of a group numbered failGet or failGroupGet. groupUpdates counts the
// group updates that were stored.
type faulty struct {
	*inmem.Store
	fail                    string
	failUpdate, updates     int
	failGet, gets           int
	failGroupGet, groupGets int
	groupUpdates            int
}

func (f *faulty) Users() port.UserStore       { return faultyUsers{f.Store.Users(), f} }
func (f *faulty) Groups() port.GroupStore     { return faultyGroups{f.Store.Groups(), f} }
func (f *faulty) Projects() port.ProjectStore { return faultyProjects{f.Store.Projects(), f} }
func (f *faulty) ExternalMemberships() port.ExternalMembershipStore {
	return faultyMemberships{f.Store.ExternalMemberships(), f}
}

type faultyMemberships struct {
	port.ExternalMembershipStore
	f *faulty
}

func (m faultyMemberships) Release(ctx context.Context, user, group string) error {
	if m.f.fail == "memberships.release" {
		return errBoom
	}
	return m.ExternalMembershipStore.Release(ctx, user, group) //nolint:wrapcheck // test double
}

type faultyUsers struct {
	port.UserStore
	f *faulty
}

func (u faultyUsers) Get(ctx context.Context, name string) (model.User, error) {
	u.f.gets++
	if u.f.fail == "users.get" || u.f.gets == u.f.failGet {
		return model.User{}, errBoom
	}
	return u.UserStore.Get(ctx, name) //nolint:wrapcheck // test double
}

func (u faultyUsers) List(ctx context.Context, p kernel.Page) ([]model.User, string, error) {
	if u.f.fail == "users.list" {
		return nil, "", errBoom
	}
	return u.UserStore.List(ctx, p) //nolint:wrapcheck // test double
}

func (u faultyUsers) Update(ctx context.Context, x model.User) error {
	u.f.updates++
	if u.f.fail == "users.update" || u.f.updates == u.f.failUpdate {
		return errBoom
	}
	return u.UserStore.Update(ctx, x) //nolint:wrapcheck // test double
}

func (u faultyUsers) Delete(ctx context.Context, name string) error {
	if u.f.fail == "users.delete" {
		return errBoom
	}
	return u.UserStore.Delete(ctx, name) //nolint:wrapcheck // test double
}

type faultyGroups struct {
	port.GroupStore
	f *faulty
}

func (g faultyGroups) Get(ctx context.Context, name string) (model.Group, error) {
	g.f.groupGets++
	if g.f.fail == "groups.get" || g.f.groupGets == g.f.failGroupGet {
		return model.Group{}, errBoom
	}
	if g.f.fail == "groups.gone" {
		return model.Group{}, kernel.ErrNotFound
	}
	return g.GroupStore.Get(ctx, name) //nolint:wrapcheck // test double
}

func (g faultyGroups) List(ctx context.Context, p kernel.Page) ([]model.Group, string, error) {
	if g.f.fail == "groups.list" {
		return nil, "", errBoom
	}
	return g.GroupStore.List(ctx, p) //nolint:wrapcheck // test double
}

func (g faultyGroups) Create(ctx context.Context, x model.Group) error {
	if g.f.fail == "groups.create" {
		return errBoom
	}
	return g.GroupStore.Create(ctx, x) //nolint:wrapcheck // test double
}

func (g faultyGroups) Update(ctx context.Context, x model.Group) error {
	if g.f.fail == "groups.update" {
		return errBoom
	}
	g.f.groupUpdates++
	return g.GroupStore.Update(ctx, x) //nolint:wrapcheck // test double
}

func (g faultyGroups) Delete(ctx context.Context, name string) error {
	if g.f.fail == "groups.delete" {
		return errBoom
	}
	return g.GroupStore.Delete(ctx, name) //nolint:wrapcheck // test double
}

func (g faultyGroups) AddMembers(ctx context.Context, name string, users ...string) error {
	if g.f.fail == "groups.addmembers" {
		return errBoom
	}
	return g.GroupStore.AddMembers(ctx, name, users...) //nolint:wrapcheck // test double
}

func (g faultyGroups) RemoveMembers(ctx context.Context, name string, users ...string) error {
	if g.f.fail == "groups.removemembers" {
		return errBoom
	}
	return g.GroupStore.RemoveMembers(ctx, name, users...) //nolint:wrapcheck // test double
}

type faultyProjects struct {
	port.ProjectStore
	f *faulty
}

func (p faultyProjects) Guard(ctx context.Context) error {
	if p.f.fail == "guard" {
		return errBoom
	}
	return p.ProjectStore.Guard(ctx) //nolint:wrapcheck // test double
}

// world is the user rules over an in-memory store seeded with the built-in
// users, an administrator, an auto-join group and a group with
// administrator privileges, called as an administrator.
type world struct {
	users Users
	db    *faulty
	ctx   context.Context
	auth  *accessapitest.Authenticator
}

func newWorld(t *testing.T) *world {
	t.Helper()
	db := &faulty{Store: inmem.New()}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	svc := &identity.Service{Store: db}
	for _, g := range []model.Group{{Name: "joiners", AutoJoin: true}, {Name: "bosses", AdminPrivileges: true}, {Name: "devs"}} {
		if _, err := svc.PutGroup(ctx, g, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []model.User{
		{Name: "admin", Admin: true, Status: model.UserEnabled, Realm: model.RealmInternal},
		{Name: kernel.AnonymousUser, Status: model.UserEnabled, Realm: model.RealmInternal},
		{Name: "root", Email: "root@example.com", Admin: true, Status: model.UserEnabled, Realm: model.RealmInternal},
		{
			Name: "viaGroup", Email: "via@example.com", Status: model.UserEnabled, Realm: model.RealmInternal,
			Groups: []string{"bosses"},
		},
	} {
		u.Name = model.FoldUsername(u.Name)
		if err := db.Store.Users().Create(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	az, _ := realAuthorizer(t)
	auth := &accessapitest.Authenticator{}
	return &world{
		users: Users{Identity: svc, Store: db, Authority: Authority{Auth: auth, Authorizer: az}},
		db:    db, ctx: ctx, auth: auth,
	}
}

func (w *world) stored(t *testing.T, name string) model.User {
	t.Helper()
	u, err := w.db.Store.Users().Get(w.ctx, name)
	if err != nil {
		t.Fatalf("stored %s: %v", name, err)
	}
	return u
}

// seed creates a plain user through SCIM itself.
func (w *world) seed(t *testing.T, name string) {
	t.Helper()
	if _, err := w.users.Create(w.ctx, body(t, fmt.Sprintf(`{"userName":%q,"emails":[{"value":"%s@example.com"}]}`, name, name))); err != nil {
		t.Fatalf("seed %s: %v", name, err)
	}
}

func body(t *testing.T, src string) Resource {
	t.Helper()
	var r Resource
	if err := json.Unmarshal([]byte(src), &r); err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return r
}

func ops(t *testing.T, src string) []Operation {
	t.Helper()
	var raw []struct {
		Op, Path string
		Value    any
	}
	if err := json.Unmarshal([]byte(src), &raw); err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	out := make([]Operation, len(raw))
	for i, o := range raw {
		out[i] = Operation(o)
	}
	return out
}

// wantRefusal asserts err is a refusal with status and scimType; "" is no
// scimType, which the SCIM error body then leaves out.
func wantRefusal(t *testing.T, what string, err error, status int, scimType string) {
	t.Helper()
	var ae *apierror.Error
	if !errors.As(err, &ae) {
		t.Fatalf("%s: %v, want %d %q", what, err, status, scimType)
	}
	code := scimType
	if code == "" {
		code = apierror.New(status, "").Code
	}
	if ae.Status != status || ae.Code != code {
		t.Errorf("%s: %d %q (%s), want %d %q", what, ae.Status, ae.Code, ae.Message, status, code)
	}
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TestUnitSCIMUsersCreate: a create stores the user research 45 SR-08
// describes and nothing the body carries besides the name, one address, the
// externalId and active: no password, no group, no administrator flag. The address is the
// work one, else the primary, else the first (SR-06).
func TestUnitSCIMUsersCreate(t *testing.T) {
	w := newWorld(t)
	const secret = "Placeholder-Password-1"
	got, err := w.users.Create(w.ctx, body(t, `{
		"schemas":["urn:ietf:params:scim:schemas:core:2.0:User","`+enterpriseUser+`"],
		"userName":"Alice","id":"ignored","externalId":"00u1","password":"`+secret+`","active":true,
		"name":{"givenName":"Alice"},"displayName":"Alice A","locale":"en-US",
		"emails":[{"value":"home@example.com","type":"home","primary":true},{"value":" Work@example.com ","type":"WORK"}],
		"groups":[{"value":"bosses"}],"admin":true,
		"`+enterpriseUser+`":{"employeeNumber":"7"}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"active":true,"emails":[{"primary":true,"value":"Work@example.com"}],"externalId":"00u1","groups":[{"value":"joiners"}],"id":"alice",` +
		`"meta":{"resourceType":"User"},"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"alice"}`
	if asJSON(got) != want {
		t.Errorf("created\n got %s\nwant %s", asJSON(got), want)
	}
	u := w.stored(t, "alice")
	if u.Email != "Work@example.com" || u.ExternalID != "00u1" || len(u.PasswordHash) != 0 || !u.InternalPasswordDisabled || u.Admin ||
		u.Realm != model.RealmInternal || u.Status != model.UserEnabled || !slices.Equal(u.Groups, []string{"joiners"}) ||
		u.Roles != (model.RoleFlags{}) {
		t.Errorf("stored %+v", u)
	}
	if strings.Contains(fmt.Sprintf("%+v", u), secret) || strings.Contains(asJSON(got), secret) {
		t.Error("the password the body carried was stored or returned")
	}
	// Stored pending, and shown by no attribute (SR-31).
	if !u.SignInPending {
		t.Error("a user SCIM created is not marked as never signed in")
	}
	if strings.Contains(strings.ToLower(asJSON(got)), "pending") {
		t.Errorf("the resource shows the sign-in mark: %s", asJSON(got))
	}

	t.Run("active false stores the user disabled", func(t *testing.T) {
		got, err := w.users.Create(w.ctx, body(t, `{"userName":"off","active":false,"emails":[{"value":"off@example.com"}]}`))
		if err != nil || got["active"] != false || w.stored(t, "off").Status != model.UserDisabled {
			t.Errorf("created %s, %v; stored %s", asJSON(got), err, w.stored(t, "off").Status)
		}
	})
	// Captured on JFrog 7.184.0: a create without emails stores a user who has
	// no address, and the user is read, replaced and patched like any other.
	t.Run("a user without an address", func(t *testing.T) {
		for name, emails := range map[string]string{"no emails": "", "an empty emails list": `,"emails":[]`} {
			w := newWorld(t)
			const bare = `{"active":true,"groups":[{"value":"joiners"}],"id":"nobox","meta":{"resourceType":"User"},` +
				`"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"nobox"}`
			got, err := w.users.Create(w.ctx, body(t, `{"userName":"nobox"`+emails+`}`))
			if err != nil || asJSON(got) != bare {
				t.Fatalf("%s: created %s, %v; want %s", name, asJSON(got), err, bare)
			}
			u := w.stored(t, "nobox")
			if u.Email != "" || !u.InternalPasswordDisabled || len(u.PasswordHash) != 0 || u.Admin || !u.SignInPending {
				t.Errorf("%s: stored %+v", name, u)
			}
			if got, err := w.users.Get(w.ctx, "nobox", nil); err != nil || asJSON(got) != bare {
				t.Errorf("%s: read %s, %v", name, asJSON(got), err)
			}
			for what, do := range map[string]func() (Resource, error){
				"PUT":              func() (Resource, error) { return w.users.Replace(w.ctx, "nobox", body(t, `{"userName":"nobox"}`)) },
				"PUT of no emails": func() (Resource, error) { return w.users.Replace(w.ctx, "nobox", body(t, `{"emails":[]}`)) },
				"PATCH": func() (Resource, error) {
					return w.users.Patch(w.ctx, "nobox", ops(t, `[{"op":"replace","path":"active","value":true}]`))
				},
			} {
				if got, err := do(); err != nil || asJSON(got) != bare || !reflect.DeepEqual(w.stored(t, "nobox"), u) {
					t.Errorf("%s: %s answered %s, %v; stored %+v", name, what, asJSON(got), err, w.stored(t, "nobox"))
				}
			}
			_, err = w.users.Replace(w.ctx, "nobox", body(t, `{"emails":[{"value":" "}]}`))
			wantRefusal(t, name+": a blank address", err, http.StatusBadRequest, TypeInvalidValue)
			// An address given later is stored, and then cannot be cleared.
			if _, err := w.users.Patch(w.ctx, "nobox", ops(t, `[{"op":"add","path":"emails[type eq \"work\"].value","value":"box@example.com"}]`)); err != nil ||
				w.stored(t, "nobox").Email != "box@example.com" {
				t.Errorf("%s: a later address: %v, stored %q", name, err, w.stored(t, "nobox").Email)
			}
			_, err = w.users.Replace(w.ctx, "nobox", body(t, `{"emails":[]}`))
			wantRefusal(t, name+": clearing the address", err, http.StatusBadRequest, TypeInvalidValue)
		}
	})
	t.Run("the address chosen", func(t *testing.T) {
		for name, c := range map[string]struct{ emails, want string }{
			"work":    {`[{"value":"p@x","primary":true},{"value":"w@x","type":"work"},{"value":"w2@x","type":"work"}]`, "w@x"},
			"primary": {`[{"value":"f@x"},{"value":"p@x","primary":true},{"value":"p2@x","primary":true}]`, "p@x"},
			"first":   {`[{"value":"f@x","type":"home"},{"value":"s@x","primary":false}]`, "f@x"},
		} {
			got, err := w.users.Create(w.ctx, body(t, `{"userName":"pick-`+name+`","emails":`+c.emails+`}`))
			if err != nil || w.stored(t, "pick-"+name).Email != c.want {
				t.Errorf("%s: stored %q, %v; want %q (%s)", name, w.stored(t, "pick-"+name).Email, err, c.want, asJSON(got))
			}
		}
	})
	t.Run("refused with invalidValue, nothing stored", func(t *testing.T) {
		for name, src := range map[string]string{
			"no userName":                   `{"emails":[{"value":"a@x"}]}`,
			"an empty userName":             `{"userName":"","emails":[{"value":"a@x"}]}`,
			"a userName of another type":    `{"userName":7,"emails":[{"value":"a@x"}]}`,
			"an id of another type":         `{"userName":"n1","id":7,"emails":[{"value":"a@x"}]}`,
			"an externalId with a NUL":      `{"userName":"n1","externalId":"a\u0000b"}`,
			"an externalId of another type": `{"userName":"n1","externalId":7,"emails":[{"value":"a@x"}]}`,
			"an active of another type":     `{"userName":"n1","active":"yes","emails":[{"value":"a@x"}]}`,
			"an empty address":              `{"userName":"n1","emails":[{"value":"  ","type":"work"},{"value":"a@x"}]}`,
			"an element without a value":    `{"userName":"n1","emails":[{"type":"work"}]}`,
			"emails that is not a list":     `{"userName":"n1","emails":"a@x"}`,
			"an element not an object":      `{"userName":"n1","emails":["a@x"]}`,
			"a value of another type":       `{"userName":"n1","emails":[{"value":7}]}`,
			"a name with a slash":           `{"userName":"n/1","emails":[{"value":"a@x"}]}`,
		} {
			_, err := w.users.Create(w.ctx, body(t, src))
			wantRefusal(t, name, err, http.StatusBadRequest, TypeInvalidValue)
		}
		for _, name := range []string{"n1", "n/1"} {
			if _, err := w.db.Store.Users().Get(w.ctx, name); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("%s was stored: %v", name, err)
			}
		}
	})
	t.Run("an existing name answers 409 and changes nothing", func(t *testing.T) {
		saml := model.User{Name: "sso", Email: "sso@example.com", Realm: model.RealmSAML, Status: model.UserEnabled}
		if err := w.db.Store.Users().Create(w.ctx, saml); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"alice", "ALICE", "sso", "Admin", "anonymous"} {
			before := w.stored(t, model.FoldUsername(name))
			_, err := w.users.Create(w.ctx, body(t, `{"userName":"`+name+`","active":false,"emails":[{"value":"new@example.com"}]}`))
			wantRefusal(t, name, err, http.StatusConflict, TypeUniqueness)
			if after := w.stored(t, before.Name); !reflect.DeepEqual(after, before) {
				t.Errorf("%s changed: %+v, was %+v", name, after, before)
			}
		}
	})
	t.Run("the detail repeats at most 64 bytes of the name", func(t *testing.T) {
		long := strings.Repeat("a", 200)
		w.seed(t, long)
		_, err := w.users.Create(w.ctx, body(t, `{"userName":"`+long+`","emails":[{"value":"a@x"}]}`))
		wantRefusal(t, "long name", err, http.StatusConflict, TypeUniqueness)
		if strings.Contains(err.Error(), strings.Repeat("a", 65)) {
			t.Errorf("detail: %v", err)
		}
	})
}

// TestUnitSCIMUsersGetAndList: every user is readable, administrators and
// built-in users included; the list is in name order, counts every match
// and returns the window; the userName lookup finds a name in any letter
// case with one read; excludedAttributes=groups leaves groups out of the
// answer and not out of the filter.
func TestUnitSCIMUsersGetAndList(t *testing.T) {
	w := newWorld(t)
	for _, name := range []string{"carol", "bob", "alice"} {
		w.seed(t, name)
	}
	if _, err := w.users.Replace(w.ctx, "bob", body(t, `{"active":false}`)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"admin", "ANONYMOUS", "Root", "viagroup", "Alice"} {
		got, err := w.users.Get(w.ctx, name, nil)
		if err != nil || got["id"] != model.FoldUsername(name) || got["userName"] != got["id"] {
			t.Errorf("Get(%s) = %s, %v", name, asJSON(got), err)
		}
	}
	if got, _ := w.users.Get(w.ctx, "admin", nil); got["emails"] != nil || got["groups"] != nil {
		t.Errorf("a user without an address or a group: %s", asJSON(got))
	}
	if got, _ := w.users.Get(w.ctx, "alice", []string{" Groups"}); got["groups"] != nil || got["emails"] == nil {
		t.Errorf("excludedAttributes=groups: %s", asJSON(got))
	}
	if got, _ := w.users.Get(w.ctx, "alice", []string{"members", "emails"}); got["groups"] == nil || got["emails"] == nil {
		t.Errorf("another excluded name is ignored: %s", asJSON(got))
	}
	if _, err := w.users.Get(w.ctx, "nobody", nil); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an unknown user: %v", err)
	}

	n := func(v int) *int { return &v }
	all := []string{"admin", "alice", "anonymous", "bob", "carol", "root", "viagroup"}
	for _, c := range []struct {
		name  string
		q     ListRequest
		want  []string
		total int
		start int
	}{
		{"every user, in name order", ListRequest{}, all, 7, 1},
		{"the lookup", ListRequest{Filter: `userName eq "alice"`}, []string{"alice"}, 1, 1},
		{"the lookup in another case", ListRequest{Filter: `USERNAME EQ "ALICE"`}, []string{"alice"}, 1, 1},
		{"the lookup by id", ListRequest{Filter: `id eq "Carol"`}, []string{"carol"}, 1, 1},
		{"the lookup of an unknown name", ListRequest{Filter: `userName eq "nobody"`}, []string{}, 0, 1},
		{"the lookup beyond its one result", ListRequest{Filter: `userName eq "alice"`, StartIndex: n(2)}, []string{}, 1, 2},
		{"the lookup with count 0", ListRequest{Filter: `userName eq "alice"`, Count: n(0)}, []string{}, 1, 1},
		{"active eq false", ListRequest{Filter: `active eq false`}, []string{"bob"}, 1, 1},
		{"a prefix", ListRequest{Filter: `userName sw "a"`}, []string{"admin", "alice", "anonymous"}, 3, 1},
		{"emails.value", ListRequest{Filter: `emails.value eq "CAROL@example.com"`}, []string{"carol"}, 1, 1},
		{"emails[value]", ListRequest{Filter: `emails[value ew "@example.com" and primary eq true]`, Count: n(2)}, []string{"alice", "bob"}, 5, 1},
		{"groups.value is exact", ListRequest{Filter: `groups.value eq "bosses"`}, []string{"viagroup"}, 1, 1},
		{"groups.value in another case", ListRequest{Filter: `groups.value eq "Bosses"`}, []string{}, 0, 1},
		{
			"groups filter with groups excluded",
			ListRequest{Filter: `groups.value eq "joiners"`, Excluded: []string{"groups"}},
			[]string{"alice", "bob", "carol"},
			3, 1,
		},
		{"an ignored attribute matches nothing", ListRequest{Filter: `displayName pr or name.givenName pr`}, []string{}, 0, 1},
		{"startIndex 0", ListRequest{StartIndex: n(0), Count: n(2)}, []string{"admin", "alice"}, 7, 1},
		{"a middle window", ListRequest{StartIndex: n(3), Count: n(3)}, []string{"anonymous", "bob", "carol"}, 7, 3},
		{"the last window", ListRequest{StartIndex: n(6), Count: n(5)}, []string{"root", "viagroup"}, 7, 6},
		{"beyond the end", ListRequest{StartIndex: n(8)}, []string{}, 7, 8},
		{"count 0", ListRequest{Count: n(0)}, []string{}, 7, 1},
		{"a negative count", ListRequest{Count: n(-1)}, []string{}, 7, 1},
	} {
		res, err := w.users.List(w.ctx, c.q)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		got := []string{}
		for _, r := range res.Resources {
			got = append(got, r["userName"].(string)) //nolint:forcetypeassert // a user resource
			if _, has := r["groups"]; has && len(c.q.Excluded) > 0 {
				t.Errorf("%s: groups were returned: %s", c.name, asJSON(r))
			}
		}
		if !slices.Equal(got, c.want) || res.TotalResults != c.total || res.StartIndex != c.start || res.ItemsPerPage != len(c.want) {
			t.Errorf("%s: %v total %d start %d per page %d; want %v total %d start %d",
				c.name, got, res.TotalResults, res.StartIndex, res.ItemsPerPage, c.want, c.total, c.start)
		}
	}
	for _, filter := range []string{`userName eq`, `shoeSize eq 9`, `userName gt 7`, strings.Repeat("a", MaxFilterLength+1)} {
		_, err := w.users.List(w.ctx, ListRequest{Filter: filter})
		wantRefusal(t, "filter", err, http.StatusBadRequest, TypeInvalidFilter)
	}
}

// TestUnitSCIMUsersExternalID: a user's externalId is stored, returned,
// found by a filter with regard to case, and changed or removed like a
// group's (captured on JFrog 7.184.0, whose PATCH refuses it). Two users may
// have the same one, and it names nobody: a read by it finds no user.
func TestUnitSCIMUsersExternalID(t *testing.T) {
	w := newWorld(t)
	w.seed(t, "without")
	plain := w.stored(t, "without")
	for _, name := range []string{"ada", "bob"} {
		got, err := w.users.Create(w.ctx, body(t, `{"userName":"`+name+`","externalId":"Ext-1"}`))
		if err != nil || got["externalId"] != "Ext-1" || w.stored(t, name).ExternalID != "Ext-1" {
			t.Fatalf("created %s, %v", asJSON(got), err)
		}
	}
	find := func(filter string) []string {
		t.Helper()
		res, err := w.users.List(w.ctx, ListRequest{Filter: filter})
		if err != nil {
			t.Fatalf("%s: %v", filter, err)
		}
		names := []string{}
		for _, r := range res.Resources {
			names = append(names, r["id"].(string)) //nolint:forcetypeassert // a user resource
		}
		return names
	}
	for filter, want := range map[string][]string{
		`externalId eq "Ext-1"`:                       {"ada", "bob"},
		`EXTERNALID eq "Ext-1" and userName eq "bob"`: {"bob"},
		`externalId eq "ext-1"`:                       {},
		`externalId pr`:                               {"ada", "bob"},
	} {
		if got := find(filter); !slices.Equal(got, want) {
			t.Errorf("%s finds %v, want %v", filter, got, want)
		}
	}
	if _, err := w.users.Get(w.ctx, "Ext-1", nil); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a read by the externalId: %v", err)
	}
	put := func(src string) func() (Resource, error) {
		return func() (Resource, error) { return w.users.Replace(w.ctx, "ada", body(t, src)) }
	}
	patch := func(src string) func() (Resource, error) {
		return func() (Resource, error) { return w.users.Patch(w.ctx, "ada", ops(t, src)) }
	}
	for _, c := range []struct {
		name   string
		do     func() (Resource, error)
		want   string
		writes int
	}{
		{"a PUT without it", put(`{"active":true}`), "Ext-1", 0},
		{"a PUT of the same", put(`{"externalId":"Ext-1"}`), "Ext-1", 0},
		{"a PUT of another, with an address, in one write", put(`{"externalId":"ext-1","emails":[{"value":"ada@x"}]}`), "ext-1", 1},
		{"a PATCH of another attribute", patch(`[{"op":"replace","path":"active","value":true}]`), "ext-1", 0},
		{"a PATCH with a path", patch(`[{"op":"replace","path":"externalId","value":"e-2"}]`), "e-2", 1},
		{"a pathless PATCH", patch(`[{"op":"add","value":{"externalId":"e-3"}}]`), "e-3", 1},
		{"a PATCH that removes it", patch(`[{"op":"remove","path":"externalId"}]`), "", 1},
	} {
		w.db.updates = 0
		got, err := c.do()
		returned, _ := got["externalId"].(string)
		if _, has := got["externalId"]; err != nil || returned != c.want || has != (c.want != "") ||
			w.stored(t, "ada").ExternalID != c.want || w.db.updates != c.writes {
			t.Errorf("%s: answered %s, %v; stored %q after %d writes; want %q after %d",
				c.name, asJSON(got), err, w.stored(t, "ada").ExternalID, w.db.updates, c.want, c.writes)
		}
	}
	if u := w.stored(t, "bob"); u.ExternalID != "Ext-1" {
		t.Errorf("bob's externalId became %q", u.ExternalID)
	}
	if got, err := w.users.Get(w.ctx, "without", nil); err != nil || got["externalId"] != nil || !reflect.DeepEqual(w.stored(t, "without"), plain) {
		t.Errorf("a user without one: %s, %v", asJSON(got), err)
	}
}

// TestUnitSCIMUsersReplace: a PUT changes the address and the status, each
// only when the body carries it, and nothing else of the user (research 45
// SR-09); it never creates, never renames (SR-05) and follows owner
// decision 50 for active (SR-07).
// TestUnitSCIMUsersKeepSignInPending: no SCIM update sets or clears the
// sign-in mark; a deactivation and reactivation is not a sign-in (P22 owner
// decision 50, SR-31).
func TestUnitSCIMUsersKeepSignInPending(t *testing.T) {
	w := newWorld(t)
	w.seed(t, "pending")
	w.seed(t, "signed")
	u := w.stored(t, "signed")
	u.SignInPending = false
	if err := w.db.Store.Users().Update(w.ctx, u); err != nil {
		t.Fatal(err)
	}
	patch := func(op string) []Operation { return ops(t, "["+op+"]") }
	for name, want := range map[string]bool{"pending": true, "signed": false} {
		steps := map[string]func() error{
			"PUT": func() error {
				_, err := w.users.Replace(w.ctx, name, body(t, `{"userName":"`+name+`","emails":[{"value":"put@example.com"}]}`))
				return err
			},
			"PATCH attribute": func() error {
				_, err := w.users.Patch(w.ctx, name, patch(`{"op":"replace","path":"emails[type eq \"work\"].value","value":"patch@example.com"}`))
				return err
			},
			"active false then true": func() error {
				if _, err := w.users.Patch(w.ctx, name, patch(`{"op":"replace","value":{"active":false}}`)); err != nil {
					return err
				}
				if w.stored(t, name).Status != model.UserDisabled {
					return errors.New("the deactivation stored nothing")
				}
				_, err := w.users.Replace(w.ctx, name, body(t, `{"active":true}`))
				return err
			},
		}
		for step, do := range steps {
			if err := do(); err != nil {
				t.Fatalf("%s %s: %v", name, step, err)
			}
			if got := w.stored(t, name); got.SignInPending != want || got.Status != model.UserEnabled {
				t.Fatalf("%s after %s: SignInPending %v, status %s; want %v, enabled", name, step, got.SignInPending, got.Status, want)
			}
		}
	}
}

func TestUnitSCIMUsersReplace(t *testing.T) {
	w := newWorld(t)
	w.seed(t, "alice")
	// What a PUT must leave alone.
	u := w.stored(t, "alice")
	u.Groups, u.ProfileUpdatable, u.DisableUIAccess = []string{"devs", "joiners"}, true, true
	u.Roles.PolicyManager, u.PasswordHash = true, []byte("hash")
	if err := w.db.Store.Users().Update(w.ctx, u); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, body string
		email      string
		status     model.UserStatus
		writes     int
	}{
		{"nothing sent", `{}`, "alice@example.com", model.UserEnabled, 0},
		{"the stored state", `{"id":"alice","userName":"ALICE","active":true,"emails":[{"value":"alice@example.com","primary":true}]}`, "alice@example.com", model.UserEnabled, 0},
		{"the email", `{"userName":"alice","emails":[{"value":"new@example.com"}]}`, "new@example.com", model.UserEnabled, 1},
		{"active false", `{"active":false,"password":"x","groups":[],"admin":true}`, "new@example.com", model.UserDisabled, 1},
		{"active false again", `{"active":false}`, "new@example.com", model.UserDisabled, 0},
		{"both", `{"active":true,"emails":[{"value":"both@example.com","type":"work"}]}`, "both@example.com", model.UserEnabled, 2},
	} {
		w.db.updates = 0
		got, err := w.users.Replace(w.ctx, "Alice", body(t, c.body))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		after := w.stored(t, "alice")
		if after.Email != c.email || after.Status != c.status || w.db.updates != c.writes {
			t.Errorf("%s: stored %q %s after %d writes; want %q %s after %d",
				c.name, after.Email, after.Status, w.db.updates, c.email, c.status, c.writes)
		}
		if got["active"] != (c.status != model.UserDisabled) || got["id"] != "alice" ||
			asJSON(got["emails"]) != `[{"primary":true,"value":"`+c.email+`"}]` {
			t.Errorf("%s: answered %s", c.name, asJSON(got))
		}
		after.Email, after.Status = u.Email, u.Status
		if !reflect.DeepEqual(after, u) {
			t.Errorf("%s: more than the email and the status changed:\n got %+v\nwant %+v", c.name, after, u)
		}
	}
	t.Run("a locked or invited user reads active and true changes neither", func(t *testing.T) {
		for _, status := range []model.UserStatus{model.UserLocked, model.UserInvited} {
			u := w.stored(t, "alice")
			u.Status = status
			if err := w.db.Store.Users().Update(w.ctx, u); err != nil {
				t.Fatal(err)
			}
			got, err := w.users.Replace(w.ctx, "alice", body(t, `{"active":true}`))
			if err != nil || got["active"] != true || w.stored(t, "alice").Status != status {
				t.Errorf("%s, active true: %s, %v; stored %s", status, asJSON(got), err, w.stored(t, "alice").Status)
			}
			got, err = w.users.Replace(w.ctx, "alice", body(t, `{"active":false}`))
			if err != nil || got["active"] != false || w.stored(t, "alice").Status != model.UserDisabled {
				t.Errorf("%s, active false: %s, %v; stored %s", status, asJSON(got), err, w.stored(t, "alice").Status)
			}
		}
	})
	t.Run("refusals change nothing", func(t *testing.T) {
		before := w.stored(t, "alice")
		for name, c := range map[string]struct {
			body     string
			scimType string
		}{
			"another userName":       {`{"userName":"alicia","active":true}`, TypeMutability},
			"another id":             {`{"id":"alicia","userName":"alice","active":true}`, TypeMutability},
			"an empty emails list":   {`{"active":true,"emails":[]}`, TypeInvalidValue},
			"an empty address":       {`{"active":true,"emails":[{"value":""}]}`, TypeInvalidValue},
			"active of another type": {`{"active":"false"}`, TypeInvalidValue},
		} {
			_, err := w.users.Replace(w.ctx, "alice", body(t, c.body))
			wantRefusal(t, name, err, http.StatusBadRequest, c.scimType)
		}
		if after := w.stored(t, "alice"); !reflect.DeepEqual(after, before) {
			t.Errorf("a refused PUT changed the user: %+v", after)
		}
		if _, err := w.users.Replace(w.ctx, "nobody", body(t, `{"userName":"nobody","emails":[{"value":"n@x"}]}`)); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("a PUT of an unknown name: %v", err)
		}
		if _, err := w.db.Store.Users().Get(w.ctx, "nobody"); !errors.Is(err, kernel.ErrNotFound) {
			t.Error("a PUT created a user")
		}
	})
}

// TestUnitSCIMUsersPatch: each user form research 45 SR-10 accepts changes
// the user as a PUT of the result would, an ignored attribute changes
// nothing, each refusal has its scimType, and a request is applied whole or
// not at all.
func TestUnitSCIMUsersPatch(t *testing.T) {
	w := newWorld(t)
	w.seed(t, "alice")
	for _, c := range []struct {
		name, ops string
		email     string
		active    bool
		writes    int
	}{
		{"replace with a path", `[{"op":"replace","path":"active","value":false}]`, "alice@example.com", false, 1},
		{"pathless replace with a value object", `[{"op":"replace","value":{"active":true}}]`, "alice@example.com", true, 1},
		{"Replace capitalised with the string False", `[{"op":"Replace","path":"active","value":"False"}]`, "alice@example.com", false, 1},
		{"add with the string True", `[{"op":"Add","path":"active","value":"True"}]`, "alice@example.com", true, 1},
		{"the email by a value path", `[{"op":"Replace","path":"emails[type eq \"work\"].value","value":"work@example.com"}]`, "work@example.com", true, 1},
		{"the email by the value path again", `[{"op":"Replace","path":"emails[type eq \"work\"].value","value":"work2@example.com"}]`, "work2@example.com", true, 1},
		{"the email by a replace of emails", `[{"op":"replace","path":"emails","value":[{"value":"list@example.com","primary":true}]}]`, "list@example.com", true, 1},
		{"the email pathless with a path as its key", `[{"op":"replace","value":{"emails[type eq \"work\"].value":"key@example.com","active":false}}]`, "key@example.com", false, 2},
		{"userName and id with the same name", `[{"op":"replace","value":{"userName":"ALICE","id":"Alice","active":true}}]`, "key@example.com", true, 1},
		{"ignored attributes", `[{"op":"replace","path":"name.givenName","value":"A"},{"op":"add","path":"` + enterpriseUser + `:manager","value":{"value":"x"}},{"op":"replace","value":{"displayName":"A","password":"p","meta":{"x":1}}}]`, "key@example.com", true, 0},
		{"no operations", `[]`, "key@example.com", true, 0},
		{"a remove that matches nothing", `[{"op":"remove","path":"emails[type eq \"home\"]"}]`, "key@example.com", true, 0},
	} {
		w.db.updates = 0
		got, err := w.users.Patch(w.ctx, "ALICE", ops(t, c.ops))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		after := w.stored(t, "alice")
		if after.Email != c.email || active(after) != c.active || w.db.updates != c.writes {
			t.Errorf("%s: stored %q active %v after %d writes; want %q %v after %d",
				c.name, after.Email, active(after), w.db.updates, c.email, c.active, c.writes)
		}
		want := `{"active":` + fmt.Sprint(c.active) + `,"emails":[{"primary":true,"value":"` + c.email + `"}],"groups":[{"value":"joiners"}],"id":"alice",` +
			`"meta":{"resourceType":"User"},"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"alice"}`
		if asJSON(got) != want {
			t.Errorf("%s: answered\n got %s\nwant %s", c.name, asJSON(got), want)
		}
	}
	before := w.stored(t, "alice")
	for name, c := range map[string]struct {
		ops      string
		scimType string
	}{
		"an unknown path":              {`[{"op":"replace","path":"shoeSize","value":9}]`, TypeInvalidPath},
		"groups":                       {`[{"op":"add","path":"groups","value":[{"value":"bosses"}]}]`, TypeMutability},
		"a wrong-typed value":          {`[{"op":"replace","path":"active","value":"maybe"}]`, TypeInvalidValue},
		"a remove of active":           {`[{"op":"remove","path":"active"}]`, TypeMutability},
		"a remove of userName":         {`[{"op":"remove","path":"userName"}]`, TypeMutability},
		"a remove of emails":           {`[{"op":"remove","path":"emails"}]`, TypeMutability},
		"emails replaced by nothing":   {`[{"op":"replace","path":"emails","value":[]}]`, TypeMutability},
		"an empty address":             {`[{"op":"replace","path":"emails[type eq \"work\"].value","value":""}]`, TypeInvalidValue},
		"a pathless remove":            {`[{"op":"remove"}]`, TypeNoTarget},
		"another userName":             {`[{"op":"replace","path":"userName","value":"alicia"}]`, TypeMutability},
		"another id":                   {`[{"op":"replace","value":{"id":"alicia"}}]`, TypeMutability},
		"an op that is not one":        {`[{"op":"move","path":"active","value":true}]`, TypeInvalidSyntax},
		"the second of two is refused": {`[{"op":"replace","path":"active","value":false},{"op":"replace","path":"shoeSize","value":9}]`, TypeInvalidPath},
		"the second of two cannot be applied": {
			`[{"op":"replace","path":"active","value":false},{"op":"add","path":"emails[type eq \"x\" or type eq \"y\"].display","value":"d"}]`, TypeNoTarget,
		},
	} {
		_, err := w.users.Patch(w.ctx, "alice", ops(t, c.ops))
		wantRefusal(t, name, err, http.StatusBadRequest, c.scimType)
	}
	if after := w.stored(t, "alice"); !reflect.DeepEqual(after, before) {
		t.Errorf("a refused PATCH changed the user:\n got %+v\nwant %+v", after, before)
	}
	many := make([]Operation, MaxPatchOperations+1)
	for i := range many {
		many[i] = Operation{Op: "replace", Path: "active", Value: true}
	}
	_, err := w.users.Patch(w.ctx, "alice", many)
	wantRefusal(t, "over the operation bound", err, http.StatusRequestEntityTooLarge, "")
	if _, err := w.users.Patch(w.ctx, "nobody", ops(t, `[{"op":"replace","path":"active","value":false}]`)); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a PATCH of an unknown name: %v", err)
	}
}

// TestUnitSCIMUsersDelete: a delete removes the user, and its repeat finds
// none (research 45 SR-11, SR-19).
func TestUnitSCIMUsersDelete(t *testing.T) {
	w := newWorld(t)
	w.seed(t, "alice")
	if err := w.users.Delete(w.ctx, "ALICE"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Store.Users().Get(w.ctx, "alice"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("the user is still stored: %v", err)
	}
	if err := w.users.Delete(w.ctx, "alice"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a repeated delete: %v", err)
	}
}

// TestUnitSCIMUsersProtected: SCIM writes no administrator, no effective
// administrator through a group and no built-in user (owner decision 41,
// research 45 SR-12). Each write answers 403 without a scimType and changes
// nothing, even one that would change nothing anyway; a read of each
// succeeds. A membership of a group that is gone grants nothing.
func TestUnitSCIMUsersProtected(t *testing.T) {
	w := newWorld(t)
	for _, name := range []string{"root", "viagroup", "admin", "anonymous", "ADMIN"} {
		before := w.stored(t, model.FoldUsername(name))
		for write, call := range map[string]func() error{
			"PUT": func() error {
				_, err := w.users.Replace(w.ctx, name, body(t, `{"active":false,"emails":[{"value":"x@example.com"}]}`))
				return err
			},
			"PUT of nothing": func() error { _, err := w.users.Replace(w.ctx, name, body(t, `{}`)); return err },
			"PATCH": func() error {
				_, err := w.users.Patch(w.ctx, name, ops(t, `[{"op":"replace","path":"active","value":false}]`))
				return err
			},
			"PATCH of an ignored attribute": func() error {
				_, err := w.users.Patch(w.ctx, name, ops(t, `[{"op":"replace","path":"displayName","value":"x"}]`))
				return err
			},
			"DELETE": func() error { return w.users.Delete(w.ctx, name) },
		} {
			wantRefusal(t, write+" "+name, call(), http.StatusForbidden, "")
		}
		if after := w.stored(t, before.Name); !reflect.DeepEqual(after, before) {
			t.Errorf("%s changed: %+v", name, after)
		}
		if _, err := w.users.Get(w.ctx, name, nil); err != nil {
			t.Errorf("Get(%s): %v", name, err)
		}
	}
	// The refusal does not say which rule refused.
	_, errAdmin := w.users.Replace(w.ctx, "root", body(t, `{}`))
	_, errBuiltin := w.users.Replace(w.ctx, "anonymous", body(t, `{}`))
	if errAdmin.Error() != errBuiltin.Error() {
		t.Errorf("the refusals differ: %v and %v", errAdmin, errBuiltin)
	}

	// viagroup's only claim is its group: when the store no longer has it,
	// the membership grants nothing and the write goes through.
	w.db.fail = "groups.gone"
	if _, err := w.users.Replace(w.ctx, "viagroup", body(t, `{"active":false}`)); err != nil {
		t.Errorf("a member of a group that is gone: %v", err)
	}
	w.db.fail = ""
}

// TestUnitSCIMUsersRecheck: a write admits its caller again inside the
// transaction, so a credential that no longer holds, or a scope that covers
// another action, writes nothing.
func TestUnitSCIMUsersRecheck(t *testing.T) {
	w := newWorld(t)
	w.seed(t, "alice")
	before := w.stored(t, "alice")
	writes := func(ctx context.Context) map[string]error {
		out := map[string]error{}
		_, out["create"] = w.users.Create(ctx, body(t, `{"userName":"late","emails":[{"value":"l@x"}]}`))
		_, out["replace"] = w.users.Replace(ctx, "alice", body(t, `{"active":false}`))
		_, out["patch"] = w.users.Patch(ctx, "alice", ops(t, `[{"op":"replace","path":"active","value":false}]`))
		out["delete"] = w.users.Delete(ctx, "alice")
		return out
	}
	unchanged := func(what string) {
		t.Helper()
		if after := w.stored(t, "alice"); !reflect.DeepEqual(after, before) {
			t.Errorf("%s: alice changed: %+v", what, after)
		}
		if _, err := w.db.Store.Users().Get(w.ctx, "late"); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: a user was created", what)
		}
	}

	w.auth.CurrentFunc = func(context.Context, kernel.Principal) (kernel.Principal, error) {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	for name, err := range writes(w.ctx) {
		if !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("%s with a revoked credential: %v", name, err)
		}
	}
	unchanged("a revoked credential")
	w.auth.CurrentFunc = nil

	// Each write asks for its own action: a read scope writes nothing, a
	// write scope does not delete and a delete scope does not write.
	for scope, admits := range map[string][]string{
		"system:identities:r": nil,
		"system:identities:d": {"delete"},
	} {
		for name, err := range writes(kernel.WithPrincipal(t.Context(), scoped(t, scope))) {
			if slices.Contains(admits, name) {
				continue
			}
			if !errors.Is(err, kernel.ErrForbidden) {
				t.Errorf("%s with %s: %v", name, scope, err)
			}
		}
	}
	if err := w.users.Delete(kernel.WithPrincipal(t.Context(), scoped(t, "system:identities:w")), "alice"); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("delete with a write scope: %v", err)
	}
	if _, err := w.db.Store.Users().Get(w.ctx, "late"); !errors.Is(err, kernel.ErrNotFound) {
		t.Error("a user was created without the write scope")
	}
}

// TestUnitSCIMUsersWritesAreAtomic: a PUT that changes the address and the
// status makes two writes in one transaction; when the store fails the
// second, neither is stored. The same holds for a create with active false.
func TestUnitSCIMUsersWritesAreAtomic(t *testing.T) {
	w := newWorld(t)
	w.seed(t, "alice")
	before := w.stored(t, "alice")
	w.db.updates, w.db.failUpdate = 0, 2
	_, err := w.users.Replace(w.ctx, "alice", body(t, `{"active":false,"emails":[{"value":"new@example.com"}]}`))
	if !errors.Is(err, errBoom) || w.db.updates != 2 {
		t.Fatalf("the PUT returned %v after %d writes, want the store's error on the second", err, w.db.updates)
	}
	if after := w.stored(t, "alice"); !reflect.DeepEqual(after, before) {
		t.Errorf("half of the PUT was stored:\n got %+v\nwant %+v", after, before)
	}

	w.db.updates, w.db.failUpdate = 0, 2
	_, err = w.users.Patch(w.ctx, "alice", ops(t, `[{"op":"replace","value":{"active":false,"emails":[{"value":"new@example.com"}]}}]`))
	if !errors.Is(err, errBoom) {
		t.Fatalf("the PATCH returned %v", err)
	}
	if after := w.stored(t, "alice"); !reflect.DeepEqual(after, before) {
		t.Errorf("half of the PATCH was stored: %+v", after)
	}

	// A create with active false creates and then disables: when the
	// second write fails, no user is left.
	w.db.updates, w.db.failUpdate = 0, 1
	_, err = w.users.Create(w.ctx, body(t, `{"userName":"half","active":false,"emails":[{"value":"h@example.com"}]}`))
	if !errors.Is(err, errBoom) {
		t.Fatalf("the create returned %v", err)
	}
	if _, err := w.db.Store.Users().Get(w.ctx, "half"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a half-created user was stored: %v", err)
	}
	w.db.failUpdate = 0
}

// TestUnitSCIMUsersStoreFailures: a store error is returned as it is, for
// the handler to log and answer as a server error; it is never worded as a
// refusal.
func TestUnitSCIMUsersStoreFailures(t *testing.T) {
	w := newWorld(t)
	w.seed(t, "alice")
	for fail, calls := range map[string][]func() error{
		"guard": {
			func() error {
				_, err := w.users.Create(w.ctx, body(t, `{"userName":"x","emails":[{"value":"x@x"}]}`))
				return err
			},
			func() error { _, err := w.users.Replace(w.ctx, "alice", body(t, `{}`)); return err },
			func() error { return w.users.Delete(w.ctx, "alice") },
		},
		"users.get": {
			func() error { _, err := w.users.Get(w.ctx, "alice", nil); return err },
			func() error { _, err := w.users.List(w.ctx, ListRequest{Filter: `userName eq "alice"`}); return err },
			func() error { _, err := w.users.Replace(w.ctx, "alice", body(t, `{}`)); return err },
			func() error { return w.users.Delete(w.ctx, "alice") },
		},
		"users.list": {
			func() error { _, err := w.users.List(w.ctx, ListRequest{}); return err },
		},
		"groups.get": {
			func() error { _, err := w.users.Replace(w.ctx, "alice", body(t, `{}`)); return err },
			func() error { return w.users.Delete(w.ctx, "alice") },
		},
		"users.delete": {
			func() error { return w.users.Delete(w.ctx, "alice") },
		},
		"users.update": {
			func() error { _, err := w.users.Replace(w.ctx, "alice", body(t, `{"active":false}`)); return err },
			func() error {
				_, err := w.users.Replace(w.ctx, "alice", body(t, `{"emails":[{"value":"n@x"}]}`))
				return err
			},
		},
	} {
		w.db.fail = fail
		for i, call := range calls {
			err := call()
			var ae *apierror.Error
			if !errors.Is(err, errBoom) || errors.As(err, &ae) {
				t.Errorf("%s, call %d: %v, want the store's error", fail, i, err)
			}
		}
	}
	w.db.fail = ""
	if _, err := w.users.Get(w.ctx, "alice", nil); err != nil {
		t.Fatalf("alice is gone: %v", err)
	}
	// The read that follows a write, which builds the answer: the write is
	// rolled back with it.
	w.db.gets, w.db.failGet = 0, 3
	if _, err := w.users.Replace(w.ctx, "alice", body(t, `{"active":false}`)); !errors.Is(err, errBoom) || active(w.stored(t, "alice")) != true {
		t.Errorf("a failing read after the PUT: %v, stored %s", err, w.stored(t, "alice").Status)
	}
	w.db.gets, w.db.failGet = 0, 1
	if _, err := w.users.Create(w.ctx, body(t, `{"userName":"y","emails":[{"value":"y@x"}]}`)); !errors.Is(err, errBoom) {
		t.Errorf("a failing read after the create: %v", err)
	}
	w.db.failGet = 0
	if _, err := w.db.Store.Users().Get(w.ctx, "y"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("the create was not rolled back: %v", err)
	}
}

// TestUnitSCIMUsersRefusalMapping: the identity service's refusals become
// SCIM's, and no detail repeats the service's own wording, which quotes the
// value it refused.
func TestUnitSCIMUsersRefusalMapping(t *testing.T) {
	wantRefusal(t, "exists", refusal(fmt.Errorf("%w: user %q", identity.ErrExists, "x"), "a user"), http.StatusConflict, TypeUniqueness)
	wantRefusal(t, "protected", refusal(fmt.Errorf("%w: %w: built-in", identity.ErrInvalid, identity.ErrProtected), "the user"), http.StatusForbidden, "")
	err := refusal(fmt.Errorf("%w: user name %q is not valid", identity.ErrInvalid, "se/cret"), "the user")
	wantRefusal(t, "invalid", err, http.StatusBadRequest, TypeInvalidValue)
	if strings.Contains(err.Error(), "se/cret") {
		t.Errorf("the detail repeats the refused value: %v", err)
	}
	if got := refusal(errBoom, "the user"); !errors.Is(got, errBoom) {
		t.Errorf("another error became %v", got)
	}
}

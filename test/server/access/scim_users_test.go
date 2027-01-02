package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	scimUsers = scimBase + "/Users"
	// scimDevPassword is the password scimWorld gives the user dev.
	scimDevPassword = "Scim-dev-pass-1"
	scimDeactivate  = `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],` +
		`"Operations":[{"op":"replace","path":"active","value":false}]}`
)

// scimRouter is a router over rt's services, tuned by the caller: a wrapped
// store, a captured log or a small body cap.
func scimRouter(rt *harness.Runtime, tune func(*harness.Config)) http.Handler {
	cfg := harness.Config{
		Store: rt.Store, Auth: rt.Auth, Tokens: rt.Tokens, Blobs: rt.Blobs, Keys: rt.Keys,
		AllowBasicAuthTokens: true, Logger: slog.New(slog.DiscardHandler),
	}
	tune(&cfg)
	return harness.Router(cfg)
}

// scimCall sends a SCIM request and returns the recorder.
func scimCall(t *testing.T, h http.Handler, method, path string, creds map[string]string, body string) *httptest.ResponseRecorder {
	t.Helper()
	headers := map[string]string{}
	for k, v := range creds {
		headers[k] = v
	}
	if body != "" {
		headers["Content-Type"] = "application/scim+json"
	}
	return do(t, h, method, path, headers, body)
}

// scimOK sends a SCIM request that must answer want, and returns its body
// decoded when it has one.
func scimOK(t *testing.T, h http.Handler, method, path string, creds map[string]string, body string, want int) map[string]any {
	t.Helper()
	rec := scimCall(t, h, method, path, creds, body)
	if rec.Code != want {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, rec.Code, want, rec.Body)
	}
	if rec.Body.Len() == 0 {
		return nil
	}
	if got := rec.Header().Get("Content-Type"); got != "application/scim+json" {
		t.Errorf("%s %s: Content-Type %q, want application/scim+json", method, path, got)
	}
	return decodeObject(t, rec.Body.String())
}

// scimRefused asserts the SCIM error body of research 45 SR-04: schemas,
// status as a string, a detail, and scimType exactly when one is given.
func scimRefused(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, scimType string) {
	t.Helper()
	if rec.Code != status || rec.Header().Get("Content-Type") != "application/scim+json" {
		t.Errorf("%s: %d %q, want %d application/scim+json: %s", what, rec.Code, rec.Header().Get("Content-Type"), status, rec.Body)
		return
	}
	got := decodeObject(t, rec.Body.String())
	detail, _ := got["detail"].(string)
	want := map[string]any{
		"schemas": []any{"urn:ietf:params:scim:api:messages:2.0:Error"},
		"status":  fmt.Sprint(status),
		"detail":  detail,
	}
	if scimType != "" {
		want["scimType"] = scimType
	}
	if detail == "" || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: body %v, want %v with a detail", what, got, want)
	}
}

// scimUserBody is a create or replace body for name. It carries a password,
// as a provisioning client's does, which the server must drop.
func scimUserBody(name, email string) string {
	return `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"` + name +
		`","password":"Sent-By-The-IdP-1","emails":[{"value":"` + email + `","type":"work","primary":true}]}`
}

// seedUser stores u, enabled and internal unless it says otherwise.
func (w scimWorldT) seedUser(t *testing.T, u accesstest.User) {
	t.Helper()
	if u.Email == "" {
		u.Email = u.Name + "@example.com"
	}
	if u.Realm == "" {
		u.Realm = "internal"
	}
	if u.Status == "" {
		u.Status = "enabled"
	}
	if err := w.rt.Store.Users().Create(t.Context(), u); err != nil {
		t.Fatalf("seed %s: %v", u.Name, err)
	}
}

func (w scimWorldT) stored(t *testing.T, name string) accesstest.User {
	t.Helper()
	u, err := w.rt.Store.Users().Get(t.Context(), name)
	if err != nil {
		t.Fatalf("stored %s: %v", name, err)
	}
	return u
}

func (w scimWorldT) absent(t *testing.T, name string) {
	t.Helper()
	if u, err := w.rt.Store.Users().Get(t.Context(), name); err == nil {
		t.Errorf("user %s is stored: %+v", name, u)
	}
}

// TestAccSCIMUsersCreate: a token scoped system:identities:w creates a
// user who is internal, enabled, no administrator, in the auto-join groups
// and without a password (research 45 SR-08, owner decision 40). The
// password the body carried signs nobody in and is in no log line.
func TestAccSCIMUsersCreate(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		const sent = "Sent-By-The-IdP-1"
		// The runtime's own readers group is auto-join too; the user joins both.
		if err := w.rt.Store.Groups().Create(t.Context(), accesstest.Group{Name: "everyone", AutoJoin: true}); err != nil {
			t.Fatal(err)
		}
		var log lockedBuffer
		h := scimRouter(w.rt, func(c *harness.Config) {
			c.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
		})
		create := strings.Replace(scimUserBody("Alice", "alice@example.com"), `"password"`, `"externalId":"Ext-Alice","password"`, 1)
		got := scimOK(t, h, http.MethodPost, scimUsers, bearerAuth(w.tokens["w"]), create, http.StatusCreated)
		want := map[string]any{
			"schemas": []any{"urn:ietf:params:scim:schemas:core:2.0:User"},
			"id":      "alice", "userName": "alice", "active": true, "externalId": "Ext-Alice",
			"emails": []any{map[string]any{"value": "alice@example.com", "primary": true}},
			"groups": []any{map[string]any{"value": "everyone"}, map[string]any{"value": "readers"}},
			"meta":   map[string]any{"resourceType": "User"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("created\n got %v\nwant %v", got, want)
		}

		if again := scimOK(t, w.h, http.MethodGet, scimUsers+"/alice", bearerAuth(w.tokens["r"]), "", http.StatusOK); !reflect.DeepEqual(again, want) {
			t.Errorf("read back\n got %v\nwant %v", again, want)
		}

		view := decodeObject(t, ldapCall(t, w.h, http.MethodGet, "/access/api/v2/users/alice", w.admin, "", http.StatusOK))
		for field, value := range map[string]any{
			"username": "alice", "email": "alice@example.com", "realm": "internal", "status": "enabled",
			"admin": false, "internal_password_disabled": true, "groups": []any{"everyone", "readers"},
		} {
			if !reflect.DeepEqual(view[field], value) {
				t.Errorf("Access view %s = %v, want %v", field, view[field], value)
			}
		}
		// The password the body carried signs nobody in, under the user's name or
		// under the externalId. Each name logs in once: more failures would
		// suspend it, which answers 403.
		for _, creds := range [][2]string{{"alice", sent}, {"Ext-Alice", sent}} {
			if rec := do(t, w.h, http.MethodGet, "/access/api/v2/users/alice", basic(creds[0], creds[1]), ""); rec.Code != http.StatusUnauthorized {
				t.Errorf("Basic %s with what the create sent: %d, want 401", creds[0], rec.Code)
			}
		}
		if u := w.stored(t, "alice"); len(u.PasswordHash) != 0 || u.Admin || !u.InternalPasswordDisabled {
			t.Errorf("stored user: hash of %d bytes, admin %v, internal password disabled %v", len(u.PasswordHash), u.Admin, u.InternalPasswordDisabled)
		}
		lines := log.String()
		if !strings.Contains(lines, scimUsers) {
			t.Fatalf("the request was not logged, so the log proves nothing: %q", lines)
		}
		if strings.Contains(lines, sent) {
			t.Errorf("the log holds the sent password: %s", lines)
		}

		// A create that says active false stores a disabled user.
		off := `{"userName":"idle","active":false,"emails":[{"value":"idle@example.com"}]}`
		if got := scimOK(t, w.h, http.MethodPost, scimUsers, w.admin, off, http.StatusCreated); got["active"] != false {
			t.Errorf("created inactive: %v", got)
		}
		if u := w.stored(t, "idle"); u.Status != accesstest.UserDisabled {
			t.Errorf("idle is stored %s", u.Status)
		}
		// Nothing is invented for a body that lacks what a user needs.
		for name, body := range map[string]string{
			"no userName": `{"emails":[{"value":"x@example.com"}]}`,
			"blank email": `{"userName":"noemail","emails":[{"value":" ","type":"work"}]}`,
			"no value":    `{"userName":"noemail","emails":[{"type":"work"}]}`,
		} {
			scimRefused(t, name, scimCall(t, w.h, http.MethodPost, scimUsers, w.admin, body), http.StatusBadRequest, "invalidValue")
		}
		w.absent(t, "noemail")
	})
}

// TestAccSCIMUsersWithoutEmail: a create without emails, or with an empty
// list, answers 201 and stores a user without an address, as captured on
// JFrog 7.184.0. Every read and later write serves that user, and the user
// routes go on requiring an email.
func TestAccSCIMUsersWithoutEmail(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		write := bearerAuth(w.tokens["w"])
		for name, emails := range map[string]string{"nobox": "", "emptybox": `,"emails":[]`} {
			path := scimUsers + "/" + name
			want := map[string]any{
				"schemas": []any{"urn:ietf:params:scim:schemas:core:2.0:User"},
				"id":      name, "userName": name, "active": true,
				"groups": []any{map[string]any{"value": "readers"}},
				"meta":   map[string]any{"resourceType": "User"},
			}
			for what, got := range map[string]map[string]any{
				"POST": scimOK(t, w.h, http.MethodPost, scimUsers, write, `{"userName":"`+name+`"`+emails+`}`, http.StatusCreated),
				"GET":  scimOK(t, w.h, http.MethodGet, path, bearerAuth(w.tokens["r"]), "", http.StatusOK),
				"PUT":  scimOK(t, w.h, http.MethodPut, path, write, `{"userName":"`+name+`"`+emails+`}`, http.StatusOK),
				"PATCH": scimOK(t, w.h, http.MethodPatch, path, write,
					scimPatch(`{"op":"replace","path":"active","value":true}`), http.StatusOK),
			} {
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s %s\n got %v\nwant %v", what, name, got, want)
				}
			}
			view := decodeObject(t, ldapCall(t, w.h, http.MethodGet, "/access/api/v2/users/"+name, w.admin, "", http.StatusOK))
			if view["email"] != "" || view["internal_password_disabled"] != true || view["admin"] != false {
				t.Errorf("Access view of %s: %v", name, view)
			}
			// An address given later is stored and is not cleared again.
			scimOK(t, w.h, http.MethodPut, path, write, scimUserBody(name, name+"@example.com"), http.StatusOK)
			scimRefused(t, "clear", scimCall(t, w.h, http.MethodPut, path, write, `{"emails":[]}`), http.StatusBadRequest, "invalidValue")
			if u := w.stored(t, name); u.Email != name+"@example.com" {
				t.Errorf("%s is stored with the address %q", name, u.Email)
			}
		}
		rec := do(t, w.h, http.MethodPost, "/access/api/v2/users", jsonHeaders(w.admin), `{"username":"restnobox","internal_password_disabled":true}`)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("a user route without an email: %d, want 400: %s", rec.Code, rec.Body)
		}
		w.absent(t, "restnobox")
	})
}

// TestAccSCIMUsersCreateConflict: a name that is taken, in any letter case
// and in any realm, answers 409 uniqueness and changes nothing.
func TestAccSCIMUsersCreateConflict(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		w.seedUser(t, accesstest.User{Name: "carol", PasswordHash: []byte("hash")})
		w.seedUser(t, accesstest.User{Name: "dirk", Realm: "ldap"})
		for _, c := range []struct{ send, existing string }{{"carol", "carol"}, {"CAROL", "carol"}, {"dirk", "dirk"}, {"Dirk", "dirk"}} {
			before, err := json.Marshal(w.stored(t, c.existing))
			if err != nil {
				t.Fatal(err)
			}
			rec := scimCall(t, w.h, http.MethodPost, scimUsers, bearerAuth(w.tokens["w"]), scimUserBody(c.send, "other@example.com"))
			scimRefused(t, "create "+c.send, rec, http.StatusConflict, "uniqueness")
			after, err := json.Marshal(w.stored(t, c.existing))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Errorf("create %s changed the stored user:\n%s\n%s", c.send, before, after)
			}
		}
	})
}

// scimNames are the ids of a list answer's resources, in order.
func scimNames(t *testing.T, list map[string]any) []string {
	t.Helper()
	resources, ok := list["Resources"].([]any)
	if !ok {
		t.Fatalf("no Resources array in %v", list)
	}
	names := make([]string, 0, len(resources))
	for _, r := range resources {
		m, _ := r.(map[string]any)
		id, _ := m["id"].(string)
		names = append(names, id)
	}
	return names
}

// TestAccSCIMUsersReadAndList: every user is read, by name in any case and
// in the list; the equality filter finds one; startIndex and count window
// the matches as research 45 SR-13 records while totalResults counts them
// all; excludedAttributes=groups leaves the groups out.
func TestAccSCIMUsersReadAndList(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		if err := w.rt.Store.Groups().Create(t.Context(), accesstest.Group{Name: "devs"}); err != nil {
			t.Fatal(err)
		}
		var all []string
		for i := 1; i <= 25; i++ {
			u := accesstest.User{Name: fmt.Sprintf("u%02d", i)}
			if i == 1 {
				u.Groups = []string{"devs"}
			}
			if i == 9 || i == 12 {
				u.ExternalID = fmt.Sprintf("Ext-%02d", i)
			}
			w.seedUser(t, u)
			all = append(all, u.Name)
		}
		read := bearerAuth(w.tokens["r"])

		one := scimOK(t, w.h, http.MethodGet, scimUsers+"/U01", read, "", http.StatusOK)
		want := map[string]any{
			"schemas": []any{"urn:ietf:params:scim:schemas:core:2.0:User"},
			"id":      "u01", "userName": "u01", "active": true,
			"emails": []any{map[string]any{"value": "u01@example.com", "primary": true}},
			"groups": []any{map[string]any{"value": "devs"}},
			"meta":   map[string]any{"resourceType": "User"},
		}
		if !reflect.DeepEqual(one, want) {
			t.Errorf("GET u01\n got %v\nwant %v", one, want)
		}
		if _, has := scimOK(t, w.h, http.MethodGet, scimUsers+"/u01?excludedAttributes=groups", read, "", http.StatusOK)["groups"]; has {
			t.Error("excludedAttributes=groups: the single read has a groups member")
		}
		// An administrator is read like anyone else.
		if got := scimOK(t, w.h, http.MethodGet, scimUsers+"/admin", read, "", http.StatusOK); got["id"] != "admin" {
			t.Errorf("GET admin: %v", got)
		}
		scimRefused(t, "unknown user", scimCall(t, w.h, http.MethodGet, scimUsers+"/nobody", read, ""), http.StatusNotFound, "")

		// The whole list: every stored user, the seeded 25 among them, in
		// name order.
		whole := scimOK(t, w.h, http.MethodGet, scimUsers, read, "", http.StatusOK)
		names := scimNames(t, whole)
		if total := whole["totalResults"]; total != float64(len(names)) || len(names) < 27 || whole["startIndex"] != float64(1) ||
			whole["itemsPerPage"] != float64(len(names)) || !reflect.DeepEqual(whole["schemas"], []any{"urn:ietf:params:scim:api:messages:2.0:ListResponse"}) {
			t.Errorf("whole list: %d resources in %v", len(names), whole)
		}
		sorted := true
		for i := 1; i < len(names); i++ {
			sorted = sorted && names[i-1] < names[i]
		}
		if !sorted || !strings.Contains(strings.Join(names, ","), "admin") || !strings.Contains(strings.Join(names, ","), "u25") {
			t.Errorf("whole list is not every user in name order: %v", names)
		}

		const seeded = "filter=userName%20sw%20%22u%22"
		for _, c := range []struct {
			name, query        string
			total, start, size int
			ids                []string
			next               bool
		}{
			{"equality", `filter=userName%20eq%20%22u07%22`, 1, 1, 1, []string{"u07"}, false},
			{"equality in another case", `filter=userName%20eq%20%22U07%22`, 1, 1, 1, []string{"u07"}, false},
			{"equality on a name nobody has", `filter=userName%20eq%20%22nobody%22`, 0, 1, 0, []string{}, false},
			{"externalId", `filter=externalId%20eq%20%22Ext-09%22`, 1, 1, 1, []string{"u09"}, false},
			{"externalId in another case", `filter=externalId%20eq%20%22ext-09%22`, 0, 1, 0, []string{}, false},
			{"externalId nobody has", `filter=externalId%20eq%20%22u09%22`, 0, 1, 0, []string{}, false},
			{"any externalId", `filter=externalId%20pr`, 2, 1, 2, []string{"u09", "u12"}, false},
			{"startIndex 0", seeded + "&startIndex=0", 25, 1, 25, all, false},
			{"startIndex 1", seeded + "&startIndex=1", 25, 1, 25, all, false},
			{"startIndex beyond the end", seeded + "&startIndex=26", 25, 26, 0, []string{}, false},
			{"count absent", seeded, 25, 1, 25, all, false},
			{"count 0", seeded + "&count=0", 25, 1, 0, []string{}, false},
			{"count 1", seeded + "&count=1", 25, 1, 1, all[:1], true},
			{"count above the maximum", seeded + "&count=5000", 25, 1, 25, all, false},
			{"a window in the middle", seeded + "&startIndex=6&count=10", 25, 6, 10, all[5:15], true},
			{"the last window", seeded + "&startIndex=21&count=10", 25, 21, 5, all[20:], false},
		} {
			rec := scimCall(t, w.h, http.MethodGet, scimUsers+"?"+c.query, read, "")
			if rec.Code != http.StatusOK {
				t.Errorf("%s: %d: %s", c.name, rec.Code, rec.Body)
				continue
			}
			list := decodeObject(t, rec.Body.String())
			if list["totalResults"] != float64(c.total) || list["startIndex"] != float64(c.start) || list["itemsPerPage"] != float64(c.size) ||
				!reflect.DeepEqual(scimNames(t, list), c.ids) {
				t.Errorf("%s: total %v, start %v, size %v, ids %v; want %d, %d, %d, %v",
					c.name, list["totalResults"], list["startIndex"], list["itemsPerPage"], scimNames(t, list), c.total, c.start, c.size, c.ids)
			}
			link := rec.Header().Get("Link")
			if (link != "") != c.next || (c.next && (!strings.Contains(link, `rel="next"`) || !strings.Contains(link, "filter="))) {
				t.Errorf("%s: Link %q, want a next link %v that keeps the filter", c.name, link, c.next)
			}
		}

		listed := scimOK(t, w.h, http.MethodGet, scimUsers+"?"+seeded+"&count=1", read, "", http.StatusOK)["Resources"].([]any)[0]
		if _, has := listed.(map[string]any)["groups"]; !has {
			t.Errorf("the list leaves out u01's groups unasked: %v", listed)
		}
		excluded := scimOK(t, w.h, http.MethodGet, scimUsers+"?"+seeded+"&excludedAttributes=groups", read, "", http.StatusOK)
		for _, r := range excluded["Resources"].([]any) {
			if _, has := r.(map[string]any)["groups"]; has {
				t.Errorf("excludedAttributes=groups: a listed user has a groups member: %v", r)
			}
		}
	})
}

// TestAccSCIMUsersFilterRefused: a filter that does not parse, names an
// attribute a user does not have, or is longer than research 45 SR-20
// allows answers 400 invalidFilter.
func TestAccSCIMUsersFilterRefused(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		long := "userName%20eq%20%22" + strings.Repeat("a", 1024) + "%22"
		for name, filter := range map[string]string{
			"unbalanced":        "(userName%20eq%20%22a%22",
			"unknown attribute": "shoeSize%20eq%209",
			"too long":          long,
		} {
			rec := scimCall(t, w.h, http.MethodGet, scimUsers+"?filter="+filter, bearerAuth(w.tokens["r"]), "")
			scimRefused(t, name, rec, http.StatusBadRequest, "invalidFilter")
		}
	})
}

// accessView is the Access API's view of a user, less the members a SCIM
// write may change (research 45 SR-09): the email and the status.
func (w scimWorldT) accessView(t *testing.T, name string) map[string]any {
	t.Helper()
	view := decodeObject(t, ldapCall(t, w.h, http.MethodGet, "/access/api/v2/users/"+name, w.admin, "", http.StatusOK))
	delete(view, "email")
	delete(view, "status")
	return view
}

// TestAccSCIMUsersReplace: a PUT changes the email and the status and
// nothing else: the groups, the role flags and the password stay as they
// were, although the body names none of them. A PUT cannot rename, and an
// unknown name answers 404.
func TestAccSCIMUsersReplace(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		if err := w.rt.Store.Groups().Create(t.Context(), accesstest.Group{Name: "devs"}); err != nil {
			t.Fatal(err)
		}
		ldapCall(t, w.h, http.MethodPost, "/access/api/v2/users", w.admin,
			`{"username":"erin","email":"erin@example.com","password":"Erin-first-pass-1","groups":["devs"],`+
				`"profile_updatable":true,"disable_ui_access":true}`, http.StatusCreated)
		stored := w.stored(t, "erin")
		stored.Roles.ResourcesManager, stored.Roles.WatchManager = true, true
		if err := w.rt.Store.Users().Update(t.Context(), stored); err != nil {
			t.Fatal(err)
		}
		before, hash := w.accessView(t, "erin"), w.stored(t, "erin").PasswordHash
		write := bearerAuth(w.tokens["w"])

		got := scimOK(t, w.h, http.MethodPut, scimUsers+"/Erin", write, scimUserBody("erin", "new@example.com"), http.StatusOK)
		if got["id"] != "erin" || !reflect.DeepEqual(got["emails"], []any{map[string]any{"value": "new@example.com", "primary": true}}) ||
			!reflect.DeepEqual(got["groups"], []any{map[string]any{"value": "devs"}, map[string]any{"value": "readers"}}) {
			t.Errorf("replaced: %v", got)
		}
		after := w.stored(t, "erin")
		if !reflect.DeepEqual(w.accessView(t, "erin"), before) || !bytes.Equal(after.PasswordHash, hash) || after.Email != "new@example.com" ||
			!after.Roles.ResourcesManager || !after.Roles.WatchManager || !reflect.DeepEqual(after.Groups, []string{"devs", "readers"}) {
			t.Errorf("the PUT changed more than the email:\n got %v\nwant %v\nstored %+v", w.accessView(t, "erin"), before, after)
		}
		if rec := do(t, w.h, http.MethodGet, "/access/api/v2/users/erin", basic("erin", "Erin-first-pass-1"), ""); rec.Code != http.StatusOK {
			t.Errorf("erin's own password after the PUT: %d", rec.Code)
		}
		// A body without emails or active leaves both as they are.
		scimOK(t, w.h, http.MethodPut, scimUsers+"/erin", write, `{"userName":"ERIN"}`, http.StatusOK)
		if u := w.stored(t, "erin"); u.Email != "new@example.com" || u.Status != "enabled" {
			t.Errorf("a PUT without the attributes changed them: %s, %s", u.Email, u.Status)
		}

		rec := scimCall(t, w.h, http.MethodPut, scimUsers+"/erin", write, scimUserBody("erin2", "renamed@example.com"))
		scimRefused(t, "rename", rec, http.StatusBadRequest, "mutability")
		if u := w.stored(t, "erin"); u.Email != "new@example.com" {
			t.Errorf("the refused rename stored %s", u.Email)
		}
		w.absent(t, "erin2")
		rec = scimCall(t, w.h, http.MethodPut, scimUsers+"/nobody", write, scimUserBody("nobody", "n@example.com"))
		scimRefused(t, "unknown name", rec, http.StatusNotFound, "")
		w.absent(t, "nobody")
	})
}

// TestAccSCIMUsersPatch: each PATCH form research 45 SR-10 and SR-17
// accept changes the user and answers 200 with the resource; an unknown
// path, a read-only attribute and a value of the wrong type answer 400 and
// change nothing.
func TestAccSCIMUsersPatch(t *testing.T) {
	patch := func(ops string) string {
		return `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[` + ops + `]}`
	}
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		write := bearerAuth(w.tokens["w"])
		for i, c := range []struct {
			name, ops string
			status    accesstest.User
		}{
			{
				"replace with the path active", `{"op":"replace","path":"active","value":false}`,
				accesstest.User{Status: accesstest.UserDisabled},
			},
			{
				"pathless replace with a value object", `{"op":"replace","value":{"active":false,"emails":[{"value":"moved@example.com","primary":true}]}}`,
				accesstest.User{Status: accesstest.UserDisabled, Email: "moved@example.com"},
			},
			{
				"Replace capitalised with False as a string", `{"op":"Replace","path":"active","value":"False"}`,
				accesstest.User{Status: accesstest.UserDisabled},
			},
			{
				"an email value path", `{"op":"replace","path":"emails[type eq \"work\"].value","value":"work@example.com"}`,
				accesstest.User{Status: "enabled", Email: "work@example.com"},
			},
			{
				"the externalId, which JFrog 7.184.0 refuses here", `{"op":"replace","path":"externalId","value":"Ext-2"}`,
				accesstest.User{Status: "enabled", ExternalID: "Ext-2"},
			},
			{
				"two operations", `{"op":"add","path":"emails","value":[{"value":"two@example.com","type":"work"}]},{"op":"replace","path":"active","value":false}`,
				accesstest.User{Status: accesstest.UserDisabled, Email: "two@example.com"},
			},
		} {
			t.Run(c.name, func(t *testing.T) {
				name := fmt.Sprintf("ok%d", i)
				w.seedUser(t, accesstest.User{Name: name})
				if c.status.Email == "" {
					c.status.Email = name + "@example.com"
				}
				got := scimOK(t, w.h, http.MethodPatch, scimUsers+"/"+name, write, patch(c.ops), http.StatusOK)
				u := w.stored(t, name)
				if u.Status != c.status.Status || u.Email != c.status.Email || u.ExternalID != c.status.ExternalID {
					t.Errorf("stored %s, %s, %q; want %s, %s, %q",
						u.Status, u.Email, u.ExternalID, c.status.Status, c.status.Email, c.status.ExternalID)
				}
				if got["id"] != name || got["active"] != (c.status.Status != accesstest.UserDisabled) ||
					!reflect.DeepEqual(got["emails"], []any{map[string]any{"value": c.status.Email, "primary": true}}) {
					t.Errorf("answered %v", got)
				}
			})
		}
		w.seedUser(t, accesstest.User{Name: "kept"})
		before := w.stored(t, "kept")
		for _, c := range []struct{ name, ops, scimType string }{
			{"an unknown path", `{"op":"replace","path":"shoeSize","value":9}`, "invalidPath"},
			{"the read-only groups", `{"op":"add","path":"groups","value":[{"value":"devs"}]}`, "mutability"},
			{"a value of the wrong type", `{"op":"replace","path":"active","value":7}`, "invalidValue"},
			{
				"a valid operation before an invalid one",
				`{"op":"replace","path":"active","value":false},{"op":"replace","path":"shoeSize","value":9}`, "invalidPath",
			},
		} {
			t.Run(c.name, func(t *testing.T) {
				scimRefused(t, c.name, scimCall(t, w.h, http.MethodPatch, scimUsers+"/kept", write, patch(c.ops)), http.StatusBadRequest, c.scimType)
				if after := w.stored(t, "kept"); !reflect.DeepEqual(after, before) {
					t.Errorf("the refused PATCH changed the user:\n%+v\n%+v", before, after)
				}
			})
		}
		t.Run("an unknown user", func(t *testing.T) {
			scimRefused(t, "unknown", scimCall(t, w.h, http.MethodPatch, scimUsers+"/nobody", write, scimDeactivate), http.StatusNotFound, "")
		})
	})
}

// TestAccSCIMUsersActiveReads: active is false for a disabled user only. A
// locked user and an invited one read active, on the single read and in the
// list (research 45 SR-07, owner decision 50).
func TestAccSCIMUsersActiveReads(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		statuses := map[string]bool{"enabled": true, "invited": true, "locked": true, "disabled": false}
		w.seedUser(t, accesstest.User{Name: "st-enabled", Status: "enabled"})
		w.seedUser(t, accesstest.User{Name: "st-invited", Status: "invited"})
		w.seedUser(t, accesstest.User{Name: "st-locked", Status: accesstest.UserLocked})
		w.seedUser(t, accesstest.User{Name: "st-disabled", Status: accesstest.UserDisabled})
		read := bearerAuth(w.tokens["r"])
		list := scimOK(t, w.h, http.MethodGet, scimUsers+"?filter=userName%20sw%20%22st-%22", read, "", http.StatusOK)
		listed := map[string]any{}
		for _, r := range list["Resources"].([]any) {
			m := r.(map[string]any)
			listed[m["id"].(string)] = m["active"]
		}
		if len(listed) != len(statuses) {
			t.Fatalf("listed %v", listed)
		}
		for status, active := range statuses {
			name := "st-" + status
			if got := w.stored(t, name).Status; string(got) != status {
				t.Fatalf("%s is stored %s", name, got)
			}
			if got := scimOK(t, w.h, http.MethodGet, scimUsers+"/"+name, read, "", http.StatusOK)["active"]; got != active {
				t.Errorf("GET %s: active %v, want %v", name, got, active)
			}
			if listed[name] != active {
				t.Errorf("list %s: active %v, want %v", name, listed[name], active)
			}
		}
	})
}

// TestAccSCIMUsersDeactivate: active false, by PUT and by PATCH, stores the
// user as disabled, and the user's password and access token are then
// refused; active true enables a disabled user again. It never unlocks: a
// locked user stays locked after active true and is disabled by active
// false (owner decision 50).
func TestAccSCIMUsersDeactivate(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		write := bearerAuth(w.tokens["w"])
		for _, route := range []string{http.MethodPut, http.MethodPatch} {
			t.Run(route, func(t *testing.T) {
				name := "act-" + strings.ToLower(route)
				set := func(target string, active bool, want accesstest.User) {
					t.Helper()
					body := fmt.Sprintf(`{"userName":%q,"active":%v}`, target, active)
					if route == http.MethodPatch {
						body = fmt.Sprintf(`{"Operations":[{"op":"replace","path":"active","value":%v}]}`, active)
					}
					got := scimOK(t, w.h, route, scimUsers+"/"+target, write, body, http.StatusOK)
					if u := w.stored(t, target); u.Status != want.Status {
						t.Fatalf("%s active %v on %s: stored %s, want %s", route, active, target, u.Status, want.Status)
					}
					if got["active"] != (want.Status != accesstest.UserDisabled) {
						t.Errorf("%s active %v on %s answered %v", route, active, target, got)
					}
				}
				const password = "Active-user-pass-1"
				self := "/access/api/v2/users/" + name
				ldapCall(t, w.h, http.MethodPost, "/access/api/v2/users", w.admin,
					fmt.Sprintf(`{"username":%q,"email":"a@example.com","password":%q}`, name, password), http.StatusCreated)
				minted := decodeObject(t, ldapCall(t, w.h, http.MethodPost, "/access/api/v1/tokens", w.admin,
					fmt.Sprintf(`{"username":%q,"scope":"applied-permissions/user","expires_in":3600}`, name), http.StatusOK))
				token, _ := minted["access_token"].(string)
				// The Access API takes no password, and do would first try one
				// for a token: two failed logins, which suspend the next one.
				signIn := func(what string, want int) {
					t.Helper()
					if rec := do(t, w.h, http.MethodGet, "/artifactory/api/repositories", basic(name, password), ""); rec.Code != want {
						t.Errorf("%s: Basic %d, want %d", what, rec.Code, want)
					}
				}
				bearer := func(what string, want int) {
					t.Helper()
					if rec := do(t, w.h, http.MethodGet, self, bearerAuth(token), ""); rec.Code != want {
						t.Errorf("%s: token %d, want %d", what, rec.Code, want)
					}
				}
				signIn("before", http.StatusOK)
				bearer("before", http.StatusOK)

				set(name, false, accesstest.User{Status: accesstest.UserDisabled})
				signIn("deactivated", http.StatusUnauthorized)
				bearer("deactivated", http.StatusUnauthorized)
				// A repeat changes nothing and answers the same.
				set(name, false, accesstest.User{Status: accesstest.UserDisabled})

				set(name, true, accesstest.User{Status: "enabled"})
				signIn("reactivated", http.StatusOK)

				locked := name + "-locked"
				w.seedUser(t, accesstest.User{Name: locked, Status: accesstest.UserLocked})
				set(locked, true, accesstest.User{Status: accesstest.UserLocked})
				set(locked, false, accesstest.User{Status: accesstest.UserDisabled})
				set(locked, true, accesstest.User{Status: "enabled"})
			})
		}
	})
}

// TestAccSCIMUsersDelete: a delete answers 204 and removes the user with
// its project memberships; a repeat, and a read, answer 404.
func TestAccSCIMUsersDelete(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		w.seedUser(t, accesstest.User{Name: "zed-member"})
		ldapCall(t, w.h, http.MethodPut, "/access/api/v1/projects/alpha/users/zed-member", w.admin, `{"roles":["Viewer"]}`, http.StatusOK)
		members := func() string {
			return ldapCall(t, w.h, http.MethodGet, "/access/api/v1/projects/alpha/users", w.admin, "", http.StatusOK)
		}
		if !strings.Contains(members(), "zed-member") {
			t.Fatalf("the membership was not stored: %s", members())
		}
		del := bearerAuth(w.tokens["d"])
		if rec := scimCall(t, w.h, http.MethodDelete, scimUsers+"/Zed-Member", del, ""); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("DELETE: %d with %d body bytes, want 204 and none: %s", rec.Code, rec.Body.Len(), rec.Body)
		}
		w.absent(t, "zed-member")
		scimRefused(t, "repeat", scimCall(t, w.h, http.MethodDelete, scimUsers+"/zed-member", del, ""), http.StatusNotFound, "")
		scimRefused(t, "read", scimCall(t, w.h, http.MethodGet, scimUsers+"/zed-member", bearerAuth(w.tokens["r"]), ""), http.StatusNotFound, "")
		if strings.Contains(members(), "zed-member") {
			t.Errorf("the membership outlived the user: %s", members())
		}
	})
}

// scimGuardStore is the store with one change made when a SCIM write's
// transaction takes the project guard, which it does before its first
// read: what at does then happens after the handler admitted the request
// and inside the write's transaction.
//
// A request opens two transactions on the store: the authorizer's read
// transaction, when the handler admits the caller, and then the write. The
// wrapper fires in the second after arm. The tests that use it check that
// this was the write: the request is refused and what at changed is rolled
// back with it, which neither an earlier nor a later transaction would do.
type scimGuardStore struct {
	harness.Store
	txs   *atomic.Int32
	at    func(ctx context.Context, st harness.Store) error
	armed *atomic.Bool
	fired *atomic.Int32
}

// scimGuardTx carries the outermost transaction a context is in.
type scimGuardTx struct{}

// scimGuardRoot is a transaction's number since arm, and its own context: the
// guard may be taken in a read joined to it, which refuses at's writes.
type scimGuardRoot struct {
	n   int32
	ctx context.Context //nolint:containedctx // the transaction at writes in
}

func (s scimGuardStore) Tx(ctx context.Context, fn func(context.Context) error) error {
	return s.numbered(ctx, s.Store.Tx, fn)
}

func (s scimGuardStore) ReadTx(ctx context.Context, fn func(context.Context) error) error {
	return s.numbered(ctx, s.Store.ReadTx, fn)
}

func (s scimGuardStore) numbered(
	ctx context.Context,
	run func(context.Context, func(context.Context) error) error,
	fn func(context.Context) error,
) error {
	if ctx.Value(scimGuardTx{}) != nil {
		return run(ctx, fn)
	}
	n := s.txs.Add(1)
	return run(ctx, func(ctx context.Context) error {
		return fn(context.WithValue(ctx, scimGuardTx{}, scimGuardRoot{n: n, ctx: ctx}))
	})
}

func (s scimGuardStore) Projects() accesstest.ProjectStore {
	return scimGuardProjects{ProjectStore: s.Store.Projects(), s: s}
}

type scimGuardProjects struct {
	accesstest.ProjectStore
	s scimGuardStore
}

func (p scimGuardProjects) Guard(ctx context.Context) error {
	if err := p.ProjectStore.Guard(ctx); err != nil {
		return err
	}
	root, _ := ctx.Value(scimGuardTx{}).(scimGuardRoot)
	if root.n != 2 || !p.s.armed.CompareAndSwap(true, false) {
		return nil
	}
	p.s.fired.Add(1)
	return p.s.at(root.ctx, p.s.Store)
}

// guarded is a router over w's runtime whose store runs at once, on the
// next guard after arm.
func (w scimWorldT) guarded(at func(ctx context.Context, st harness.Store) error) (h http.Handler, arm func(), fired func() int32) {
	s := scimGuardStore{Store: w.rt.Store, at: at, armed: &atomic.Bool{}, fired: &atomic.Int32{}, txs: &atomic.Int32{}}
	h = scimRouter(w.rt, func(c *harness.Config) { c.Store = s })
	arm = func() {
		s.txs.Store(0)
		s.armed.Store(true)
	}
	return h, arm, s.fired.Load
}

// TestAccSCIMUsersProtected: an administrator, a member of a group with
// administrator privileges, admin and anonymous are read like any user and
// changed by no SCIM write (research 45 SR-12, owner decision 41). The
// check is made inside the write's transaction: a user promoted after the
// request was admitted is refused too.
func TestAccSCIMUsersProtected(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		if err := w.rt.Store.Groups().Create(t.Context(), accesstest.Group{Name: "bosses", AdminPrivileges: true}); err != nil {
			t.Fatal(err)
		}
		w.seedUser(t, accesstest.User{Name: "direct", Admin: true})
		w.seedUser(t, accesstest.User{Name: "viagroup", Groups: []string{"bosses"}})
		for _, name := range []string{"direct", "viagroup", "admin", "anonymous"} {
			before := w.stored(t, name)
			for _, c := range []struct {
				method, body string
				creds        map[string]string
			}{
				{http.MethodPut, fmt.Sprintf(`{"userName":%q,"active":false,"emails":[{"value":"taken@example.com"}]}`, name), bearerAuth(w.tokens["w"])},
				{http.MethodPatch, scimDeactivate, bearerAuth(w.tokens["w"])},
				{http.MethodDelete, "", bearerAuth(w.tokens["d"])},
				{http.MethodPut, fmt.Sprintf(`{"userName":%q,"active":false}`, name), w.admin},
				{http.MethodPatch, scimDeactivate, w.admin},
				{http.MethodDelete, "", w.admin},
			} {
				what := c.method + " " + name
				scimRefused(t, what, scimCall(t, w.h, c.method, scimUsers+"/"+name, c.creds, c.body), http.StatusForbidden, "")
				if after := w.stored(t, name); !reflect.DeepEqual(after, before) {
					t.Errorf("%s changed the stored user:\n%+v\n%+v", what, before, after)
				}
			}
			if got := scimOK(t, w.h, http.MethodGet, scimUsers+"/"+name, bearerAuth(w.tokens["r"]), "", http.StatusOK); got["id"] != name {
				t.Errorf("GET %s: %v", name, got)
			}
		}

		// Promoted between admission and the write: the transaction's own
		// read sees an administrator and refuses. The refusal rolls the
		// promotion back with it, which shows it was made inside.
		for _, c := range []struct {
			method, body string
			creds        map[string]string
		}{
			{http.MethodPut, `{"userName":"rising","active":false}`, bearerAuth(w.tokens["w"])},
			{http.MethodPatch, scimDeactivate, bearerAuth(w.tokens["w"])},
			{http.MethodDelete, "", bearerAuth(w.tokens["d"])},
		} {
			w.seedUser(t, accesstest.User{Name: "rising"})
			before := w.stored(t, "rising")
			h, arm, fired := w.guarded(func(ctx context.Context, st harness.Store) error {
				u, err := st.Users().Get(ctx, "rising")
				if err != nil {
					return err
				}
				u.Admin = true
				return st.Users().Update(ctx, u)
			})
			arm()
			scimRefused(t, c.method+" a user promoted meanwhile", scimCall(t, h, c.method, scimUsers+"/rising", c.creds, c.body), http.StatusForbidden, "")
			if fired() != 1 {
				t.Fatalf("%s: the promotion ran %d times, want once", c.method, fired())
			}
			if after := w.stored(t, "rising"); !reflect.DeepEqual(after, before) {
				t.Errorf("%s: the refused write left\n%+v, want\n%+v", c.method, after, before)
			}
			// Unarmed, the same request through the same router succeeds.
			if rec := scimCall(t, h, c.method, scimUsers+"/rising", c.creds, c.body); rec.Code/100 != 2 {
				t.Errorf("%s without the promotion: %d: %s", c.method, rec.Code, rec.Body)
			}
			if c.method != http.MethodDelete {
				if err := w.rt.Store.Users().Delete(t.Context(), "rising"); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}

// TestAccSCIMUsersAuthorization: each of the six operations admits an
// administrator and a token of its own action on the identities area, and
// nobody else (research 45 SR-02). A refused caller is refused before the
// name is looked up, and a token deleted while the request runs writes
// nothing.
func TestAccSCIMUsersAuthorization(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		seq := 0
		fresh := func() string {
			seq++
			name := fmt.Sprintf("az%03d", seq)
			w.seedUser(t, accesstest.User{Name: name})
			return name
		}
		routes := []struct {
			method, scope string
			collection    bool
			body          func(name string) string
			ok            int
		}{
			{http.MethodGet, "r", true, nil, http.StatusOK},
			{http.MethodPost, "w", true, func(name string) string { return scimUserBody(name, name+"@example.com") }, http.StatusCreated},
			{http.MethodGet, "r", false, nil, http.StatusOK},
			{http.MethodPut, "w", false, func(name string) string { return fmt.Sprintf(`{"userName":%q,"active":false}`, name) }, http.StatusOK},
			{http.MethodPatch, "w", false, func(string) string { return scimDeactivate }, http.StatusOK},
			{http.MethodDelete, "d", false, nil, http.StatusNoContent},
		}
		for _, r := range routes {
			request := func(creds map[string]string, name string) *httptest.ResponseRecorder {
				path, body := scimUsers, ""
				if !r.collection {
					path += "/" + name
				}
				if r.body != nil {
					body = r.body(name)
				}
				return scimCall(t, w.h, r.method, path, creds, body)
			}
			what := r.method + " /Users"
			if !r.collection {
				what += "/{username}"
			}
			for caller, creds := range map[string]map[string]string{"administrator": w.admin, "its token": bearerAuth(w.tokens[r.scope])} {
				name := fresh()
				if r.method == http.MethodPost {
					name = "new-" + name
				}
				if rec := request(creds, name); rec.Code != r.ok {
					t.Errorf("%s as %s: %d, want %d: %s", what, caller, rec.Code, r.ok, rec.Body)
				}
				switch r.method {
				case http.MethodPost:
					w.stored(t, name)
				case http.MethodPut, http.MethodPatch:
					if u := w.stored(t, name); u.Status != accesstest.UserDisabled {
						t.Errorf("%s as %s stored %s", what, caller, u.Status)
					}
				case http.MethodDelete:
					w.absent(t, name)
				}
			}
			refused := map[string]map[string]string{"a user without the scope": basic("dev", scimDevPassword), "a project token": bearerAuth(w.tokens["project"])}
			for _, other := range []string{"r", "w", "d"} {
				if other != r.scope {
					refused["a token scoped "+other] = bearerAuth(w.tokens[other])
				}
			}
			refused["nobody"] = nil
			for caller, creds := range refused {
				status := http.StatusForbidden
				if creds == nil {
					status = http.StatusUnauthorized
				}
				name := fresh()
				before := w.stored(t, name)
				target := name
				if r.method == http.MethodPost {
					target = "new-" + name
				}
				scimRefused(t, what+" as "+caller, request(creds, target), status, "")
				if after := w.stored(t, name); !reflect.DeepEqual(after, before) {
					t.Errorf("%s as %s changed the user", what, caller)
				}
				w.absent(t, "new-"+name)
				if !r.collection {
					// The same answer for a name nobody has: the refusal
					// comes before the lookup.
					scimRefused(t, what+" as "+caller+" on an unknown name", request(creds, "nobody-here"), status, "")
				}
			}
		}

		// A token deleted after admission. The transaction rechecks the
		// credential, finds none and writes nothing; the answer is the one
		// a deleted token gets at the door.
		for _, c := range []struct {
			method, scope, body string
			check               func(t *testing.T, name string)
		}{
			{http.MethodPost, "w", "", func(t *testing.T, name string) { w.absent(t, "new-"+name) }},
			{http.MethodPut, "w", `{"active":false}`, nil},
			{http.MethodPatch, "w", scimDeactivate, nil},
			{http.MethodDelete, "d", "", nil},
		} {
			minted := decodeObject(t, ldapCall(t, w.h, http.MethodPost, "/access/api/v1/tokens", w.admin,
				`{"username":"dev","scope":"system:identities:`+c.scope+`","expires_in":3600}`, http.StatusOK))
			token, _ := minted["access_token"].(string)
			id, _ := minted["token_id"].(string)
			if token == "" || id == "" {
				t.Fatalf("minted %v", minted)
			}
			h, arm, fired := w.guarded(func(ctx context.Context, st harness.Store) error { return st.Tokens().Delete(ctx, id) })
			name := fresh()
			before := w.stored(t, name)
			path, body := scimUsers+"/"+name, c.body
			if c.method == http.MethodPost {
				path, body = scimUsers, scimUserBody("new-"+name, "n@example.com")
			}
			arm()
			scimRefused(t, c.method+" with a token deleted meanwhile", scimCall(t, h, c.method, path, bearerAuth(token), body), http.StatusUnauthorized, "")
			if fired() != 1 {
				t.Fatalf("%s: the deletion ran %d times, want once", c.method, fired())
			}
			if after := w.stored(t, name); !reflect.DeepEqual(after, before) {
				t.Errorf("%s with a deleted token changed the user:\n%+v\n%+v", c.method, before, after)
			}
			if c.check != nil {
				c.check(t, name)
			}
			// The refusal rolled the deletion back with the write, so the
			// token still works: without the deletion the request succeeds.
			if rec := scimCall(t, h, c.method, path, bearerAuth(token), body); rec.Code/100 != 2 {
				t.Errorf("%s with the token in place: %d: %s", c.method, rec.Code, rec.Body)
			}
		}
	})
}

// TestAccSCIMUsersBodyTooLarge: a create whose body is one byte over the
// management body cap answers 413 in the SCIM error body and stores
// nothing; a body of exactly the cap is read.
func TestAccSCIMUsersBodyTooLarge(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		const limit = 4096
		h := scimRouter(w.rt, func(c *harness.Config) { c.ManagementBodyLimit = limit })
		sized := func(name string, size int) string {
			head := `{"userName":"` + name + `","emails":[{"value":"` + name + `@example.com"}],"title":"`
			return head + strings.Repeat("x", size-len(head)-2) + `"}`
		}
		over := sized("toolarge", limit+1)
		if len(over) != limit+1 {
			t.Fatalf("the body is %d bytes", len(over))
		}
		scimRefused(t, "one byte over the cap", scimCall(t, h, http.MethodPost, scimUsers, bearerAuth(w.tokens["w"]), over), http.StatusRequestEntityTooLarge, "")
		w.absent(t, "toolarge")
		scimOK(t, h, http.MethodPost, scimUsers, bearerAuth(w.tokens["w"]), sized("fits", limit), http.StatusCreated)
		w.stored(t, "fits")
	})
}

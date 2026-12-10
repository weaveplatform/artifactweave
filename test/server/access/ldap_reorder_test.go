package access_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const ldapReorder = ldapSettingsPath + "/reorder"

func assertLDAPOrder(t *testing.T, h http.Handler, want ...string) {
	t.Helper()
	body := ldapCall(t, h, http.MethodGet, ldapSettingsPath, admin, "", http.StatusOK)
	var connections []struct{ Key string }
	if err := json.Unmarshal([]byte(body), &connections); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, conn := range connections {
		got = append(got, conn.Key)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("connection order %v, want %v", got, want)
	}
}

func TestAccLDAPSettingsReorder(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			cfg := ldapWorldConfig(t, backend)
			opts := harness.AppOptions()
			rt := harness.OpenApp(t, cfg, opts)
			t.Cleanup(func() { _ = rt.Close(context.Background()) })
			h := ldapRouter(rt)
			ldapCall(t, h, http.MethodPut, internalSwitch, admin, `{"enabled":true}`, http.StatusOK)
			if err := rt.Store.Users().Create(t.Context(), accesstest.User{Name: "reader", PasswordHash: cheapHash}); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"west", "east"} {
				conn := providerPlan()
				conn.Key = key
				ldapCall(t, h, http.MethodPost, ldapSettingsPath, admin, conn.body(t), http.StatusCreated)
			}
			original, err := rt.Store.Configs().List(t.Context(), configdoc.ConfigLDAP)
			if err != nil || len(original) != 2 || original[0].Secrets["manager_password"] != ldapSecret {
				t.Fatal("preference fixture requires two connections with a sealed password", err)
			}

			reopen := func() {
				t.Helper()
				if err := rt.Close(context.Background()); err != nil {
					t.Fatal(err)
				}
				rt = harness.OpenApp(t, cfg, opts)
				h = ldapRouter(rt)
			}
			reopen()
			assertLDAPOrder(t, h, "east", "west")
			for _, tc := range []struct {
				name   string
				auth   map[string]string
				body   string
				status int
			}{
				{"complete_204", admin, `["west","east"]`, http.StatusNoContent},
				{"duplicate_400", admin, `["east","east"]`, http.StatusBadRequest},
				{"omission_400", admin, `["east"]`, http.StatusBadRequest},
				{"unknown_404", admin, `["east","unknown"]`, http.StatusNotFound},
				{"null_400", admin, `null`, http.StatusBadRequest},
				{"null_element_400", admin, `["east",null]`, http.StatusBadRequest},
				{"trailing_value_400", admin, `["east","west"] []`, http.StatusBadRequest},
				{"object_400", admin, `{}`, http.StatusBadRequest},
				{"anonymous_401", nil, `["east","west"]`, http.StatusUnauthorized},
				{"reader_403", basic("reader", "pw"), `["east","west"]`, http.StatusForbidden},
			} {
				t.Run(tc.name, func(t *testing.T) {
					response := ldapCall(t, h, http.MethodPost, ldapReorder, tc.auth, tc.body, tc.status)
					if tc.status == http.StatusNoContent && response != "" {
						t.Fatalf("204 carried a body: %q", response)
					}
					assertLDAPOrder(t, h, "west", "east")
					current, err := rt.Store.Configs().List(t.Context(), configdoc.ConfigLDAP)
					if err != nil || !reflect.DeepEqual(original, current) {
						t.Fatal("reorder changed the connection documents or their secrets", err)
					}
				})
			}
			reopen()
			assertLDAPOrder(t, h, "west", "east")
		})
	}
}

func TestAccLDAPReorderAffectsLogin(t *testing.T) {
	ep := containertest.OpenLDAP(t)
	accesstest.SeedDirectory(t, ep)
	accesstest.SeedDirectoryGroups(t, ep)
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			cfg := ldapWorldConfig(t, backend)
			opts := harness.AppOptions()
			opts.LDAPRootCAs = ep.CA
			rt := harness.OpenApp(t, cfg, opts)
			t.Cleanup(func() { _ = rt.Close(context.Background()) })
			h := ldapRouter(rt)
			ldapCall(t, h, http.MethodPut, internalSwitch, admin, `{"enabled":true}`, http.StatusOK)
			url := ep.TLSURL(ep.BaseDN)
			// Both connections accept the same password. Their email attributes
			// and group settings identify which one actually answered.
			ldapCall(t, h, http.MethodPost, ldapSettingsPath, admin, ldapBody(ep, "west", url, nil), http.StatusCreated)
			ldapCall(t, h, http.MethodPost, ldapSettingsPath, admin,
				ldapBody(ep, "corp", url, map[string]any{"email_attribute": "uid"}), http.StatusCreated)
			ldapCall(t, h, http.MethodPost, ldapGroups, admin, staticGroups, http.StatusCreated)
			ldapCall(t, h, http.MethodPost, "/access/api/v2/groups", admin,
				`{"name":"developers","import_from_ldap_group_setting":"corp-groups"}`, http.StatusCreated)
			seedLDAPAccess(t, rt)
			const artifact = "/artifactory/libs-local/preference.txt"
			ldapCall(t, h, http.MethodPut, artifact, admin, "fixture", http.StatusCreated)
			alice := accesstest.Alice
			login := func() accesstest.User {
				t.Helper()
				ldapCall(t, h, http.MethodGet, artifact, basic(alice.UID, alice.Password), "", http.StatusOK)
				u, err := rt.Store.Users().Get(t.Context(), alice.UID)
				if err != nil {
					t.Fatal(err)
				}
				return u
			}
			first := login()
			if first.Email != alice.UID || !slices.Contains(first.Groups, "developers") {
				t.Fatal("default key order did not select the connection with the group setting")
			}
			if warm := login(); !warm.LastLoggedIn.Equal(first.LastLoggedIn) {
				t.Fatal("the second successful request performed a fresh directory login")
			}
			ldapCall(t, h, http.MethodPost, ldapReorder, admin, `["west","corp"]`, http.StatusNoContent)
			ldapCall(t, h, http.MethodPost, ldapGroups+"/corp-groups/refresh?operation=UPDATE&username=alice",
				admin, "", http.StatusOK)
			u, err := rt.Store.Users().Get(t.Context(), alice.UID)
			if err != nil || slices.Contains(u.Groups, "developers") {
				t.Fatal("group synchronization selected the former directory", err)
			}
			if current := login(); current.Email != alice.Email || slices.Contains(current.Groups, "developers") {
				t.Fatal("warm login did not select the newly preferred directory")
			}
			if err := rt.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			rt = harness.OpenApp(t, cfg, opts)
			h = ldapRouter(rt)
			assertLDAPOrder(t, h, "west", "corp")
			if current := login(); current.Email != alice.Email || slices.Contains(current.Groups, "developers") {
				t.Fatal("login after reopening did not use the saved order")
			}
			t.Log("default key order, warm login, reordered group synchronization and login, and reopened preference verified")
		})
	}
}

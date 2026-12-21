package configuration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	crowdPath   = "/access/api/v1/crowd"
	crowdSecret = "crowd-application-private-fixture"
	crowdYAML   = `security:
  crowdSettings:
    enableIntegration: false
    serverUrl: https://crowd.example.com/crowd
    applicationName: artifactweave
    password: ` + crowdSecret + `
    sessionValidationInterval: 5
    noAutoUserCreation: true
`
)

// crowd reads the settings through the Access API, the only read, and fails
// if the application password is in the answer.
func (w *repoWorld) crowd() map[string]any {
	w.t.Helper()
	rec := w.do(http.MethodGet, crowdPath, "admin", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), crowdSecret) {
		w.t.Fatalf("the Access API answered %d %s", rec.Code, rec.Body)
	}
	var out map[string]any
	storekit.Must(w.t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out
}

func (w *repoWorld) crowdDocument() configdoc.ConfigDocument {
	w.t.Helper()
	d, err := w.db.Configs().Get(context.Background(), configdoc.ConfigCrowd, "default")
	storekit.Must(w.t, err)
	if bytes.Contains(d.Document, []byte(crowdSecret)) {
		w.t.Fatal("the application password is in the public document")
	}
	return d
}

// TestAccCrowdDescriptorSharesAccessSettings writes the settings through the
// descriptor and the Access API in turn: each reads back what the other wrote,
// noAutoUserCreation is the inverse of auto_user_creation in both directions,
// a patch that omits a field keeps what Access stored, and the XML export
// carries no crowdSettings.
func TestAccCrowdDescriptorSharesAccessSettings(t *testing.T) {
	w := newRepoWorld(t)
	if code, body := w.patch("admin", crowdYAML); code != http.StatusOK || body != "6 changes to config merged successfully" {
		t.Fatal(code, body)
	}
	got := w.crowd()
	if got["auto_user_creation"] != false || got["server_url"] != "https://crowd.example.com/crowd" ||
		got["application_name"] != "artifactweave" || got["session_validation_interval"] != float64(5) ||
		got["enable_integration"] != false {
		t.Fatalf("Access read %v", got)
	}
	if w.crowdDocument().Secrets["password"] != crowdSecret {
		t.Fatal("the descriptor's password was not stored sealed")
	}
	revision := w.crowdDocument().Document
	// The same descriptor again changes nothing, not even the revision.
	if code, body := w.patch("admin", crowdYAML); code != http.StatusOK {
		t.Fatal(code, body)
	}
	if !bytes.Equal(revision, w.crowdDocument().Document) {
		t.Fatal("a second apply rewrote the settings")
	}
	if code, body := w.patch("admin", "security:\n  crowdSettings:\n    noAutoUserCreation: false\n"); code != http.StatusOK {
		t.Fatal(code, body)
	}
	if got := w.crowd(); got["auto_user_creation"] != true {
		t.Fatalf("noAutoUserCreation: false read back as %v", got["auto_user_creation"])
	}
	// Access replaces without the password, which it keeps; a descriptor that
	// touches only the application name keeps the stored auto_user_creation.
	put := `{"server_url":"https://crowd.example.com/crowd","application_name":"artifactweave","auto_user_creation":false}`
	if rec := w.do(http.MethodPut, crowdPath, "admin", put); rec.Code != http.StatusOK {
		t.Fatal(rec.Code, rec.Body)
	}
	if code, body := w.patch("admin", "security:\n  crowdSettings:\n    applicationName: renamed\n"); code != http.StatusOK {
		t.Fatal(code, body)
	}
	got = w.crowd()
	if got["auto_user_creation"] != false || got["application_name"] != "renamed" ||
		w.crowdDocument().Secrets["password"] != crowdSecret {
		t.Fatalf("a field-by-field change lost what it omitted: %v", got)
	}
	rec := w.do(http.MethodGet, configPath, "admin", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "crowdSettings") ||
		strings.Contains(rec.Body.String(), crowdSecret) {
		t.Fatalf("export %d %s", rec.Code, rec.Body)
	}
	if code, _ := w.patch("reader", crowdYAML); code != http.StatusForbidden {
		t.Fatal("a reader patched the Crowd settings", code)
	}
}

// TestAccCrowdDescriptorRefusals: each invalid crowdSettings answers 400
// naming the field and writes nothing.
func TestAccCrowdDescriptorRefusals(t *testing.T) {
	w := newRepoWorld(t)
	for name, tc := range map[string]struct{ yaml, message string }{
		"enable":    {"enable: true", "security.crowdSettings.enable is not supported; use enableIntegration"},
		"bad url":   {"serverUrl: ftp://h", "serverUrl must be an absolute http or https URL"},
		"userinfo":  {"serverUrl: https://u:p@h", "serverUrl must not contain credentials"},
		"interval":  {"sessionValidationInterval: -1", "sessionValidationInterval must not be negative"},
		"cookie":    {"customCookieTokenKey: a b", "customCookieTokenKey must be a cookie name"},
		"empty pwd": {"password: ''", "password must not be empty"},
	} {
		t.Run(name, func(t *testing.T) {
			code, body := w.patch("admin", "security:\n  crowdSettings:\n    "+tc.yaml+"\n")
			if code != http.StatusBadRequest || !strings.Contains(body, tc.message) {
				t.Fatalf("%d %s", code, body)
			}
			if _, err := w.db.Configs().Get(context.Background(), configdoc.ConfigCrowd, "default"); err == nil {
				t.Fatal("a refused descriptor wrote the settings")
			}
		})
	}
}

// failingCrowdWrites fails the write of the Crowd settings.
type failingCrowdWrites struct{ harness.Store }

var errCrowdWrite = errors.New("crowd write failure")

func (s failingCrowdWrites) Configs() configdoc.ConfigStore {
	return failingCrowdConfigs{s.Store.Configs()}
}

type failingCrowdConfigs struct{ configdoc.ConfigStore }

func (c failingCrowdConfigs) Put(ctx context.Context, d configdoc.ConfigDocument) error {
	if d.Kind == configdoc.ConfigCrowd {
		return errCrowdWrite
	}
	return c.ConfigStore.Put(ctx, d) //nolint:wrapcheck // test double
}

// TestAccCrowdDescriptorFailedWriteRollsBack pairs a valid ldapSettings change
// with an invalid crowdSettings one, which the plan refuses with 400, and then
// with a valid one whose write fails: in both, LDAP and Crowd stay unchanged.
func TestAccCrowdDescriptorFailedWriteRollsBack(t *testing.T) {
	w := newRepoWorld(t)
	ldap := "  ldapSettings:\n    corp:\n      ldapUrl: ldap://h\n      userDnPattern: uid={0}\n"
	code, body := w.patch("admin", "security:\n"+ldap+"  crowdSettings:\n    sessionValidationInterval: -1\n")
	if code != http.StatusBadRequest || !strings.Contains(body, "sessionValidationInterval") {
		t.Fatal(code, body)
	}
	if all, err := w.db.Configs().List(t.Context(), configdoc.ConfigLDAP); err != nil || len(all) != 0 {
		t.Fatal("the LDAP connection was written beside a refused Crowd change", err)
	}
	if _, err := w.db.Configs().Get(t.Context(), configdoc.ConfigCrowd, "default"); err == nil {
		t.Fatal("a refused descriptor wrote the Crowd settings")
	}
	api := configurationAPI(t, failingCrowdWrites{w.db})
	plan, err := api.Descriptor.Parse([]byte("security:\n"+ldap+"  crowdSettings:\n    serverUrl: https://h\n"), nil)
	storekit.Must(t, err)
	if _, err := api.Descriptor.Apply(t.Context(), plan, time.Now(), false); !errors.Is(err, errCrowdWrite) {
		t.Fatal("the failed write was not reported", err)
	}
	if all, err := w.db.Configs().List(t.Context(), configdoc.ConfigLDAP); err != nil || len(all) != 0 {
		t.Fatal("the LDAP connection outlived the failed descriptor", err)
	}
}

// TestAccCrowdDescriptorSealedSQLAndRestart stores the settings on SQLite and
// PostgreSQL: the password only in the sealed secrets, bound to its row,
// unreadable without the keyring, and read back whole by a store opened again.
func TestAccCrowdDescriptorSealedSQLAndRestart(t *testing.T) {
	keys := storekit.Get[*crypt.Keyring](t)(crypt.New(bytes.Repeat([]byte{9}, 32)))
	sqltest.RunModule(t, appsql.Modules(), func(base *dialect.Store) *appsql.Store {
		return appsql.New(base.DB(), base.Dialect(), keys)
	}, func(t *testing.T, newStore func(*testing.T) *appsql.Store) {
		db := newStore(t)
		ctx := t.Context()
		applyConfiguration(t, configurationAPI(t, db), ctx, crowdYAML)
		var sealed []byte
		storekit.Must(t, db.DB().QueryRowContext(ctx, db.Dialect().Rebind(
			"SELECT value FROM config_secrets WHERE kind = ? AND key = ? AND name = ?"),
			"crowd", "default", "password").Scan(&sealed))
		if !crypt.IsSealed(sealed) || bytes.Contains(sealed, []byte(crowdSecret)) {
			t.Fatal("the application password is not sealed")
		}
		plain, err := keys.Open("config_secrets.value", "crowd/default/password", sealed)
		if err != nil || string(plain) != crowdSecret {
			t.Fatal("the sealed password is not bound to its row", err)
		}
		rows, err := db.DB().QueryContext(ctx, "SELECT kind, key, document FROM config_documents")
		storekit.Must(t, err)
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var kind, key, document string
			storekit.Must(t, rows.Scan(&kind, &key, &document))
			if strings.Contains(document, crowdSecret) {
				t.Fatalf("document %s/%s holds the password", kind, key)
			}
		}
		storekit.Must(t, rows.Err())

		reopened := appsql.New(db.DB(), db.Dialect(), keys)
		got, err := accesstest.Over(t, reopened).API().Crowd.Settings(ctx)
		if err != nil || got.ServerURL != "https://crowd.example.com/crowd" || got.AutoUserCreation ||
			got.SessionValidationInterval != 5 {
			t.Fatal("the settings did not survive reopening the store", got, err)
		}
		d, err := reopened.Configs().Get(ctx, configdoc.ConfigCrowd, "default")
		if err != nil || d.Secrets["password"] != crowdSecret {
			t.Fatal("the password did not survive reopening the store", err)
		}
		if _, err := appsql.New(db.DB(), db.Dialect(), nil).Configs().Get(ctx, configdoc.ConfigCrowd, "default"); !errors.Is(err, dialect.ErrNoKeyring) {
			t.Fatal("the password was readable without the keyring", err)
		}
	}, sqltest.WithPostgres(), sqltest.WithKeyring(keys))
}

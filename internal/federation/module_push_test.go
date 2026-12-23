package federation_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

func pushAccess() accessapi.API {
	return accessapi.API{Projects: &accessapitest.Projects{}, Authenticator: &accessapitest.Authenticator{}, Authorizer: &accessapitest.Authorizer{}}
}

func TestUnitPushLifecycleKeepsConfigurationConstructionIndependent(t *testing.T) {
	store := inmem.New()
	m, err := federation.New(federation.Deps{Store: store, Access: pushAccess()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Pusher(); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("unopened driver available", err)
	}
	if err := m.OpenPush(t.Context(), nil, federation.PushOptions{Revocation: revocation.Off()}); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("missing source accepted", err)
	}
	source := struct{ artifactsapi.TransferSource }{}
	if err := m.OpenPush(t.Context(), source, federation.PushOptions{Revocation: revocation.Off()}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Pusher(); err != nil {
		t.Fatal(err)
	}
	if err := m.OpenPush(t.Context(), source, federation.PushOptions{Revocation: revocation.Off()}); !errors.Is(err, kernel.ErrConflict) {
		t.Fatal("double initialization admitted", err)
	}
	m.Close()
	m.Close()
	if _, err := m.Pusher(); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("closed driver available", err)
	}
	if err := m.OpenPush(t.Context(), source, federation.PushOptions{Revocation: revocation.Off()}); !errors.Is(err, kernel.ErrConflict) {
		t.Fatal("closed module reopened", err)
	}
	(*federation.Module)(nil).Close()
}

func TestUnitPushConnectionPolicyIdentitySurvivesRestartWithSeparatePurposeKey(t *testing.T) {
	store := inmem.New()
	var revisions []string
	for range 2 {
		m, err := federation.New(federation.Deps{Store: store, Access: pushAccess()})
		if err != nil {
			t.Fatal(err)
		}
		if err := m.OpenPush(t.Context(), struct{ artifactsapi.TransferSource }{}, federation.PushOptions{Revocation: revocation.Off()}); err != nil {
			t.Fatal(err)
		}
		push, err := m.Pusher()
		if err != nil {
			t.Fatal(err)
		}
		err = store.Tx(t.Context(), func(ctx context.Context) error {
			connection, err := push.Connections.Connection(
				ctx,
				model.Replication{RepoKey: "source", Key: "target", URL: "https://target.invalid/artifactory/repo", Password: "secret", SocketTimeout: time.Second},
			)
			if err == nil {
				revisions = append(revisions, connection.Revision())
			}
			return err
		})
		m.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(revisions) != 2 || revisions[0] == "" || revisions[0] != revisions[1] {
		t.Fatal("restart changed transport binding")
	}
	document, err := store.Configs().Get(t.Context(), configdoc.ConfigKind("replication_internal"), "connection_policy")
	if err != nil {
		t.Fatal(err)
	}
	key, err := base64.StdEncoding.DecodeString(document.Secrets["revision_key"])
	if err != nil || len(key) != 32 {
		t.Fatal("missing durable private key")
	}
	encoded, err := json.Marshal(document)
	if err != nil || bytes.Contains(encoded, []byte(document.Secrets["revision_key"])) {
		t.Fatal("document serialization exposed private secret")
	}
	for _, name := range []string{"replication.internal_policy_key", "remote.internal_policy_key"} {
		var value []byte
		if err := store.Settings().Get(t.Context(), name, &value); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatal("private key leaked into general settings or borrowed remote key", err)
		}
	}
}

func TestUnitPushRefusesCorruptPersistedPolicyKeyWithoutReplacement(t *testing.T) {
	for _, test := range []struct{ name, value string }{{"missing", ""}, {"malformed", "invalid!"}, {"short", base64.StdEncoding.EncodeToString([]byte("short"))}, {"zero", base64.StdEncoding.EncodeToString(make([]byte, 32))}} {
		t.Run(test.name, func(t *testing.T) {
			store := inmem.New()
			kind := configdoc.ConfigKind("replication_internal")
			if err := store.Configs().
				Put(t.Context(), configdoc.ConfigDocument{Kind: kind, Key: "connection_policy", Document: []byte(`{}`), Secrets: map[string]string{"revision_key": test.value}}); err != nil {
				t.Fatal(err)
			}
			m, err := federation.New(federation.Deps{Store: store, Access: pushAccess()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(m.Close)
			if err := m.OpenPush(t.Context(), struct{ artifactsapi.TransferSource }{}, federation.PushOptions{Revocation: revocation.Off()}); err == nil {
				t.Fatal("corrupt persisted key accepted")
			}
			document, err := store.Configs().Get(t.Context(), kind, "connection_policy")
			if err != nil || document.Secrets["revision_key"] != test.value {
				t.Fatal("corrupt key was silently replaced", err)
			}
			leases, err := store.Leases().List(t.Context())
			if err != nil || len(leases) != 0 {
				t.Fatal("failed initialization retained startup lease", err)
			}
		})
	}
}

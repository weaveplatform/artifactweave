package access_test

import (
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// A module built without config.Load still gets working SSO session
// lifetimes, the configuration's defaults, and publishes them so the
// session cookie lasts as long as the session.
func TestUnitModuleNativeLoginSessionDefaults(t *testing.T) {
	w := newWorld(t)
	if got := w.api.Settings; got.NativeLoginSessionIdle != 30*time.Minute || got.NativeLoginSessionLifetime != 8*time.Hour {
		t.Fatal("zero lifetimes kept", got)
	}
	m, err := access.New(access.Deps{
		Store: w.st, Settings: accessapi.Settings{NativeLoginSessionIdle: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.API().Settings; got.NativeLoginSessionIdle != time.Minute || got.NativeLoginSessionLifetime != 0 {
		t.Fatal("settings changed without a native login service", got)
	}
}

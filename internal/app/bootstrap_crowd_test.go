package app

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

const (
	crowdDescriptorSecret = "crowd-bootstrap-private-fixture"
	crowdDescriptor       = "security:\n  crowdSettings:\n    enableIntegration: false\n" +
		"    serverUrl: https://crowd.example.com/crowd\n    applicationName: aw\n" +
		"    password: ${CROWD_APPLICATION_PASSWORD}\n    sessionValidationInterval: 5\n" +
		"    noAutoUserCreation: true\n"
)

// TestAccBootstrapDescriptorCrowd applies security.crowdSettings from the
// bootstrap descriptor and reads it back through access's CrowdSettings, the
// binding behind GET /access/api/v1/crowd (the router's read is
// test/server/configuration's TestAccCrowdDescriptorSharesAccessSettings):
// noAutoUserCreation arrives inverted, and the password is sealed apart.
func TestAccBootstrapDescriptorCrowd(t *testing.T) {
	t.Setenv("CROWD_APPLICATION_PASSWORD", crowdDescriptorSecret)
	cfg := testConfig(t)
	cfg.MasterKey = keyOne
	cfg.Bootstrap.Descriptor = writeFile(t, crowdDescriptor)
	var logs bytes.Buffer
	rt, err := OpenRuntime(t.Context(), cfg, slog.New(slog.NewTextHandler(&logs, nil)), RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	keys, err := Keyring(cfg)
	if err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(t.Context(), cfg, appsql.Options{Keyring: keys})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	got, err := access.CrowdSettingsOf(st).Settings(t.Context())
	if err != nil || got.ServerURL != "https://crowd.example.com/crowd" || got.ApplicationName != "aw" ||
		got.SessionValidationInterval != 5 || got.AutoUserCreation || got.EnableIntegration {
		t.Fatalf("read back %+v %v", got, err)
	}
	d, err := st.Configs().Get(t.Context(), configdoc.ConfigCrowd, "default")
	if err != nil || d.Secrets["password"] != crowdDescriptorSecret || strings.Contains(string(d.Document), crowdDescriptorSecret) {
		t.Fatal("the bootstrap descriptor did not seal the application password", err)
	}
	if strings.Contains(logs.String(), crowdDescriptorSecret) {
		t.Fatal("the bootstrap logged the application password")
	}
}

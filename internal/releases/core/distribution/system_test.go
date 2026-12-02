package distribution

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// memSettings is a settings store over a map, which fails every call with
// err when it is set.
type memSettings struct {
	values map[string]bool
	err    error
}

func (m *memSettings) Settings() settings.SettingsStore { return m }

func (m *memSettings) Get(_ context.Context, key string, into any) error {
	if m.err != nil {
		return m.err
	}
	v, ok := m.values[key]
	if !ok {
		return kernel.ErrNotFound
	}
	*into.(*bool) = v
	return nil
}

func (m *memSettings) Put(_ context.Context, key string, v any) error {
	if m.err != nil {
		return m.err
	}
	if m.values == nil {
		m.values = map[string]bool{}
	}
	m.values[key] = v.(bool)
	return nil
}

func (m *memSettings) Delete(context.Context, string) error { return nil }

func (m *memSettings) Keys(context.Context) ([]string, error) { return nil, nil }

func TestUnitSystemServiceID(t *testing.T) {
	s := System{InstanceID: "jfrt@01234567-89ab-4cde-8f01-23456789abcd"}
	if got := s.ServiceID(); got != "jfds@01234567-89ab-4cde-8f01-23456789abcd" {
		t.Fatalf("ServiceID = %q", got)
	}
}

// TestUnitSystemCallHome: false until stored, then what was stored; the
// store's failure is wrapped with the setting's key.
func TestUnitSystemCallHome(t *testing.T) {
	ctx := t.Context()
	st := &memSettings{}
	s := System{Store: st}
	if on, err := s.CallHome(ctx); err != nil || on {
		t.Fatalf("default = %t, %v", on, err)
	}
	if err := s.SetCallHome(ctx, true); err != nil {
		t.Fatal(err)
	}
	if on, err := s.CallHome(ctx); err != nil || !on {
		t.Fatalf("stored = %t, %v", on, err)
	}
	st.err = kernel.ErrStore
	if _, err := s.CallHome(ctx); !errors.Is(err, kernel.ErrStore) ||
		!strings.Contains(err.Error(), settings.SettingDistributionCallHome) {
		t.Fatalf("read failure = %v", err)
	}
	if err := s.SetCallHome(ctx, false); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("write failure = %v", err)
	}
}

// TestUnitSystemProbe: a store that answers, even with nothing stored,
// passes; one that fails gives the dependency's reason and keeps the cause
// for the log.
func TestUnitSystemProbe(t *testing.T) {
	ctx := t.Context()
	st := &memSettings{}
	s := System{Store: st}
	if failed := s.Probe(ctx); failed != nil {
		t.Fatalf("probe of an empty store = %v", failed)
	}
	cause := errors.New("dial tcp db.internal:5432: refused")
	st.err = cause
	failed := s.Probe(ctx)
	if failed == nil || failed.Reason != ReasonDatabase || !errors.Is(failed, cause) ||
		!strings.HasPrefix(failed.Error(), ReasonDatabase+": ") {
		t.Fatalf("probe of a failing store = %v", failed)
	}
}

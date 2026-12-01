package distribution

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// Version is the Distribution version system/info reports. jfrog-client-go
// reads it (GetDistributionVersion) without comparing it to a minimum, so any
// 2.x is accepted; this is a current 2.x so that a client which does start
// gating on it finds the features P15 serves.
const Version = "2.29.1"

// ReasonDatabase is the message an unavailable metadata store gives. It names
// the dependency and nothing else: the store's own error can carry a host,
// a user or a file path, and ping answers anonymous callers.
const ReasonDatabase = "The database is not available"

// probeTimeout bounds one probe of the store, as the Artifactory probes are
// bounded: a database that stopped answering must not hold every ping.
const probeTimeout = 5 * time.Second

// SettingsStore is the part of the module's store the system operations use.
type SettingsStore interface {
	Settings() settings.SettingsStore
}

// System serves the Distribution system operations: the service's identity,
// its health and its settings. Callers authorise before calling it.
type System struct {
	Store SettingsStore
	// InstanceID is the instance's jfrt@<uuid> identity.
	InstanceID string
}

// ProbeError is a failed health probe: Reason is what a caller is told and
// the wrapped cause is for the log alone.
type ProbeError struct {
	Reason string
	cause  error
}

func (e *ProbeError) Error() string { return e.Reason + ": " + e.cause.Error() }
func (e *ProbeError) Unwrap() error { return e.cause }

// ServiceID is the Distribution service id, jfds@ over the instance's UUID,
// the way the token issuer derives jfac@ from the same id.
func (s System) ServiceID() string {
	return "jfds@" + strings.TrimPrefix(s.InstanceID, "jfrt@")
}

// Probe reads the call-home setting to make the metadata store answer.
// Nothing stored is still an answer.
func (s System) Probe(ctx context.Context) *ProbeError {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if _, err := s.callHome(ctx); err != nil {
		return &ProbeError{Reason: ReasonDatabase, cause: err}
	}
	return nil
}

// CallHome returns the stored call_home_enabled; false until one is stored.
func (s System) CallHome(ctx context.Context) (bool, error) {
	return s.callHome(ctx)
}

func (s System) callHome(ctx context.Context) (bool, error) {
	var on bool
	err := s.Store.Settings().Get(ctx, settings.SettingDistributionCallHome, &on)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", settings.SettingDistributionCallHome, err)
	}
	return on, nil
}

// SetCallHome replaces call_home_enabled. Storing it is its whole effect:
// artifactweave has no usage endpoint to call.
func (s System) SetCallHome(ctx context.Context, on bool) error {
	if err := s.Store.Settings().Put(ctx, settings.SettingDistributionCallHome, on); err != nil {
		return fmt.Errorf("store %s: %w", settings.SettingDistributionCallHome, err)
	}
	return nil
}

package delivery

import (
	"context"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// Identity is where a delivery's Origin comes from: the configured platform
// URL, and the instance id, given or read from the instance store when a
// payload is first built. Its Origin method is Service.Origin once the
// module root has bound its settings to it.
type Identity struct {
	// ServiceURL is sent as every payload's jpd_origin. It never comes from
	// the receiver URL, Host or forwarded request headers.
	ServiceURL string
	// InstanceID is the instance's jfrt@<id>; empty reads it from Instance.
	InstanceID string
	Instance   instance.Store
}

// Origin returns the identity every payload reports, ensuring the stored
// instance id when none was given.
func (i Identity) Origin(ctx context.Context) (Origin, error) {
	id := i.InstanceID
	if id == "" {
		if i.Instance == nil {
			return Origin{}, fmt.Errorf("webhook origin: %w", kernel.ErrStore)
		}
		var err error
		if id, err = instance.EnsureID(ctx, i.Instance); err != nil {
			return Origin{}, err //nolint:wrapcheck // EnsureID's errors name the identity
		}
	}
	return Origin{JPDOrigin: i.ServiceURL, InstanceID: id}, nil
}

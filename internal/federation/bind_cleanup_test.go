package federation_test

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/core/cleanup"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
)

// observing is a signed transport that only reads downloads.
type observing struct{ challenge string }

func (o observing) Downloads(context.Context, model.Peer, string, cleanup.Request) (cleanup.Answer, error) {
	return cleanup.Answer{Challenge: o.challenge}, nil
}

// coordinating is one that also coordinates exclusions.
type coordinating struct{ observing }

func (coordinating) Coordinate(context.Context, model.Peer, string, cleanup.CoordinationRequest) (cleanup.CoordinationAnswer, error) {
	return cleanup.CoordinationAnswer{State: "held"}, nil
}

// TestUnitCleanupRemoteFollowsOpenCleanup: the cleanup service is built in
// New, before the runtime has a peer client, so its remote reads the
// transport OpenCleanup gave last. Until then, and for a coordination the
// transport does not offer, the peer is unavailable.
func TestUnitCleanupRemoteFollowsOpenCleanup(t *testing.T) {
	bare, err := federation.New(federation.Deps{Store: inmem.New()})
	if err != nil {
		t.Fatal(err)
	}
	if bare.Cleanup() != nil || bare.CleanupReceiver() != nil {
		t.Fatal("cleanup without the artifacts metadata contract")
	}

	m, err := federation.New(federation.Deps{Store: inmem.New(), CleanupMetadata: struct{ artifactsapi.CleanupMetadata }{}})
	if err != nil {
		t.Fatal(err)
	}
	if m.Cleanup() == nil {
		t.Fatal("no cleanup contract")
	}
	remote := m.CleanupReceiver().Remote
	coordinator, ok := remote.(cleanup.CoordinationRemote)
	if !ok {
		t.Fatal("the module's remote cannot coordinate")
	}
	if _, err := remote.Downloads(t.Context(), model.Peer{}, "fed", cleanup.Request{}); !errors.Is(err, cleanup.ErrUnavailable) {
		t.Fatalf("downloads before OpenCleanup: %v", err)
	}
	if _, err := coordinator.Coordinate(t.Context(), model.Peer{}, "fed", cleanup.CoordinationRequest{}); !errors.Is(err, cleanup.ErrUnavailable) {
		t.Fatalf("coordination before OpenCleanup: %v", err)
	}

	m.OpenCleanup(observing{challenge: "first"})
	if got, err := remote.Downloads(t.Context(), model.Peer{}, "fed", cleanup.Request{}); err != nil || got.Challenge != "first" {
		t.Fatalf("downloads = %+v, %v", got, err)
	}
	if _, err := coordinator.Coordinate(t.Context(), model.Peer{}, "fed", cleanup.CoordinationRequest{}); !errors.Is(err, cleanup.ErrUnavailable) {
		t.Fatalf("coordination over a transport without it: %v", err)
	}

	m.OpenCleanup(coordinating{observing{challenge: "second"}})
	if got, err := remote.Downloads(t.Context(), model.Peer{}, "fed", cleanup.Request{}); err != nil || got.Challenge != "second" {
		t.Fatalf("downloads after reopening = %+v, %v", got, err)
	}
	if got, err := coordinator.Coordinate(t.Context(), model.Peer{}, "fed", cleanup.CoordinationRequest{}); err != nil || got.State != "held" {
		t.Fatalf("coordination = %+v, %v", got, err)
	}
}

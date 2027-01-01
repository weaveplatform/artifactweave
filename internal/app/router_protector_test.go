package app

import (
	"context"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
)

type noProtector struct{}

func (noProtector) Protected(context.Context, string, string) (artifactsapi.Protection, bool, error) {
	return artifactsapi.Protection{}, false, nil
}

func (noProtector) ProtectedBelow(context.Context, string, string) (artifactsapi.Protection, bool, error) {
	return artifactsapi.Protection{}, false, nil
}

// TestUnitRouterProtector: the router's item services ask the protector
// its configuration names, and a router with neither that nor a releases
// module gets a nil interface, which the item service reads as no
// protector. A typed nil there would be asked and fail.
func TestUnitRouterProtector(t *testing.T) {
	if got := protectorOf(RouterConfig{}); got != nil {
		t.Fatalf("a router without a releases module has the protector %v", got)
	}
	if got := kitDeps(RouterConfig{}).Protector; got != nil {
		t.Fatalf("the item kit of such a router has the protector %v", got)
	}
	own := noProtector{}
	if got := protectorOf(RouterConfig{Protector: own}); got != own {
		t.Fatalf("a router with its own protector asks %v", got)
	}
	if got := kitDeps(RouterConfig{Protector: own}).Protector; got != own {
		t.Fatalf("the item kit of such a router asks %v", got)
	}
}

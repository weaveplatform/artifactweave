package accessfed_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitAccessTargetsByURL: a target's peer is named by its Access URL,
// <base>/access since 7.90.5, or by its bare base URL; anything else, or a
// peer paired for another use case, is unpaired. Every target is reported
// by its peer's Access URL.
func TestUnitAccessTargetsByURL(t *testing.T) {
	w, src, dst := twoNodes(t)
	ctx := t.Context()
	base := must(src.store.Peers().Get(ctx, dst.id)).BaseURL
	for _, url := range []string{base + "/access", base + "/access/", base, base + "/", base + "/artifactory"} {
		if p, err := src.targets.Peer(ctx, url); err != nil || p.InstanceID != dst.id {
			t.Errorf("Peer(%q) = %s, %v", url, p.InstanceID, err)
		}
	}
	other := w.add(t)
	if err := src.store.Peers().Put(ctx, model.Peer{
		InstanceID: other.id, BaseURL: "http://other", UseCases: []model.UseCase{model.UsePlatformFederation},
	}); err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"", "/access", base + "/artifactory/api/access", "http://other/access", "http://nowhere/access"} {
		if _, err := src.targets.Peer(ctx, url); !errors.Is(err, accessfed.ErrUnpaired) {
			t.Errorf("Peer(%q): %v, want unpaired", url, err)
		}
	}
	urls, err := src.targets.URLs(ctx)
	if err != nil || urls[dst.id] != base+"/access" || urls[other.id] != "http://other/access" || len(urls) != 2 {
		t.Errorf("URLs = %v, %v", urls, err)
	}
	if accessfed.AccessURL("https://a.example") != "https://a.example/access" {
		t.Error("AccessURL")
	}
}

// TestUnitAccessTargetsPatch: a patch replaces only what it sets, keeps
// force_override as registered, queues a broadcast when an active target's
// selection changes, and refuses a new name or peer.
func TestUnitAccessTargetsPatch(t *testing.T) {
	w, src, dst := twoNodes(t)
	ctx := t.Context()
	base := must(src.store.Peers().Get(ctx, dst.id)).BaseURL
	src.register(model.AccessFederationTarget{
		Name: "dr", PeerInstanceID: dst.id, Active: true, ForceOverride: true, Entities: all(),
		GroupFilters: model.PatternFilter{Include: []string{"dev*"}},
	})
	w.settle(t)

	name, url, groups := "dr", base+"/access", []model.FederatedEntity{model.EntityGroups}
	got, err := src.targets.Patch(ctx, "dr", accessfed.Patch{
		Name: &name, URL: &url, Entities: &groups,
		PermissionFilters: &model.PatternFilter{Exclude: []string{"p*"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !got.ForceOverride || !got.Active || !slices.Equal(got.Entities, groups) ||
		!slices.Equal(got.GroupFilters.Include, []string{"dev*"}) || !slices.Equal(got.PermissionFilters.Exclude, []string{"p*"}) {
		t.Errorf("patched = %+v", got)
	}
	if _, err := src.store.WorkQueue().Get(ctx, accessfed.BroadcastKind, "dr"); err != nil {
		t.Errorf("a new selection queued no broadcast: %v", err)
	}
	// Until the target takes the new selection's snapshot it is not
	// current, even once the queued request is sent and accepted.
	if !src.target("dr").BroadcastAt.IsZero() {
		t.Error("the old selection's broadcast still counts")
	}
	if out, err := src.targets.Broadcast(ctx, "dr"); err != nil || out != accessfed.BroadcastQueued {
		t.Errorf("broadcast before the new snapshot = %v, %v; want queued", out, err)
	}
	w.settle(t)
	if src.target("dr").BroadcastAt.IsZero() {
		t.Error("the new selection's snapshot was not recorded")
	}
	if out, err := src.targets.Broadcast(ctx, "dr"); err != nil || out != accessfed.BroadcastCurrent {
		t.Errorf("broadcast after the new snapshot = %v, %v; want current", out, err)
	}
	// A patch that changes nothing in the selection keeps the broadcast.
	same := groups
	if got, err := src.targets.Patch(ctx, "dr", accessfed.Patch{Entities: &same}); err != nil || got.BroadcastAt.IsZero() {
		t.Errorf("an unchanged selection = %+v, %v", got, err)
	}

	off, none := false, model.PatternFilter{}
	if got, err = src.targets.Patch(ctx, "dr", accessfed.Patch{Active: &off, GroupFilters: &none}); err != nil ||
		got.Active || len(got.GroupFilters.Include) != 0 || !slices.Equal(got.Entities, groups) {
		t.Errorf("deactivated = %+v, %v", got, err)
	}
	if stored := src.target("dr"); stored.Active || !stored.ForceOverride {
		t.Errorf("stored = %+v", stored)
	}

	other, elsewhere, robots := "x", "http://elsewhere/access", []model.FederatedEntity{"ROBOTS"}
	for label, c := range map[string]struct {
		name string
		p    accessfed.Patch
		want error
	}{
		"rename":       {"dr", accessfed.Patch{Name: &other}, accessfed.ErrNameFixed},
		"move":         {"dr", accessfed.Patch{URL: &elsewhere}, accessfed.ErrURLFixed},
		"unknown type": {"dr", accessfed.Patch{Entities: &robots}, kernel.ErrInvalid},
		"absent":       {"zz", accessfed.Patch{}, kernel.ErrNotFound},
	} {
		if _, err := src.targets.Patch(ctx, c.name, c.p); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", label, err, c.want)
		}
	}
	// A peer removed since cannot be named either.
	if err := src.store.Peers().Delete(ctx, dst.id); err != nil {
		t.Fatal(err)
	}
	if _, err := src.targets.Patch(ctx, "dr", accessfed.Patch{URL: &url}); !errors.Is(err, accessfed.ErrURLFixed) {
		t.Errorf("the url of a removed peer: %v", err)
	}
}

// TestUnitAccessTargetsAdmitAndIneligible: Admit is the operations' caller
// check, and a target selecting nothing has nothing to broadcast.
func TestUnitAccessTargetsAdmitAndIneligible(t *testing.T) {
	_, src, dst := twoNodes(t)
	ctx := t.Context()
	src.register(model.AccessFederationTarget{Name: "dr", PeerInstanceID: dst.id, Active: true, Entities: []model.FederatedEntity{}})
	if out, err := src.targets.Broadcast(ctx, "dr"); err != nil || out != accessfed.BroadcastIneligible {
		t.Errorf("broadcast selecting nothing: %v, %v", out, err)
	}
	tg := src.targets
	if err := tg.Admit(ctx); err != nil {
		t.Errorf("no Authorize: %v", err)
	}
	tg.Authorize = func(context.Context) error { return kernel.ErrForbidden }
	if err := tg.Admit(ctx); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("Admit = %v", err)
	}
	for name, call := range map[string]func() error{
		"Peer": func() error { _, err := tg.Peer(ctx, "x"); return err },
		"URLs": func() error { _, err := tg.URLs(ctx); return err },
		"Patch": func() error {
			_, err := tg.Patch(ctx, "dr", accessfed.Patch{})
			return err
		},
	} {
		if err := call(); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

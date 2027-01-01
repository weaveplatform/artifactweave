package releases

import (
	"context"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/lifecycle"
)

// canPromote reports whether the module has what a promotion's work needs
// beside BundleItems: the stages and the repositories assigned to them.
func (m *Module) canPromote() bool {
	return m.deps.Access.Stages != nil && m.deps.Repositories != nil && m.deps.BundleItems != nil
}

// promoter places the files of promotions.
func (m *Module) promoter() lifecycle.Promoter {
	d := m.deps
	return lifecycle.Promoter{
		Store: d.Store, Items: d.BundleItems, Stages: d.Access.Stages, Repositories: d.Repositories,
		Snapshot: m.snapshotter(), Evidence: m.evidence(), BaseURL: d.BaseURL, Now: d.Now, Log: d.Log,
	}
}

// promotions is the promotion service, nil without the release bundle v2
// service, whose ports it shares, or without what canPromote asks for.
func (m *Module) promotions() *lifecycle.Service {
	bundles := m.bundlesV2()
	if bundles == nil || !m.canPromote() {
		return nil
	}
	d := m.deps
	return &lifecycle.Service{
		Store: d.Store, Items: d.BundleItems, Authority: m.authority(), Stages: d.Access.Stages,
		Repositories: d.Repositories, Signer: m.signer(), Finalizer: bundles, Work: d.Work,
		Promoter: m.promoter(), Evidence: m.evidence(), InstanceID: d.InstanceID, Now: d.Now,
	}
}

// promotionRemover removes the promotions of a version that is deleted. It
// is not promotions(): that holds the release bundle v2 service, which
// holds the deleter, which holds this. Like the protector it needs no more
// than the content writes, so a module that cannot promote still removes
// what was promoted before.
func (m *Module) promotionRemover() lifecycle.Service {
	return lifecycle.Service{Store: m.deps.Store, Items: m.deps.BundleItems, Promoter: m.promoter()}
}

// registerPromotionWork registers the handler that places a promotion's
// files, when the module can promote.
func (m *Module) registerPromotionWork(queue *work.Queue) error {
	if !m.canPromote() {
		return nil
	}
	// Built at each item: the recorder may be registered after the work is.
	if err := queue.Handle(lifecycle.PromoteKind, func(ctx context.Context, item work.WorkItem) error {
		return m.promoter().Handle(ctx, item)
	}); err != nil {
		return fmt.Errorf("register release bundle v2 promotions: %w", err)
	}
	return nil
}

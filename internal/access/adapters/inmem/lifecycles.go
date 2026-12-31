package inmem

import (
	"context"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// lifecycles holds the promote stages of each stored lifecycle by project
// key, "" for the global one. A key with no stages is a lifecycle set to
// empty; an absent key is one never set.
func (p projectStore) lifecycles() *memtx.Table[string, []string] {
	return memtx.TableOf[string, []string](p.s.Store, "lifecycles")
}

func (p projectStore) Lifecycle(ctx context.Context, projectKey string) (stages []string, stored bool, err error) {
	err = p.s.Do(ctx, func() error {
		stages, stored = p.lifecycles().Get(projectKey)
		if len(stages) == 0 {
			stages = nil // as the SQL store reads no rows
		}
		return nil
	})
	return slices.Clone(stages), stored, err
}

func (p projectStore) PutLifecycle(ctx context.Context, projectKey string, stages []string) error {
	return p.s.projectWrite(ctx, func(context.Context) error {
		if err := p.requireProject(projectKey); err != nil {
			return err
		}
		p.lifecycles().Put(projectKey, slices.Clone(stages))
		return nil
	})
}

func (p projectStore) StoredLifecycles(ctx context.Context) ([]string, error) {
	return p.lifecycleKeys(ctx, func([]string) bool { return true })
}

func (p projectStore) LifecyclesNaming(ctx context.Context, stage string) ([]string, error) {
	return p.lifecycleKeys(ctx, func(stages []string) bool { return slices.Contains(stages, stage) })
}

func (p projectStore) lifecycleKeys(ctx context.Context, keep func([]string) bool) ([]string, error) {
	var out []string
	err := p.s.Do(ctx, func() error {
		for key, stages := range p.lifecycles().Rows {
			if keep(stages) {
				out = append(out, key)
			}
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}

// forgetStage takes a deleted stage out of every lifecycle that names it.
func (p projectStore) forgetStage(name string) {
	for key, stages := range p.lifecycles().Rows {
		if slices.Contains(stages, name) {
			p.lifecycles().Put(key, slices.DeleteFunc(slices.Clone(stages), func(s string) bool { return s == name }))
		}
	}
}

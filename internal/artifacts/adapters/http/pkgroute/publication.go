package pkgroute

import (
	"context"
	"fmt"
	"net/http"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// Tx refreshes the original caller before a protocol takes metadata locks and
// retains that authority through its transaction. Streaming and network calls
// belong outside fn. fn receives the current caller and decider in its context.
func (k *Kit) Tx(ctx context.Context, fn func(context.Context) error) error {
	err := k.o.Store.Tx(ctx, func(ctx context.Context) error {
		if k.o.CurrentAccess != nil {
			p, d, err := k.o.CurrentAccess(ctx)
			if err != nil {
				return err
			}
			if d == nil {
				return httpkit.Denied(p)
			}
			ctx = accessapi.WithCaller(ctx, p, d)
		}
		return fn(ctx)
	})
	if err != nil {
		return fmt.Errorf("package publication transaction: %w", err)
	}
	return nil
}

func (k *Kit) writeTarget(c repo.Config, path string) item.Target {
	target := item.Target{Repo: c, Path: path}
	if k.o.CurrentAccess != nil {
		target.CheckCurrent = func(ctx context.Context, path string, folder bool, want accessapi.Actions) error {
			p, d, err := k.o.CurrentAccess(ctx)
			if err != nil {
				return err
			}
			if d == nil {
				return httpkit.Denied(p)
			}
			allows := d.Allows
			if folder {
				allows = d.AllowsFolder
			}
			if !allows(accessapi.ResourceArtifact, port.Target(c), path, want) {
				return fmt.Errorf("%w: %w", item.ErrPermissionDenied, httpkit.Denied(p))
			}
			return nil
		}
	}
	return target
}

// GateCreate runs BEFORE_CREATE (HOOK-03) for a file of size bytes about
// to be stored at path in the request's repository, for a protocol that
// stores it inside a transaction of its own, where no worker may run. It
// must run before that transaction, whose context the protocol then
// marks with item.WithCreatesGated. A refusal is answered as any item
// error: 409 with the worker's message in the protocol's envelope.
func (k *Kit) GateCreate(r *http.Request, path string, size int64) error {
	c := RequestFrom(r).Repo
	d := item.Deploy{Target: k.writeTarget(c, path)}
	if err := k.o.Items().GateCreate(r.Context(), d, size, false); err != nil {
		return k.o.ItemError(r.Context(), "deploy", err)
	}
	return nil
}

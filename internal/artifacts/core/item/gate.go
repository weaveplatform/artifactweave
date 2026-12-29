package item

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ErrGateInTransaction is a write gate asked while the store holds a
// metadata transaction open on ctx. Baseline rule 13 forbids it: a worker
// runs in a helper process for up to 20 s, and every writer queued behind
// the transaction's locks would wait for it. No call site does it; the
// check proves that for each one, so a change that moves a gate inside a
// transaction fails its write, and its tests, rather than slowing every
// writer in production.
var ErrGateInTransaction = errors.New("item: a write gate was asked inside a metadata transaction")

// createsGatedKey marks a context whose creates its caller already gated.
type createsGatedKey struct{}

// WithCreatesGated marks ctx's writes as gated by the caller, which ran
// GateUpload and GateCreate for them before opening the transaction it
// makes them in, as the registry does for a manifest it writes into
// several folders. The item gates then skip them, as they must inside a
// transaction (ErrGateInTransaction).
func WithCreatesGated(ctx context.Context) context.Context {
	return context.WithValue(ctx, createsGatedKey{}, true)
}

// txProbe is a store that reports whether ctx is inside one of its
// transactions: both composite stores are.
type txProbe interface {
	InTx(ctx context.Context) bool
}

// wants reports whether action's gate asks to run for a write of p in c.
// It is false without a gate, for a remote cache's write (HOOK-10 gates
// cache fills), and for the writes no item gate covers: the server's own
// (artifactevents.WithServerWrite), a release bundle's, a federated
// member's change, which its origin gated, and those whose caller already
// gated them (WithCreatesGated). Only then is the gate's in-memory index
// asked, so a write no worker selects reads no store and builds nothing.
func (s *Service) wants(ctx context.Context, action string, c repo.Config, cached bool, p string) bool {
	if s.Gate == nil || cached || artifactevents.IsServerWrite(ctx) ||
		artifactevents.IsBundleWrite(ctx) || artifactevents.IsRemote(ctx) {
		return false
	}
	if gated, _ := ctx.Value(createsGatedKey{}).(bool); gated {
		return false
	}
	return s.Gate.Wants(action, c.Key, p)
}

// before runs action's gate for p in c, once wants said yes: payload builds
// the worker's input for the caller ctx carries. A refusal is a
// *format.RejectionError of 409 whose Cause is the *artapi.GateRefusal, so
// every API answers it in its own envelope (baseline rule 8); a warning is
// added to ctx's carrier. A gate that cannot decide lets the write proceed,
// as a failing worker does [I] (HOOK-01).
func (s *Service) before(
	ctx context.Context, action string, c repo.Config, p string, payload func(kernel.Principal) any,
) (artapi.GateDecision, error) {
	if probe, ok := s.Store.(txProbe); ok && probe.InTx(ctx) {
		return artapi.GateDecision{}, fmt.Errorf("%w: %s for %s/%s", ErrGateInTransaction, action, c.Key, p)
	}
	principal, _ := kernel.FromContext(ctx)
	d, err := s.Gate.Before(ctx, artapi.GateRequest{
		Action: action, RepoKey: c.Key, Path: p, Principal: principal, Payload: payload(principal),
	})
	if err != nil {
		return artapi.GateDecision{}, nil //nolint:nilerr // a gate that cannot decide proceeds [I]
	}
	switch d.Outcome {
	case artapi.GateRefuse:
		return d, gateRefusal(d, action, c.Key, p)
	case artapi.GateWarn:
		artapi.AddGateWarning(ctx, d.Message)
	}
	return d, nil
}

// refusedTexts are the refusals of a worker that sent no message, naming
// the item and the worker [I], as HOOK-01's download refusal does.
var refusedTexts = map[string]string{
	artapi.ActionBeforeUpload: "Upload of '%s/%s' was refused by worker '%s'",
	artapi.ActionBeforeCreate: "Creation of '%s/%s' was refused by worker '%s'",
	artapi.ActionBeforeCopy:   "Copy of '%s/%s' was refused by worker '%s'",
	artapi.ActionBeforeMove:   "Move of '%s/%s' was refused by worker '%s'",
	artapi.ActionBeforeDelete: "Delete of '%s/%s' was refused by worker '%s'",

	artapi.ActionBeforePropertyCreate: "Setting a property of '%s/%s' was refused by worker '%s'",
	artapi.ActionBeforePropertyDelete: "Removing a property of '%s/%s' was refused by worker '%s'",
}

// gateRefusal is the 409 a refused decision answers with, as 7.161.26's
// RepoFilter answers a WorkerStopException.
func gateRefusal(d artapi.GateDecision, action, key, p string) error {
	if d.Message == "" {
		d.Message = fmt.Sprintf(refusedTexts[action], key, p, d.Worker)
	}
	return &format.RejectionError{Status: http.StatusConflict, Message: d.Message, Cause: d.Refusal(action)}
}

// msgRetargetRefused is the refusal of a modifiedRepoPath the write cannot
// go to [I]: JFrog documents the member, not what an unusable one answers.
const msgRetargetRefused = "Worker '%s' moved the upload to '%s/%s', where it cannot be stored"

// retargetRefusal is the 403 for a modifiedRepoPath to key/p that the
// write may not go to; cause, when not nil, says why.
func retargetRefusal(worker, key, p string, cause error) error {
	return &format.RejectionError{
		Status: http.StatusForbidden, Message: fmt.Sprintf(msgRetargetRefused, worker, key, p), Cause: cause,
	}
}

// beforeUpload runs BEFORE_UPLOAD for d, once per client deploy request
// and before any of its body is read. A worker's modifiedRepoPath moves d
// when retarget is set and d.Retarget accepts the new place: it must be a
// local or federated repository the caller may deploy to, which
// d.Retarget checks, and the edge's read-only rule must let it through.
// BEFORE_UPLOAD is not asked again for the new place, so no worker can
// loop. Where the write cannot move (retarget unset: an Upload whose
// caller stores the item itself, or a registry manifest), or Retarget
// refuses, the deploy is refused with 403 and nothing is stored [I]; it
// is never stored at the place the worker moved it from.
func (s *Service) beforeUpload(ctx context.Context, d *Deploy, retarget bool) error {
	full := strings.Trim(d.Path, "/")
	// A pathless upload (a package publish whose path comes from its
	// content) has no item to ask about yet: its BEFORE_CREATE asks when
	// the path is known [I].
	if full == "" || !s.wants(ctx, artapi.ActionBeforeUpload, d.Repo, d.Cached, full) {
		return nil
	}
	dec, err := s.before(ctx, artapi.ActionBeforeUpload, d.Repo, full, func(p kernel.Principal) any {
		client := artapi.GateClientFrom(ctx)
		return artapi.UploadPayload{
			Metadata:           s.uploadMetadata(client, d.Repo, full, false, client.ContentLength, d.Trusted),
			Headers:            artapi.GateHeaders(client.Header),
			UserContext:        artapi.NewGateUserContext(p),
			ArtifactProperties: gateProperties(d.Properties),
			Class:              d.Repo.Class,
		}
	})
	if err != nil || dec.ModifiedRepoPath == "" || dec.ModifiedRepoPath == d.Repo.Key+"/"+full {
		return err
	}
	key, p, _ := strings.Cut(dec.ModifiedRepoPath, "/")
	if !retarget || d.Retarget == nil {
		return retargetRefusal(dec.Worker, key, p, nil)
	}
	moved, err := d.Retarget(ctx, *d, key, p)
	if err != nil {
		var refused *format.RejectionError
		if errors.As(err, &refused) || errors.Is(err, kernel.ErrForbidden) || errors.Is(err, kernel.ErrNotFound) {
			return retargetRefusal(dec.Worker, key, p, err)
		}
		return fmt.Errorf("item: resolve modifiedRepoPath %s: %w", dec.ModifiedRepoPath, err)
	}
	if moved.Repo.Class != repo.Local && moved.Repo.Class != repo.Federated {
		return retargetRefusal(dec.Worker, key, p, nil)
	}
	if err := s.EdgeGate(ctx, moved.Repo, moved.Cached); err != nil {
		return retargetRefusal(dec.Worker, key, p, err)
	}
	// A worker must not move an upload into the evidence folder. The
	// refusal is the folder's own, as for an upload sent there directly.
	if err := s.EvidenceGate(ctx, moved.Repo, moved.Cached, moved.Path); err != nil {
		return err
	}
	*d = moved
	return nil
}

// GateUpload runs BEFORE_UPLOAD for d, for a caller that writes the item
// in a transaction of its own (the registry's manifest push), before it
// stores any content. A modifiedRepoPath cannot move such a write and
// refuses it (beforeUpload).
func (s *Service) GateUpload(ctx context.Context, d Deploy) error {
	return s.beforeUpload(ctx, &d, false)
}

// GateCreate runs BEFORE_CREATE for the item d would create, of size
// bytes (a folder when folder is set), for a caller that creates it in a
// transaction of its own: the registry's manifests, the trash can's and
// the archive's restores. It must run before that transaction opens.
func (s *Service) GateCreate(ctx context.Context, d Deploy, size int64, folder bool) error {
	return s.beforeCreate(ctx, d, size, folder)
}

// beforeCreate runs BEFORE_CREATE for the item d would create at d.Path:
// after its content is committed to the blob store, and before the
// metadata transaction that records it. A refused deploy leaves only
// content no item references, which garbage collection removes as an
// orphan (decision 0010).
func (s *Service) beforeCreate(ctx context.Context, d Deploy, size int64, folder bool) error {
	full := strings.Trim(d.Path, "/")
	if !s.wants(ctx, artapi.ActionBeforeCreate, d.Repo, d.Cached, full) {
		return nil
	}
	_, err := s.before(ctx, artapi.ActionBeforeCreate, d.Repo, full, func(p kernel.Principal) any {
		client := artapi.GateClientFrom(ctx)
		now := s.now().UnixMilli()
		repoPath := artapi.NewGateRepoPath(d.Repo.Key, full, folder)
		return artapi.CreatePayload{
			Metadata: s.uploadMetadata(client, d.Repo, full, folder, size, d.Trusted),
			ItemInfo: artapi.GateItemInfo{
				RepoPath: repoPath, Name: path.Base(full), Created: now, LastModified: now,
			},
			UserContext: artapi.NewGateUserContext(p),
			Class:       d.Repo.Class,
		}
	})
	return err
}

// beforeFolders runs BEFORE_CREATE for each folder from the root down to
// dir that does not exist yet, parents first. A folder that exists is not
// created, so its existence is read, and only for a folder a worker
// wants: a folder create no worker selects reads nothing more.
func (s *Service) beforeFolders(ctx context.Context, d Deploy, dir string) error {
	if dir == "" || dir == "." {
		return nil
	}
	for i := 0; i <= len(dir); i++ {
		if i < len(dir) && dir[i] != '/' {
			continue
		}
		p := dir[:i]
		if !s.wants(ctx, artapi.ActionBeforeCreate, d.Repo, d.Cached, p) {
			continue
		}
		_, err := s.Store.Items().Get(ctx, d.Repo.Key, d.Cached, p)
		switch {
		case err == nil:
			continue
		case !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("item: get %s: %w", p, err)
		}
		f := d
		f.Path = p
		if err := s.beforeCreate(ctx, f, 0, true); err != nil {
			return err
		}
	}
	return nil
}

// uploadMetadata is the UploadMetadata of a write of p in c.
func (s *Service) uploadMetadata(
	client artapi.GateClient, c repo.Config, p string, folder bool, length int64, trusted bool,
) artapi.UploadMetadata {
	if folder {
		length = 0
	}
	return artapi.UploadMetadata{
		RepoPath:             artapi.NewGateRepoPath(c.Key, p, folder),
		ContentLength:        length,
		LastModified:         s.now().UnixMilli(),
		TrustServerChecksums: trusted,
		ServletContextURL:    client.ServletContextURL,
		RepoType:             artapi.GateRepoType(c.Class),
	}
}

// gateProperties is props as a worker payload's artifactProperties.
func gateProperties(props model.Properties) map[string]artapi.GatePropertyValue {
	out := make(map[string]artapi.GatePropertyValue, len(props))
	for k, v := range props {
		out[k] = artapi.GatePropertyValue{Value: append([]string(nil), v...)}
	}
	return out
}

package definitions

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// The seven Chain operations of JFrog's Workers API family
// (jfrog-platform-workers-api: createchain, listchains, getchain,
// updatechain, deletechain, addchainmember, removechainmember). A Chain
// belongs to one project and groups workers of that project or with no
// project; a worker is in at most one. Only platform administrators may add
// a worker with no project (403 otherwise). The answers 7.x documents are
// kept: 400 for an invalid body, no projectKey, an unknown project or
// worker, a worker of another project, or more than model.MaxChainShared
// shared keys; 409 for a key that exists, a worker in another chain, or a
// concurrent update; the last member's removal deletes the chain.

// Refusal is a Chain operation's refusal: Kind is kernel.ErrNotFound or
// kernel.ErrConflict, and the text is what the client reads. Refusals of
// the body match model.ErrInvalidWorker, as a definition's do.
type Refusal struct {
	Kind error
	Msg  string
}

func (r Refusal) Error() string { return r.Msg }
func (r Refusal) Unwrap() error { return r.Kind }

func chainMissing(key string) error {
	return Refusal{Kind: kernel.ErrNotFound, Msg: "Chain '" + key + "' not found"}
}

func conflict(format string, args ...any) error {
	return Refusal{Kind: kernel.ErrConflict, Msg: fmt.Sprintf(format, args...)}
}

// ErrInChain refuses deleting a worker that belongs to a Chain, with 7.x's
// text (deleteworker.md: "Conflict - Worker belongs to a Chain").
var ErrInChain = Refusal{Kind: kernel.ErrConflict, Msg: "Worker belongs to a Chain"}

// SharedEntry is one element of a Chain's properties or secrets as sent:
// Remove is markedForRemoval and Recover markedForRecovery.
type SharedEntry struct {
	Key     string
	Value   *string
	Remove  bool
	Recover bool
}

// ChainCreate is a create as the request sent it.
type ChainCreate struct {
	Key         string
	ProjectKey  string
	Description *string
	Workers     []string
	Properties  []SharedEntry
	Secrets     []SharedEntry
}

// ChainUpdate is an update as the request sent it: a nil field was not
// sent and keeps the stored value.
type ChainUpdate struct {
	Key         string
	Description *string
	Properties  *[]SharedEntry
	Secrets     *[]SharedEntry
}

// chainFor authenticates the caller and reads the chain key names, which a
// platform administrator, or the administrator of the chain's project, may
// act on. Anyone else is refused with 403 whether or not the chain exists,
// so a refusal never tells that it does [I]; only an admitted caller learns
// that it does not (404). platform reports which of the two was admitted.
func (s *Service) chainFor(ctx, tctx context.Context, key string) (model.Chain, bool, error) {
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		return model.Chain{}, false, err //nolint:wrapcheck // the typed refusal carries its status
	}
	_, platform, _ := admit(ctx, "")
	c, err := s.d.Store.Workers().Chain(tctx, key)
	switch {
	case err != nil && !errors.Is(err, kernel.ErrNotFound):
		return model.Chain{}, false, fmt.Errorf("get chain %q: %w", key, err)
	case platform && err != nil:
		return model.Chain{}, false, chainMissing(key)
	case platform:
		return c, true, nil
	case err != nil:
		return model.Chain{}, false, kernel.ErrForbidden
	}
	if _, _, err := admit(ctx, c.ProjectKey); err != nil {
		return model.Chain{}, false, kernel.ErrForbidden
	}
	return c, false, nil
}

// createShared applies a create's entries in order to no stored keys. An
// entry marked for removal is skipped, since removal only means something
// on update [I]; a later entry for a key replaces an earlier one.
func createShared(kind string, entries []SharedEntry) (map[string]string, error) {
	out := map[string]string{}
	for _, e := range entries {
		if err := checkEntry(kind, e); err != nil {
			return nil, err
		}
		if e.Remove {
			continue
		}
		v, err := entryValue(kind, e)
		if err != nil {
			return nil, err
		}
		out[e.Key] = v
	}
	return out, nil
}

// checkEntry refuses an entry without a key, and markedForRecovery on a
// property, which 7.x defines for secrets only [I].
func checkEntry(kind string, e SharedEntry) error {
	switch {
	case e.Key == "":
		return invalid("a shared %s needs a key", kind)
	case e.Recover && kind == "property":
		return invalid("markedForRecovery applies to secrets only, not to property %q", e.Key)
	}
	return nil
}

// entryValue is an entry's value, which 7.x requires unless the entry is
// marked for removal: a property's must not be empty, a secret's may.
func entryValue(kind string, e SharedEntry) (string, error) {
	switch {
	case e.Value == nil:
		return "", invalid("shared %s %q needs a value", kind, e.Key)
	case *e.Value == "" && kind == "property":
		return "", invalid("shared property %q needs a non-empty value", e.Key)
	}
	return *e.Value, nil
}

// mergeProperties applies an update's entries to the stored properties in
// order: a value adds or replaces the key, markedForRemoval deletes it, and
// keys not sent are kept (updatechain.md). Removing a key the chain does not
// hold changes nothing [I].
func mergeProperties(stored map[string]string, entries []SharedEntry) (map[string]string, error) {
	out := maps.Clone(stored)
	if out == nil {
		out = map[string]string{}
	}
	for _, e := range entries {
		if err := checkEntry("property", e); err != nil {
			return nil, err
		}
		if e.Remove {
			delete(out, e.Key)
			continue
		}
		v, err := entryValue("property", e)
		if err != nil {
			return nil, err
		}
		out[e.Key] = v
	}
	return out, nil
}

// mergeSecrets applies an update's entries to the stored secret names in
// order, and returns the names that remain, the new values to seal and the
// stored names to delete. A value is replaced by sending the key marked for
// removal and then with its new value (updatechain.md). markedForRecovery
// keeps a stored secret, with its stored value, that an earlier entry
// marked for removal; on a key the chain did not hold it is refused [I].
func mergeSecrets(stored []string, entries []SharedEntry) (remain int, put map[string]string, remove []string, err error) {
	had := map[string]bool{}
	state := map[string]*string{} // nil: the stored value
	for _, k := range stored {
		had[k] = true
		state[k] = nil
	}
	for _, e := range entries {
		if err := checkEntry("secret", e); err != nil {
			return 0, nil, nil, err
		}
		switch {
		case e.Recover && e.Remove:
			return 0, nil, nil, invalid("secret %q cannot be marked both for removal and for recovery", e.Key)
		case e.Recover:
			if !had[e.Key] {
				return 0, nil, nil, invalid("secret %q marked for recovery is not one of the chain's", e.Key)
			}
			state[e.Key] = nil
		case e.Remove:
			delete(state, e.Key)
		default:
			v, err := entryValue("secret", e)
			if err != nil {
				return 0, nil, nil, err
			}
			state[e.Key] = &v
		}
	}
	put = map[string]string{}
	for k, v := range state {
		if v != nil {
			put[k] = *v
		}
	}
	for _, k := range stored {
		if _, ok := state[k]; !ok {
			remove = append(remove, k)
		}
	}
	return len(state), put, remove, nil
}

// withinLimit refuses more shared keys than a chain holds.
func withinLimit(n int) error {
	if n > model.MaxChainShared {
		return invalid("a chain holds at most %d shared properties and secrets together, not %d",
			model.MaxChainShared, n)
	}
	return nil
}

// projectExists refuses a project that does not exist.
func (s *Service) projectExists(ctx context.Context, project string) error {
	if s.d.Projects == nil {
		return invalid("project %q does not exist", project)
	}
	if err := s.d.Projects.Exists(ctx, project); err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			return invalid("project %q does not exist", project)
		}
		return fmt.Errorf("project %q: %w", project, err)
	}
	return nil
}

// admitMember reads worker under its row lock, so a concurrent delete of
// it waits, and refuses it as a member of c: unknown or of another project
// 400, with no project 403 unless the caller is a platform administrator,
// and in another chain 409. It reports whether it is already c's member.
func (s *Service) admitMember(tctx context.Context, c model.Chain, worker string, platform bool) (bool, error) {
	w, err := s.d.Store.Workers().Lock(tctx, worker)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return false, invalid("worker %q does not exist", worker)
	case err != nil:
		return false, fmt.Errorf("get worker %q: %w", worker, err)
	case w.ProjectKey != "" && w.ProjectKey != c.ProjectKey:
		// The worker's own project is not named: a project administrator
		// learns nothing of the others.
		return false, invalid("worker %q does not belong to project %q", worker, c.ProjectKey)
	case w.ProjectKey == "" && !platform:
		return false, kernel.ErrForbidden
	case w.ChainKey == c.Key:
		return true, nil
	case w.ChainKey != "":
		return false, conflict("Worker '%s' already belongs to a Chain", worker)
	}
	return false, nil
}

// keepsChainProject refuses an update that would move a Chain's member to
// another project than the chain's, which would break the rule that every
// member belongs to the chain's project or to none. 7.x documents no answer
// for it; 400 asks for the worker to leave the chain first [I].
func (s *Service) keepsChainProject(tctx context.Context, before, after model.Worker) error {
	if before.ChainKey == "" || after.ProjectKey == "" || after.ProjectKey == before.ProjectKey {
		return nil
	}
	c, err := s.d.Store.Workers().Chain(tctx, before.ChainKey)
	if err != nil {
		return fmt.Errorf("get chain %q: %w", before.ChainKey, err)
	}
	if after.ProjectKey != c.ProjectKey {
		return invalid("worker %q belongs to Chain %q of project %q; remove it from the Chain before "+
			"moving it to project %q", before.Key, c.Key, c.ProjectKey, after.ProjectKey)
	}
	return nil
}

// CreateChain creates a chain from existing workers and answers it as
// stored. The caller is authorised for the body's projectKey before
// anything is read.
func (s *Service) CreateChain(ctx context.Context, in ChainCreate) (model.Chain, error) {
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		return model.Chain{}, err //nolint:wrapcheck // the typed refusal carries its status
	}
	if in.ProjectKey == "" {
		return model.Chain{}, invalid("projectKey is required")
	}
	_, platform, err := admit(ctx, in.ProjectKey)
	if err != nil {
		return model.Chain{}, err
	}
	if err := validKey(in.Key); err != nil {
		return model.Chain{}, err
	}
	if len(in.Workers) == 0 {
		return model.Chain{}, invalid("workers must name at least one worker")
	}
	seen := map[string]bool{}
	for _, w := range in.Workers {
		if w == "" || seen[w] {
			return model.Chain{}, invalid("workers must name each worker once, by a non-empty key")
		}
		seen[w] = true
	}
	props, err := createShared("property", in.Properties)
	if err != nil {
		return model.Chain{}, err
	}
	secrets, err := createShared("secret", in.Secrets)
	if err != nil {
		return model.Chain{}, err
	}
	if err := withinLimit(len(props) + len(secrets)); err != nil {
		return model.Chain{}, err
	}
	if err := s.projectExists(ctx, in.ProjectKey); err != nil {
		return model.Chain{}, err
	}
	c := model.Chain{
		Key: in.Key, ProjectKey: in.ProjectKey, Description: deref(in.Description),
		Members: slices.Sorted(maps.Keys(seen)), Properties: props,
	}
	var out model.Chain
	err = s.d.Store.Tx(ctx, func(tctx context.Context) error {
		ws := s.d.Store.Workers()
		if _, err := ws.Chain(tctx, in.Key); err == nil {
			return conflict("Chain '%s' already exists", in.Key)
		} else if !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("get chain %q: %w", in.Key, err)
		}
		for _, w := range in.Workers {
			if _, err := s.admitMember(tctx, c, w, platform); err != nil {
				return err
			}
		}
		if err := ws.CreateChain(tctx, c, secrets); err != nil {
			if errors.Is(err, kernel.ErrConflict) {
				return conflict("Chain '%s' already exists, or a worker already belongs to a Chain", in.Key)
			}
			return fmt.Errorf("create chain %q: %w", in.Key, err)
		}
		var err error
		if out, err = ws.Chain(tctx, in.Key); err != nil {
			return fmt.Errorf("read chain %q: %w", in.Key, err)
		}
		return nil
	})
	return out, err //nolint:wrapcheck // the callback names its failures, and a refusal's text must stay whole
}

// ListChains lists the chains, all of them to a platform administrator who
// names no project, and one project's to that project's administrator.
func (s *Service) ListChains(ctx context.Context, project string) ([]model.Chain, error) {
	if _, _, err := admit(ctx, project); err != nil {
		return nil, err
	}
	list, err := s.d.Store.Workers().Chains(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("list chains: %w", err)
	}
	return list, nil
}

// GetChain returns one chain, the keys of its secrets without their values.
func (s *Service) GetChain(ctx context.Context, key string) (model.Chain, error) {
	var out model.Chain
	err := s.d.Store.ReadTx(ctx, func(tctx context.Context) error {
		var err error
		out, _, err = s.chainFor(ctx, tctx, key)
		return err
	})
	return out, err //nolint:wrapcheck // as CreateChain
}

// UpdateChain changes a chain's description and merges its shared keys,
// and answers the chain as stored. An update that another one overtook
// between this one's read and its write is refused with 409, which 7.x
// documents as safe to retry.
func (s *Service) UpdateChain(ctx context.Context, in ChainUpdate) (model.Chain, error) {
	var out model.Chain
	err := s.d.Store.Tx(ctx, func(tctx context.Context) error {
		c, _, err := s.chainFor(ctx, tctx, in.Key)
		if err != nil {
			return err
		}
		next := c
		if in.Description != nil {
			next.Description = *in.Description
		}
		if in.Properties != nil {
			if next.Properties, err = mergeProperties(c.Properties, *in.Properties); err != nil {
				return err
			}
		}
		secrets := len(c.SecretKeys)
		var (
			put    map[string]string
			remove []string
		)
		if in.Secrets != nil {
			if secrets, put, remove, err = mergeSecrets(c.SecretKeys, *in.Secrets); err != nil {
				return err
			}
		}
		if err := withinLimit(len(next.Properties) + secrets); err != nil {
			return err
		}
		ws := s.d.Store.Workers()
		if err := ws.UpdateChain(tctx, next, put, remove); err != nil {
			switch {
			case errors.Is(err, kernel.ErrConflict):
				return conflict("Chain '%s' was changed meanwhile; retry", in.Key)
			case errors.Is(err, kernel.ErrNotFound):
				return chainMissing(in.Key)
			}
			return fmt.Errorf("update chain %q: %w", in.Key, err)
		}
		if out, err = ws.Chain(tctx, in.Key); err != nil {
			return fmt.Errorf("read chain %q: %w", in.Key, err)
		}
		return nil
	})
	return out, err //nolint:wrapcheck // as CreateChain
}

// DeleteChain deletes a chain; its workers are kept and belong to no chain.
func (s *Service) DeleteChain(ctx context.Context, key string) error {
	return s.d.Store.Tx(ctx, func(tctx context.Context) error { //nolint:wrapcheck // as CreateChain
		if _, _, err := s.chainFor(ctx, tctx, key); err != nil {
			return err
		}
		if err := s.d.Store.Workers().DeleteChain(tctx, key); err != nil {
			if errors.Is(err, kernel.ErrNotFound) {
				return chainMissing(key)
			}
			return fmt.Errorf("delete chain %q: %w", key, err)
		}
		return nil
	})
}

// AddChainMember adds an existing worker to a chain; adding a member again
// changes nothing (addchainmember.md).
func (s *Service) AddChainMember(ctx context.Context, key, worker string) error {
	return s.d.Store.Tx(ctx, func(tctx context.Context) error { //nolint:wrapcheck // as CreateChain
		c, platform, err := s.chainFor(ctx, tctx, key)
		if err != nil {
			return err
		}
		if worker == "" {
			return invalid("workerKey is required")
		}
		member, err := s.admitMember(tctx, c, worker, platform)
		if err != nil || member {
			return err
		}
		if err := s.d.Store.Workers().AddChainMember(tctx, key, worker); err != nil {
			switch {
			case errors.Is(err, kernel.ErrNotFound):
				return chainMissing(key)
			case errors.Is(err, kernel.ErrConflict):
				return conflict("Worker '%s' already belongs to a Chain", worker)
			}
			return fmt.Errorf("add worker %q to chain %q: %w", worker, key, err)
		}
		return nil
	})
}

// RemoveChainMember removes a worker from a chain, and deletes the chain
// with its last member (removechainmember.md). The worker is kept.
func (s *Service) RemoveChainMember(ctx context.Context, key, worker string) error {
	return s.d.Store.Tx(ctx, func(tctx context.Context) error { //nolint:wrapcheck // as CreateChain
		if _, _, err := s.chainFor(ctx, tctx, key); err != nil {
			return err
		}
		ws := s.d.Store.Workers()
		if err := ws.RemoveChainMember(tctx, key, worker); err != nil {
			if errors.Is(err, kernel.ErrNotFound) {
				return Refusal{Kind: kernel.ErrNotFound, Msg: "Worker '" + worker + "' is not a member of Chain '" + key + "'"}
			}
			return fmt.Errorf("remove worker %q from chain %q: %w", worker, key, err)
		}
		// The removal holds the chain's row lock, so no member can join
		// between this read and the delete.
		c, err := ws.Chain(tctx, key)
		if err != nil {
			return fmt.Errorf("get chain %q: %w", key, err)
		}
		if len(c.Members) > 0 {
			return nil
		}
		if err := ws.DeleteChain(tctx, key); err != nil {
			return fmt.Errorf("delete chain %q with its last member: %w", key, err)
		}
		return nil
	})
}

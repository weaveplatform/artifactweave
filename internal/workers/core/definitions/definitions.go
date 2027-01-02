package definitions

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// MaxKey is the longest worker key, in characters [I].
const MaxKey = 255

// base64Prefix marks a sourceCode sent encoded, as `jf worker deploy` sends
// it when the options document or its --base64 flag asks it to [J].
const base64Prefix = "base64:"

// Save is one create or update as the request sent it: a nil field, or a
// nil list, was not sent.
type Save struct {
	Key string
	// Action is the action name, an alias included. Application is the v2
	// definition's action.application, which must be the catalogue's
	// application for the action; v1 sends none.
	Action      *string
	Application *string
	Description *string
	Enabled     *bool
	Debug       *bool
	Shared      *bool
	// SourceCode is the source as sent, plain or base64:<encoded>.
	SourceCode *string
	// Filter is filterCriteria, nil when it was not sent.
	Filter     *Filter
	Secrets    []Entry
	Properties []Entry
	ProjectKey *string
	// Version is the v2 definition's version; v1 sends none.
	Version *model.WorkerVersion
	// QueryProject is the request's projectKey query parameter, empty when
	// it was not sent.
	QueryProject string
}

// Filter is filterCriteria: Artifact.Present records whether
// artifactFilterCriteria was sent, and Schedule is nil when schedule was
// not.
type Filter struct {
	Artifact model.WorkerFilter
	Schedule *model.Schedule
}

// Entry is one element of the secrets or properties list. Remove marks it
// for removal; a nil Value on update keeps the stored one.
type Entry struct {
	Key    string
	Value  *string
	Remove bool
}

// Definition is a stored worker as a read returns it: the worker with its
// properties, and the keys of its secrets, sorted. Secret values are never
// read out.
type Definition struct {
	model.Worker
	SecretKeys []string
}

// Observer is told of each committed change: before is nil for a create
// and after nil for a delete. It runs after the change's transaction
// commits, outside it, with the context of the call that made the change.
type Observer func(ctx context.Context, before, after *model.Worker)

// Deps are the service's collaborators.
type Deps struct {
	// Forget removes a deleted worker's last reported peak heap.
	Forget   func(string)
	Store    port.Store
	Compiler port.Compiler
	// Projects tells whether a project exists. Nil means none does, so a
	// project worker is refused.
	Projects accessapi.Projects
	// Reach tells whether a project worker's repoKeys stay within its
	// project (Reach); nil refuses a project worker that names any.
	Reach Reacher
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

// Service saves, reads, lists and deletes worker definitions (decision
// 0026), authorising the caller from the request's principal and Decider
// before anything is read.
type Service struct {
	d         Deps
	mu        sync.RWMutex
	observers []Observer
}

// New returns the service over d. It does no I/O.
func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d}
}

// Observe registers fn for every change committed after the call.
func (s *Service) Observe(fn Observer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observers = append(s.observers, fn)
}

// notify defers the observers until the transaction ctx carries commits; a
// rolled-back change tells none of them. outer is the caller's context,
// which the observers get, since the transaction's has ended by then.
func (s *Service) notify(ctx, outer context.Context, before, after *model.Worker) {
	s.mu.RLock()
	observers := slices.Clone(s.observers)
	s.mu.RUnlock()
	if len(observers) == 0 {
		return
	}
	s.d.Store.AfterCommit(ctx, func() {
		for _, o := range observers {
			o(outer, before, after)
		}
	})
}

// invalid is a refusal with 400: the message names the field.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", model.ErrInvalidWorker, fmt.Sprintf(format, args...))
}

func notFound(key string) error {
	return fmt.Errorf("worker %q: %w", key, kernel.ErrNotFound)
}

// admit authenticates the caller and admits a platform administrator, or
// the administrator of project (decision 0006: ManagesProject with
// ProjectManage). Anonymous gets 401 and everyone else 403, before
// anything is read, so a refusal never tells whether a worker exists
// (baseline rule 12). platform reports which of the two was admitted.
func admit(ctx context.Context, project string) (p kernel.Principal, platform bool, err error) {
	p, err = kernel.RequireAuthenticated(ctx)
	if err != nil {
		return p, false, err //nolint:wrapcheck // the typed refusal carries its status
	}
	d, ok := accessapi.DeciderFrom(ctx)
	switch {
	case !ok:
		// Every request the router serves carries a decider; without one
		// only the principal's own flag can grant anything.
		if p.Admin {
			return p, true, nil
		}
	case d.ManagesProject("", accessapi.ProjectManage):
		return p, true, nil
	case project != "" && d.ManagesProject(project, accessapi.ProjectManage):
		return p, false, nil
	}
	return p, false, kernel.ErrForbidden
}

// CanAuthor reports whether an admitted administrator, a platform one when
// platform is set, may supply code for a worker the creator saved, code
// that runs with the creator's full user permissions. Any platform
// administrator may, as 7.x's Update Worker asks only for Platform Admin
// (#2505); a project administrator only as the recorded creator, since
// another project administrator would gain the creator's permissions.
// Either must act with full execution scope: a mixed token can carry
// applied-permissions/user and still cap the resources it may access.
func CanAuthor(p kernel.Principal, platform bool, creator string) bool {
	if accessapi.NarrowedToken(p) || p.TokenID != "" && slices.ContainsFunc(p.Scope.Entries, func(e kernel.ScopeEntry) bool {
		return e.Kind == kernel.ScopeArtifact || e.Kind == kernel.ScopeBuild ||
			e.Kind == kernel.ScopeRepo || e.Kind == kernel.ScopeProject
	}) {
		return false
	}
	return platform || creator != "" && p.Name == creator
}

// scope is the project a save acts for: the body's projectKey, which the
// query's, when sent, must equal. The pinned client sends it in the body
// alone when it deploys (deploy_cmd.go deployRequest), and the update
// operations take no query, so the body is the one every save carries. A
// query without the body's projectKey is refused too: admitting its
// project's administrator would let them save a worker outside it.
func scope(in Save) (string, error) {
	body := deref(in.ProjectKey)
	if in.QueryProject != "" && body != in.QueryProject {
		return "", invalid("projectKey %q in the query does not match the worker's projectKey %q",
			in.QueryProject, body)
	}
	return body, nil
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// validKey applies the key syntax [I]: 1 to MaxKey characters, without a
// slash, which would not survive as the path segment the other operations
// address the worker by.
func validKey(key string) error {
	if key == "" || utf8.RuneCountInString(key) > MaxKey || strings.Contains(key, "/") {
		return invalid("key must be 1 to %d characters without /", MaxKey)
	}
	return nil
}

// PlainSource returns a sourceCode as the compiler takes it: decoded when
// it was sent as base64:<encoded>, as saved otherwise. The engine compiles
// the saved source with it, so a stored worker runs the program its save
// compiled.
func PlainSource(source string) (string, error) {
	encoded, ok := strings.CutPrefix(source, base64Prefix)
	if !ok {
		return source, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", invalid("sourceCode is not valid base64 after %q", base64Prefix)
	}
	return string(decoded), nil
}

// compile decodes a base64: source and compiles it, returning the program
// hash. A source that does not compile is a refusal carrying the
// compiler's message.
func (s *Service) compile(ctx context.Context, source string) (string, error) {
	plain, err := PlainSource(source)
	if err != nil {
		return "", err
	}
	program, err := s.d.Compiler.Compile(ctx, plain)
	if err != nil {
		var list model.CompileErrors
		if errors.Is(err, model.ErrCompile) && errors.As(err, &list) {
			return "", invalid("%s", list.Error())
		}
		return "", fmt.Errorf("compile worker: %w", err)
	}
	return program.Hash, nil
}

// apply sets the fields in sends on w: present fields replace, absent
// fields keep w's value [I].
func apply(w *model.Worker, in Save) {
	if in.Action != nil {
		w.Action = model.WorkerAction(*in.Action)
	}
	if in.Description != nil {
		w.Description = *in.Description
	}
	if in.Enabled != nil {
		w.Enabled = *in.Enabled
	}
	if in.Debug != nil {
		w.Debug = *in.Debug
	}
	if in.Shared != nil {
		w.Shared = *in.Shared
	}
	if in.SourceCode != nil {
		w.SourceCode = *in.SourceCode
	}
	if in.ProjectKey != nil {
		w.ProjectKey = *in.ProjectKey
	}
	if in.Filter != nil {
		w.Filter = in.Filter.Artifact
		w.Schedule = nil
		if sc := in.Filter.Schedule; sc != nil {
			tz := sc.Timezone
			if tz == "" {
				tz = model.DefaultTimezone
			}
			w.Schedule = &model.Schedule{Cron: sc.Cron, Timezone: tz}
		}
	}
	if in.Version != nil {
		w.Version = nil
		if *in.Version != (model.WorkerVersion{}) {
			v := *in.Version
			w.Version = &v
		}
	}
}

// validate checks the merged definition against the catalogue: the action,
// the v2 application, the filter its filter type allows or requires, the
// schedule, the patterns, the version and the project.
func (s *Service) validate(ctx context.Context, w model.Worker, in Save) error {
	action, ok := catalogue.Lookup(string(w.Action))
	if !ok {
		return invalid("action %q is not a worker action", w.Action)
	}
	if in.Application != nil && *in.Application != string(action.Application) {
		return invalid("action.application %q is not %q, the application of %s",
			*in.Application, action.Application, action.Name)
	}
	if err := validFilter(w, action); err != nil {
		return err
	}
	if v := w.Version; v != nil {
		for _, f := range []struct {
			name, value string
			limit       int
		}{
			{"versionNumber", v.Number, model.MaxVersionNumber},
			{"commitSha", v.CommitSha, model.MaxVersionCommitSha},
			{"description", v.Description, model.MaxVersionDescription},
		} {
			if utf8.RuneCountInString(f.value) > f.limit {
				return invalid("version.%s must be at most %d characters", f.name, f.limit)
			}
		}
	}
	if w.ProjectKey == "" {
		return nil
	}
	if !action.SupportProjects {
		return invalid("action %s does not support project workers", action.Name)
	}
	if s.d.Projects == nil {
		return invalid("project %q does not exist", w.ProjectKey)
	}
	if err := s.d.Projects.Exists(ctx, w.ProjectKey); err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			return invalid("project %q does not exist", w.ProjectKey)
		}
		return fmt.Errorf("project %q: %w", w.ProjectKey, err)
	}
	return s.reachable(ctx, w.ProjectKey, w.Filter.RepoKeys)
}

// validFilter applies the filter rules of the action's filterType and
// mandatoryFilter (baseline rule 6). The mandatory member is required, and
// a repository filter must name a repository, only while the worker is
// enabled: JFrog enforces them only then [J], so a disabled worker may be
// saved without one.
func validFilter(w model.Worker, a catalogue.Action) error {
	f, schedule := w.Filter, w.Schedule
	switch a.FilterType {
	case catalogue.FilterNone:
		if f.Present || schedule != nil {
			return invalid("filterCriteria is not allowed for %s", a.Name)
		}
	case catalogue.FilterRepo:
		if schedule != nil {
			return invalid("filterCriteria.schedule is not allowed for %s, which takes artifactFilterCriteria", a.Name)
		}
		if a.MandatoryFilter && w.Enabled {
			if !f.Present {
				return invalid("filterCriteria.artifactFilterCriteria is required for %s", a.Name)
			}
			if len(f.RepoKeys) == 0 && !f.AnyRepository() {
				return invalid("filterCriteria.artifactFilterCriteria must name a repository key " +
					"or set anyLocal, anyRemote or anyFederated")
			}
		}
	case catalogue.FilterSchedule:
		if f.Present {
			return invalid("filterCriteria.artifactFilterCriteria is not allowed for %s, which takes a schedule", a.Name)
		}
		if a.MandatoryFilter && w.Enabled && schedule == nil {
			return invalid("filterCriteria.schedule is required for %s", a.Name)
		}
	}
	for _, list := range []struct {
		name     string
		patterns []string
	}{{"includePatterns", f.IncludePatterns}, {"excludePatterns", f.ExcludePatterns}} {
		if slices.Contains(list.patterns, "") {
			return invalid("filterCriteria.artifactFilterCriteria.%s must not hold an empty pattern", list.name)
		}
	}
	if schedule == nil {
		return nil
	}
	if err := model.ValidateCron(schedule.Cron); err != nil {
		return invalid("filterCriteria.schedule.cron: %s", strings.TrimPrefix(err.Error(), model.ErrInvalidWorker.Error()+": "))
	}
	if err := model.ValidateTimezone(schedule.Timezone); err != nil {
		return invalid("filterCriteria.schedule.timezone: %s", strings.TrimPrefix(err.Error(), model.ErrInvalidWorker.Error()+": "))
	}
	return nil
}

// merge applies a secrets or properties list to the keys stored, in the
// order sent: `jf worker deploy` sends an existing secret as a removal
// followed by its new value (PrepareSecretsUpdate), so the order matters.
// The result maps each key that remains to its new value, or to nil to keep
// the stored one. Removing a key that does not exist, and adding one
// without a value, are refused [I].
func merge(kind string, stored []string, entries []Entry) (map[string]*string, error) {
	out := make(map[string]*string, len(stored))
	for _, k := range stored {
		out[k] = nil
	}
	for _, e := range entries {
		if e.Key == "" {
			return nil, invalid("a %s needs a key", kind)
		}
		_, exists := out[e.Key]
		switch {
		case e.Remove:
			if !exists {
				return nil, invalid("%s %q marked for removal does not exist", kind, e.Key)
			}
			delete(out, e.Key)
		case e.Value != nil:
			v := *e.Value
			out[e.Key] = &v
		case !exists:
			return nil, invalid("%s %q needs a value", kind, e.Key)
		}
	}
	return out, nil
}

// resolve turns a merge's result into the values, taking a kept key's from
// stored.
func resolve(merged map[string]*string, stored map[string]string) map[string]string {
	if len(merged) == 0 {
		return nil
	}
	out := make(map[string]string, len(merged))
	for k, v := range merged {
		if v == nil {
			out[k] = stored[k]
		} else {
			out[k] = *v
		}
	}
	return out
}

// writeSecrets stores the secrets merged holds new values for, through
// PutSecret, which seals them, and deletes the stored ones it no longer
// holds.
func writeSecrets(ctx context.Context, ws port.WorkerStore, key string, stored []string, merged map[string]*string) error {
	for _, name := range stored {
		if _, ok := merged[name]; !ok {
			if err := ws.DeleteSecret(ctx, key, name); err != nil {
				return fmt.Errorf("delete secret: %w", err)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(merged)) {
		if v := merged[name]; v != nil {
			if err := ws.PutSecret(ctx, key, name, *v); err != nil {
				return fmt.Errorf("put secret: %w", err)
			}
		}
	}
	return nil
}

// Create saves a new worker: it authorises the caller, validates the
// definition, compiles its source, and stores the worker with its secrets
// and properties in one transaction. A key that exists answers an error
// matching kernel.ErrConflict.
func (s *Service) Create(ctx context.Context, in Save) error {
	project, err := scope(in)
	if err != nil {
		if _, _, aerr := admit(ctx, in.QueryProject); aerr != nil {
			return aerr
		}
		return err
	}
	p, _, err := admit(ctx, project)
	if err != nil {
		return err
	}
	if err := validKey(in.Key); err != nil {
		return err
	}
	if in.Action == nil || in.SourceCode == nil {
		return invalid("action and sourceCode are required")
	}
	w := model.Worker{Key: in.Key, CreatedBy: p.Name}
	apply(&w, in)
	if err := s.validate(ctx, w, in); err != nil {
		return err
	}
	secrets, err := merge("secret", nil, in.Secrets)
	if err != nil {
		return err
	}
	props, err := merge("property", nil, in.Properties)
	if err != nil {
		return err
	}
	w.Properties = resolve(props, nil)
	if w.ProgramHash, err = s.compile(ctx, w.SourceCode); err != nil {
		return err
	}
	w.Created = s.d.Now()
	w.Updated = w.Created
	return s.d.Store.Tx(ctx, func(tctx context.Context) error { //nolint:wrapcheck // the callback names its failures, and a refusal's message must stay first
		ws := s.d.Store.Workers()
		if err := ws.Create(tctx, w); err != nil {
			return fmt.Errorf("create worker %q: %w", w.Key, err)
		}
		if err := writeSecrets(tctx, ws, w.Key, nil, secrets); err != nil {
			return err
		}
		s.notify(tctx, ctx, nil, &w)
		return nil
	})
}

// Update changes a stored worker: present fields replace, absent ones keep
// their value, and secrets and properties merge. A new source is compiled
// before the transaction. An unknown key, or one outside the project a
// project administrator acts for, answers an error matching
// kernel.ErrNotFound.
func (s *Service) Update(ctx context.Context, in Save) error {
	project, err := scope(in)
	if err != nil {
		if _, _, aerr := admit(ctx, in.QueryProject); aerr != nil {
			return aerr
		}
		return err
	}
	p, platform, err := admit(ctx, project)
	if err != nil {
		return err
	}
	if err := validKey(in.Key); err != nil {
		return err
	}
	var hash string
	var compileErr error
	if in.SourceCode != nil {
		hash, compileErr = s.compile(ctx, *in.SourceCode)
	}
	return s.d.Store.Tx(ctx, func(tctx context.Context) error { //nolint:wrapcheck // as Create
		ws := s.d.Store.Workers()
		before, err := ws.Lock(tctx, in.Key)
		if errors.Is(err, kernel.ErrNotFound) || (err == nil && !platform && before.ProjectKey != project) {
			return notFound(in.Key)
		}
		if err != nil {
			return fmt.Errorf("get worker %q: %w", in.Key, err)
		}
		// Compare against the locked revision. The hash covers decoded source,
		// so a full deploy can repeat the same code in either wire encoding.
		if in.SourceCode != nil && (compileErr != nil || hash != before.ProgramHash) && !CanAuthor(p, platform, before.CreatedBy) {
			return kernel.ErrForbidden
		}
		if compileErr != nil {
			return compileErr
		}
		w := before
		apply(&w, in)
		if hash != "" {
			w.ProgramHash = hash
		}
		if err := s.validate(tctx, w, in); err != nil {
			return err
		}
		if err := s.keepsChainProject(tctx, before, w); err != nil {
			return err
		}
		stored, err := ws.Secrets(tctx, in.Key)
		if err != nil {
			return fmt.Errorf("worker secrets: %w", err)
		}
		storedSecrets := slices.Sorted(maps.Keys(stored))
		secrets, err := merge("secret", storedSecrets, in.Secrets)
		if err != nil {
			return err
		}
		props, err := merge("property", slices.Sorted(maps.Keys(before.Properties)), in.Properties)
		if err != nil {
			return err
		}
		w.Properties = resolve(props, before.Properties)
		w.Updated = s.d.Now()
		if err := ws.Update(tctx, w); err != nil {
			return fmt.Errorf("update worker %q: %w", w.Key, err)
		}
		if err := writeSecrets(tctx, ws, w.Key, storedSecrets, secrets); err != nil {
			return err
		}
		s.notify(tctx, ctx, &before, &w)
		return nil
	})
}

// find reads the worker key names within project: any worker for a
// platform administrator who names no project, and otherwise only one of
// that project, so that a project administrator learns nothing of the
// others.
func find(ctx context.Context, ws port.WorkerStore, key, project string) (model.Worker, error) {
	w, err := ws.Get(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) || (err == nil && project != "" && w.ProjectKey != project) {
		return model.Worker{}, notFound(key)
	}
	if err != nil {
		return model.Worker{}, fmt.Errorf("get worker %q: %w", key, err)
	}
	return w, nil
}

// secretKeys returns the keys of a worker's secrets, sorted.
func secretKeys(ctx context.Context, ws port.WorkerStore, key string) ([]string, error) {
	secrets, err := ws.Secrets(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("worker secrets: %w", err)
	}
	return slices.Sorted(maps.Keys(secrets)), nil
}

// Get returns one worker. project is the projectKey query: a project
// administrator must name their project, and a worker outside the project
// named answers an error matching kernel.ErrNotFound.
func (s *Service) Get(ctx context.Context, key, project string) (Definition, error) {
	if _, _, err := admit(ctx, project); err != nil {
		return Definition{}, err
	}
	var out Definition
	err := s.d.Store.ReadTx(ctx, func(tctx context.Context) error {
		ws := s.d.Store.Workers()
		w, err := find(tctx, ws, key, project)
		if err != nil {
			return err
		}
		out.Worker = w
		out.SecretKeys, err = secretKeys(tctx, ws, key)
		return err
	})
	return out, err //nolint:wrapcheck // as Create
}

// List returns the workers of one scope ordered by key: the platform-level
// workers, which have no project, when project is empty, as the spec and
// the pinned client's list command describe [J], and that project's
// otherwise. action, when set, keeps the workers bound to it, an alias and
// its canonical name being the same action.
func (s *Service) List(ctx context.Context, action, project string) ([]Definition, error) {
	if _, _, err := admit(ctx, project); err != nil {
		return nil, err
	}
	want, known := catalogue.Canonical(action)
	if action != "" && !known {
		return []Definition{}, nil
	}
	out := []Definition{}
	err := s.d.Store.ReadTx(ctx, func(tctx context.Context) error {
		ws := s.d.Store.Workers()
		workers, err := ws.List(tctx, port.WorkerFilter{ProjectKey: project})
		if err != nil {
			return fmt.Errorf("list workers: %w", err)
		}
		for _, w := range workers {
			if w.ProjectKey != project {
				continue
			}
			if got, _ := catalogue.Canonical(string(w.Action)); action != "" && got != want {
				continue
			}
			keys, err := secretKeys(tctx, ws, w.Key)
			if err != nil {
				return err
			}
			out = append(out, Definition{Worker: w, SecretKeys: keys})
		}
		return nil
	})
	return out, err //nolint:wrapcheck // as Create
}

// Delete removes a worker with its state, secrets, properties and
// executions. project is the projectKey query, as for Get. A worker that
// belongs to a Chain is refused with ErrInChain, 409 (deleteworker.md); it
// is read under its row lock, so a concurrent Add Worker to Chain waits for
// the delete, or the delete for it.
func (s *Service) Delete(ctx context.Context, key, project string) error {
	if _, _, err := admit(ctx, project); err != nil {
		return err
	}
	return s.d.Store.Tx(ctx, func(tctx context.Context) error { //nolint:wrapcheck // as Create
		ws := s.d.Store.Workers()
		before, err := find(tctx, ws, key, project)
		if err != nil {
			return err
		}
		locked, err := ws.Lock(tctx, key)
		if err != nil {
			return fmt.Errorf("lock worker %q: %w", key, err)
		}
		if locked.ChainKey != "" {
			return ErrInChain
		}
		if err := ws.Delete(tctx, key); err != nil {
			return fmt.Errorf("delete worker %q: %w", key, err)
		}
		if s.d.Forget != nil {
			s.d.Store.AfterCommit(tctx, func() { s.d.Forget(key) })
		}
		s.notify(tctx, ctx, &before, nil)
		return nil
	})
}

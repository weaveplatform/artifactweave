package archive

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

var smartPolicyKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{3,}$`)

// Authority checks policy administration with the caller's current project
// roles and credential restrictions.
type Authority interface {
	Any() bool
	Allows(projectKey string) bool
}

// Policies owns policy administration for the two archive families. Authorize
// takes the project administration guard inside Store's transaction. Run
// admission must take that guard before reading policy eligibility and writing
// an active execution, so it serializes with policy mutations.
type Policies struct {
	Store              port.Store
	Schedules          schedule.Store
	Authorize          func(context.Context) (Authority, error)
	ProjectExists      func(context.Context, string) error
	ProjectIncarnation func(context.Context, string) (string, error)
	Zone               string
	Now                func() time.Time
}

// PolicyStatus pairs the configuration with its latest execution and next
// eligible Quartz occurrence when the caller requests run state.
type PolicyStatus struct {
	model.ArchivePolicy
	LastRun *model.ArchiveExecution
	NextRun time.Time
}

// ListOptions scopes the full smart listing or filters its compact view.
type ListOptions struct {
	ProjectKey string
	View       bool
	Key        string
	ItemTypes  []string
}

func (s Policies) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC().Truncate(time.Microsecond)
	}
	return time.Now().UTC().Truncate(time.Microsecond)
}

func (s Policies) transact(ctx context.Context, family model.ArchiveFamily, fn func(context.Context, Authority) error) error {
	if s.Store == nil || s.Authorize == nil {
		return fmt.Errorf("archive policy administration unavailable: %w", kernel.ErrStore)
	}
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		authority, err := s.Authorize(ctx)
		if err != nil {
			return fmt.Errorf("resolve archive policy authority: %w", err)
		}
		if authority == nil || !authority.Any() ||
			(family == model.ArchiveRetentionV1 && !authority.Allows("")) {
			return kernel.ErrForbidden
		}
		return fn(ctx, authority)
	})
	if err != nil {
		return fmt.Errorf("archive policy administration: %w", err)
	}
	return nil
}

func (s Policies) lookup(ctx context.Context, authority Authority, family model.ArchiveFamily, key string) (model.ArchivePolicy, error) {
	p, err := s.Store.Archive().Policy(ctx, family, key)
	if err != nil {
		return model.ArchivePolicy{}, fmt.Errorf("read archive policy: %w", err)
	}
	if family == model.ArchiveSmartV2 && !authority.Allows(p.ProjectKey) {
		return model.ArchivePolicy{}, kernel.ErrForbidden
	}
	return p, nil
}

// Get returns a policy from its own family and, for legacy responses, its run state.
func (s Policies) Get(ctx context.Context, family model.ArchiveFamily, key string) (PolicyStatus, error) {
	var out PolicyStatus
	err := s.transact(ctx, family, func(ctx context.Context, authority Authority) error {
		p, err := s.lookup(ctx, authority, family, key)
		if err != nil {
			return err
		}
		out, err = s.status(ctx, p, family == model.ArchiveRetentionV1, s.now())
		return err
	})
	return out, err
}

// List exposes only the requested family and authorized scopes. The compact
// smart view omits the explicit project selector and filters by each owner.
func (s Policies) List(ctx context.Context, family model.ArchiveFamily, q ListOptions) ([]PolicyStatus, error) {
	out := []PolicyStatus{}
	err := s.transact(ctx, family, func(ctx context.Context, authority Authority) error {
		if family == model.ArchiveSmartV2 && !q.View && !authority.Allows(q.ProjectKey) {
			return kernel.ErrForbidden
		}
		if q.View && len(q.ItemTypes) > 0 && !slices.Contains(q.ItemTypes, "package") {
			return nil
		}
		all, err := s.Store.Archive().Policies(ctx, family)
		if err != nil {
			return fmt.Errorf("list archive policies: %w", err)
		}
		now := s.now()
		for _, p := range all {
			if !listIncludes(p, q, authority) {
				continue
			}
			status, err := s.status(ctx, p, q.View || family == model.ArchiveRetentionV1, now)
			if err != nil {
				return err
			}
			out = append(out, status)
		}
		return nil
	})
	return out, err
}

func listIncludes(p model.ArchivePolicy, q ListOptions, authority Authority) bool {
	if p.Family == model.ArchiveRetentionV1 {
		return true
	}
	if q.View {
		return authority.Allows(p.ProjectKey) && strings.Contains(p.Key, q.Key)
	}
	return p.ProjectKey == q.ProjectKey
}

// Create validates the schedule and creates a policy without requiring cold
// storage. Smart policies start disabled.
func (s Policies) Create(ctx context.Context, key string, p model.ArchivePolicy) (PolicyStatus, error) {
	var out PolicyStatus
	err := s.transact(ctx, p.Family, func(ctx context.Context, authority Authority) error {
		if !authority.Allows(p.ProjectKey) {
			return kernel.ErrForbidden
		}
		if p.Family == model.ArchiveSmartV2 && p.Enabled {
			return fmt.Errorf("a smart archive policy must be created disabled: %w", kernel.ErrInvalid)
		}
		if err := s.validate(key, &p); err != nil {
			return err
		}
		if p.ProjectKey != "" && s.ProjectExists != nil {
			if err := s.ProjectExists(ctx, p.ProjectKey); err != nil {
				if errors.Is(err, kernel.ErrNotFound) {
					return fmt.Errorf("unknown archive policy project: %w", kernel.ErrInvalid)
				}
				return fmt.Errorf("check archive policy project: %w", err)
			}
		}
		p.Generation = rand.Text()
		p.Created = s.now()
		p.Updated = p.Created
		if err := s.Store.Archive().CreatePolicy(ctx, p); err != nil {
			return fmt.Errorf("create archive policy: %w", err)
		}
		if err := s.publishSchedule(ctx, p, authority, false); err != nil {
			return err
		}
		out.ArchivePolicy = p
		if p.Family == model.ArchiveRetentionV1 {
			next, err := s.projectNextRun(ctx, p, p.Created)
			out.NextRun = next
			return err
		}
		return nil
	})
	return out, err
}

// Update replaces the configuration. The policy stays in its original scope
// and smart enablement remains under its dedicated operation.
func (s Policies) Update(ctx context.Context, key string, p model.ArchivePolicy) (PolicyStatus, error) {
	var out PolicyStatus
	err := s.transact(ctx, p.Family, func(ctx context.Context, authority Authority) error {
		old, err := s.lookup(ctx, authority, p.Family, key)
		if err != nil {
			return err
		}
		if p.Family == model.ArchiveSmartV2 {
			if p.ProjectKey != old.ProjectKey {
				return fmt.Errorf("archive policy project is immutable: %w", kernel.ErrInvalid)
			}
			if err := s.requireIdle(ctx, old); err != nil {
				return err
			}
			p.Enabled = old.Enabled
		}
		if err := s.validate(key, &p); err != nil {
			return err
		}
		p.ProjectKey, p.Created, p.Updated = old.ProjectKey, old.Created, s.now()
		p.Generation = old.Generation
		if err := s.Store.Archive().UpdatePolicy(ctx, p); err != nil {
			return fmt.Errorf("update archive policy: %w", err)
		}
		if err := s.publishSchedule(ctx, p, authority, false); err != nil {
			return err
		}
		out, err = s.status(ctx, p, p.Family == model.ArchiveRetentionV1, p.Updated)
		return err
	})
	return out, err
}

// Enable changes smart policy eligibility. An already admitted run keeps its state.
func (s Policies) Enable(ctx context.Context, key string, enabled bool) error {
	return s.transact(ctx, model.ArchiveSmartV2, func(ctx context.Context, authority Authority) error {
		p, err := s.lookup(ctx, authority, model.ArchiveSmartV2, key)
		if err != nil {
			return err
		}
		return s.setEnabled(ctx, p, authority, enabled)
	})
}

func (s Policies) setEnabled(ctx context.Context, p model.ArchivePolicy, authority Authority, enabled bool) error {
	if p.Enabled == enabled {
		return s.publishSchedule(ctx, p, authority, true)
	}
	p.Enabled, p.Updated = enabled, s.now()
	if err := s.Store.Archive().UpdatePolicy(ctx, p); err != nil {
		return fmt.Errorf("change archive policy enablement: %w", err)
	}
	return s.publishSchedule(ctx, p, authority, false)
}

// DisableGlobal removes future eligibility from global smart policies in one
// guarded transaction. Admitted executions retain their frozen policy.
func (s Policies) DisableGlobal(ctx context.Context) error {
	return s.transact(ctx, model.ArchiveSmartV2, func(ctx context.Context, authority Authority) error {
		if !authority.Allows("") {
			return kernel.ErrForbidden
		}
		policies, err := s.Store.Archive().Policies(ctx, model.ArchiveSmartV2)
		if err != nil {
			return fmt.Errorf("list smart archive policies for disablement: %w", err)
		}
		for _, p := range policies {
			if p.ProjectKey != "" || !p.Enabled {
				continue
			}
			if err := s.setEnabled(ctx, p, authority, false); err != nil {
				return err
			}
		}
		return nil
	})
}

// Delete removes configuration and keeps execution history and archive records.
func (s Policies) Delete(ctx context.Context, family model.ArchiveFamily, key string) error {
	return s.transact(ctx, family, func(ctx context.Context, authority Authority) error {
		p, err := s.lookup(ctx, authority, family, key)
		if err != nil {
			return err
		}
		if family == model.ArchiveSmartV2 {
			if err := s.requireIdle(ctx, p); err != nil {
				return err
			}
		}
		if err := s.removeSchedule(ctx, p); err != nil {
			return err
		}
		if err := s.Store.Archive().DeletePolicy(ctx, family, key); err != nil {
			return fmt.Errorf("delete archive policy: %w", err)
		}
		return nil
	})
}

func (s Policies) validate(key string, p *model.ArchivePolicy) error {
	if p.Family == model.ArchiveSmartV2 {
		criteria, err := normalizeSmartCriteria(p.Criteria)
		if err != nil {
			return err
		}
		p.Criteria = criteria
	}
	switch {
	case key == "" || p.Key != key || strings.ContainsRune(key, 0):
		return fmt.Errorf("policy key must match the path: %w", kernel.ErrInvalid)
	case p.Family == model.ArchiveSmartV2 && !smartPolicyKey.MatchString(key):
		return fmt.Errorf("invalid smart archive policy key: %w", kernel.ErrInvalid)
	case p.DurationMinutes < 0 || (p.Family == model.ArchiveSmartV2 && p.DurationMinutes > 300):
		return fmt.Errorf("invalid archive policy duration: %w", kernel.ErrInvalid)
	case p.ExpirationMonths < 0:
		return fmt.Errorf("invalid archive expiration: %w", kernel.ErrInvalid)
	case p.Family == model.ArchiveRetentionV1 && p.CronExp == "":
		return fmt.Errorf("cronExp is required: %w", kernel.ErrInvalid)
	case p.CronExp != "":
		if _, err := schedule.Parse(p.CronExp, s.Zone); err != nil {
			return fmt.Errorf("invalid archive policy schedule: %w", err)
		}
	}
	return nil
}

func (s Policies) nextRun(p model.ArchivePolicy, now time.Time) time.Time {
	if !p.Enabled || p.CronExp == "" {
		return time.Time{}
	}
	cron, err := schedule.Parse(p.CronExp, s.Zone)
	if err != nil {
		return time.Time{}
	}
	next, err := cron.Next(now)
	if err != nil {
		return time.Time{}
	}
	return next
}

func (s Policies) status(ctx context.Context, p model.ArchivePolicy, includeRun bool, now time.Time) (PolicyStatus, error) {
	out := PolicyStatus{ArchivePolicy: p}
	if !includeRun {
		return out, nil
	}
	last, err := s.executions(ctx, p, false)
	if err != nil {
		return PolicyStatus{}, err
	}
	if len(last) != 0 {
		out.LastRun = &last[0]
	}
	out.NextRun, err = s.projectNextRun(ctx, p, now)
	return out, err
}

func (s Policies) requireIdle(ctx context.Context, p model.ArchivePolicy) error {
	active, err := s.executions(ctx, p, true)
	if err != nil {
		return err
	}
	if len(active) > 0 {
		return fmt.Errorf("archive policy is running: %w", kernel.ErrInvalid)
	}
	return nil
}

func (s Policies) executions(ctx context.Context, p model.ArchivePolicy, active bool) ([]model.ArchiveExecution, error) {
	runs, _, err := s.Store.Archive().Executions(ctx, port.ExecutionFilter{
		Kind: model.ExecutionArchive, PolicyKey: p.Key, PolicyFamily: p.Family,
		ProjectKey: &p.ProjectKey, PolicyGeneration: &p.Generation, ActiveOnly: active,
	}, kernel.Page{Limit: 1})
	if err != nil {
		return nil, fmt.Errorf("list archive policy executions: %w", err)
	}
	return runs, nil
}

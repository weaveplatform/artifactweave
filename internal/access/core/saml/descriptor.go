package saml

import (
	"context"
	"errors"
	"reflect"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// planned is one descriptor change worked out against the stored state.
type planned struct {
	result  accessapi.SAMLResult
	setting accessapi.SAMLSetting
}

// Plan works out every descriptor change against the stored settings, field
// by field: a change to a stored setting keeps what it omits, and one that
// creates a setting starts from Defaults. groups, when not nil, replaces the
// stored LDAP group setting names a setting may name. Nothing is written.
func (s Service) Plan(
	ctx context.Context,
	changes []accessapi.SAMLChange,
	groups []string,
) ([]accessapi.SAMLResult, error) {
	plans, err := s.plan(ctx, changes, groups)
	if err != nil {
		return nil, err
	}
	out := make([]accessapi.SAMLResult, len(plans))
	for i, p := range plans {
		out[i] = p.result
	}
	return out, nil
}

func (s Service) plan(ctx context.Context, changes []accessapi.SAMLChange, groups []string) ([]planned, error) {
	out := make([]planned, 0, len(changes))
	for _, ch := range changes {
		cur, found, err := s.load(ctx, ch.Name)
		if err != nil {
			return nil, err
		}
		base := Defaults(ch.Name)
		if found {
			base = cur.setting
		}
		p := planned{result: accessapi.SAMLResult{Name: ch.Name}, setting: Merge(base, ch)}
		if err := s.validate(ctx, p.setting, groups); err != nil {
			var refused *accessapi.SAMLInvalid
			if errors.As(err, &refused) {
				refused.Name = ch.Name
			}
			return nil, err
		}
		switch {
		case !found:
			p.result.Outcome = accessapi.SAMLCreated
		case !reflect.DeepEqual(p.setting, cur.setting):
			p.result.Outcome = accessapi.SAMLUpdated
		}
		out = append(out, p)
	}
	return out, nil
}

// Apply plans the changes as Plan does, against the stored LDAP group
// settings, and writes those that change a setting, so applying the same
// descriptor again writes nothing and keeps every revision.
func (s Service) Apply(ctx context.Context, changes []accessapi.SAMLChange) ([]accessapi.SAMLResult, error) {
	plans, err := s.plan(ctx, changes, nil)
	if err != nil {
		return nil, err
	}
	out := make([]accessapi.SAMLResult, len(plans))
	for i, p := range plans {
		out[i] = p.result
		if p.result.Outcome == accessapi.SAMLUnchanged {
			continue
		}
		if err := s.put(ctx, p.setting); err != nil {
			return nil, err
		}
	}
	return out, nil
}

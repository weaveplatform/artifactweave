package model_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
)

var t0 = time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)

func TestUnitToken(t *testing.T) {
	tok := model.Token{ExpiresAt: t0}
	if tok.Expired(t0.Add(-time.Second)) || !tok.Expired(t0) ||
		(model.Token{}).Expired(t0.AddDate(100, 0, 0)) {
		t.Error("Expired")
	}
	cases := []struct {
		in                 time.Duration
		force, refreshable bool
		want               bool
	}{
		{0, false, false, true},
		{time.Hour, false, false, false},
		{time.Hour, true, false, true},
		{time.Hour, false, true, true},
		{6 * time.Hour, false, false, true},
	}
	for _, c := range cases {
		got := model.Revocable(c.in, model.DefaultRevocableThreshold, c.force, c.refreshable)
		if got != c.want {
			t.Errorf("Revocable(%v, %v, %v) = %v", c.in, c.force, c.refreshable, got)
		}
	}
	if model.DefaultTokenExpiry != 31536000*time.Second {
		t.Errorf("DefaultTokenExpiry = %v, want one year", model.DefaultTokenExpiry)
	}
	s, err := model.ParseSubject("jfac@01abc/users/bob")
	if err != nil || s != (model.Subject{ServiceID: "jfac@01abc", Kind: "users", Name: "bob"}) ||
		s.String() != "jfac@01abc/users/bob" {
		t.Errorf("%+v %v", s, err)
	}
	for _, bad := range []string{"bob", "jfac@x", "noat/users/bob", "jfac@x/users", "jfac@x//bob"} {
		if _, err := model.ParseSubject(bad); !errors.Is(err, model.ErrInvalidSubject) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestUnitProject(t *testing.T) {
	for _, ok := range []string{"ab", "my-proj", "a" + strings.Repeat("b", 31)} {
		if err := model.ValidateProjectKey(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"a", "1ab", "Ab", "a_b", "a" + strings.Repeat("b", 32)} {
		if err := model.ValidateProjectKey(bad); !errors.Is(err, model.ErrInvalidProjectKey) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if model.ProjectRepoKey("p", "docker") != "p-docker" ||
		model.ProjectRepoKey("p", "p-docker") != "p-docker" {
		t.Error("ProjectRepoKey")
	}
	if !(model.Role{Type: model.RoleCustom}).Editable() ||
		(model.Role{Type: model.RolePredefined}).Editable() {
		t.Error("Role.Editable")
	}
}

func TestUnitSigningKeyJSON(t *testing.T) {
	for _, v := range []any{
		model.SigningKey{Alias: "k", PrivateKey: "secret", Passphrase: "pass"},
		model.BundleSigningKey{Alias: "k", PrivateKey: "secret", Passphrase: "pass", IsDefault: true},
	} {
		raw, err := json.Marshal(v)
		if err != nil || strings.Contains(string(raw), "secret") ||
			strings.Contains(string(raw), "pass") {
			t.Errorf("signing key secrets leaked: %s %v", raw, err)
		}
	}
}

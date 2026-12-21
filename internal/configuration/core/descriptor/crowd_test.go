package descriptor

import (
	"context"
	"errors"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const crowdPrivate = "crowd-private-fixture"

// stubCrowd is the settings port the descriptor writes through; it records
// what reached it, so a refusal can be shown to have written nothing.
type stubCrowd struct {
	plans, applies []accessapi.CrowdChange
	planErr        error
	applyErr       error
	outcome        accessapi.CrowdOutcome
}

func (s *stubCrowd) Settings(context.Context) (accessapi.CrowdConfig, error) {
	return accessapi.CrowdConfig{}, nil
}

func (s *stubCrowd) Plan(_ context.Context, ch accessapi.CrowdChange) (accessapi.CrowdOutcome, error) {
	s.plans = append(s.plans, ch)
	return s.outcome, s.planErr
}

func (s *stubCrowd) Apply(_ context.Context, ch accessapi.CrowdChange) (accessapi.CrowdOutcome, error) {
	s.applies = append(s.applies, ch)
	return s.outcome, s.applyErr
}

func TestUnitDescriptorCrowdSettings(t *testing.T) {
	p, err := Parse([]byte(`security:
  crowdSettings:
    enableIntegration: true
    serverUrl: https://crowd.example.com/crowd
    applicationName: aw
    password: ${CROWD_PASSWORD}
    sessionValidationInterval: 5
    useDefaultProxy: true
    noAutoUserCreation: true
    allowUserToAccessProfile: true
    customCookieTokenKey: crowd.token_key
    directAuthentication: true
    overrideAllGroupsUponLogin: true
`), env(map[string]string{"CROWD_PASSWORD": crowdPrivate}))
	if err != nil {
		t.Fatal(err)
	}
	c := p.Crowd
	if c == nil || !*c.EnableIntegration || *c.ServerURL != "https://crowd.example.com/crowd" || *c.ApplicationName != "aw" ||
		*c.Password != crowdPrivate || *c.SessionValidationInterval != 5 || !*c.UseDefaultProxy ||
		!*c.AllowUserToAccessProfile || *c.CustomCookieTokenKey != "crowd.token_key" ||
		!*c.DirectAuthentication || !*c.OverrideAllGroupsUponLogin {
		t.Fatalf("parsed %+v", c)
	}
	// noAutoUserCreation is the inverse of auto_user_creation, both ways.
	for yaml, want := range map[string]bool{"noAutoUserCreation: true": false, "noAutoUserCreation: false": true} {
		p, err := Parse([]byte("security:\n  crowdSettings:\n    "+yaml+"\n"), noEnv)
		if err != nil || p.Crowd.AutoUserCreation == nil || *p.Crowd.AutoUserCreation != want {
			t.Fatalf("%s: %+v %v", yaml, p, err)
		}
	}
	// Omitted keys stay nil, so the stored values are kept; password null keeps the password.
	p, err = Parse([]byte("security:\n  crowdSettings:\n    password: null\n    applicationName: x\n"), noEnv)
	if err != nil || p.Crowd.Password != nil || *p.Crowd.ApplicationName != "x" || p.Crowd.AutoUserCreation != nil {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestUnitDescriptorCrowdRefusals(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, message string }{
		"enable":          {"enable: true", "security.crowdSettings.enable is not supported; use enableIntegration"},
		"unknown":         {"nope: 1", "unknown field nope"},
		"snake case":      {"server_url: https://h", "unknown field server_url"},
		"string flag":     {"enableIntegration: yes-please", "security.crowdSettings.enableIntegration must be a boolean"},
		"null flag":       {"useDefaultProxy: null", "cannot be null"},
		"null string":     {"serverUrl: null", "cannot be null"},
		"null interval":   {"sessionValidationInterval: null", "cannot be null"},
		"null inverted":   {"noAutoUserCreation: null", "cannot be null"},
		"number string":   {"applicationName: 12", "must be a string"},
		"string interval": {"sessionValidationInterval: '5'", "sessionValidationInterval must be a whole number"},
		"number password": {"password: 1234", "must be a string"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte("security:\n  crowdSettings:\n    "+tc.yaml+"\n"), noEnv)
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("%v", err)
			}
		})
	}
	for _, doc := range []string{"security:\n  crowdSettings: null\n", "security:\n  crowdSettings: true\n"} {
		if _, err := Parse([]byte(doc), noEnv); !errors.Is(err, ErrInvalid) ||
			!strings.Contains(err.Error(), "security.crowdSettings must be a mapping") {
			t.Fatalf("%q: %v", doc, err)
		}
	}
}

func TestUnitDescriptorCrowdPlanAndApply(t *testing.T) {
	ctx := context.Background()
	db := inmem.New()
	doc := "security:\n  crowdSettings:\n    serverUrl: https://h\n"
	p, err := Parse([]byte(doc), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(ctx, depsOf(t, db), p, now, false); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("a descriptor with Crowd settings and no Crowd binding", err)
	}
	for _, step := range []struct {
		outcome accessapi.CrowdOutcome
		bucket  string
	}{
		{accessapi.CrowdCreated, "created"}, {accessapi.CrowdUpdated, "updated"}, {accessapi.CrowdUnchanged, "unchanged"},
	} {
		stub := &stubCrowd{outcome: step.outcome}
		d := depsOf(t, db)
		d.Crowd = stub
		res, err := Apply(ctx, d, p, now, true)
		lists := map[string][]string{"created": res.Created, "updated": res.Updated, "unchanged": res.Unchanged}
		if err != nil || strings.Join(lists[step.bucket], ",") != "security.crowdSettings" ||
			len(stub.plans) != 1 || len(stub.applies) != 0 {
			t.Fatalf("dry run %s: %+v %v plans=%d applies=%d", step.bucket, res, err, len(stub.plans), len(stub.applies))
		}
	}
	stub := &stubCrowd{outcome: accessapi.CrowdCreated}
	d := depsOf(t, db)
	d.Crowd = stub
	if _, err := Apply(ctx, d, p, now, false); err != nil || len(stub.applies) != 1 {
		t.Fatal("apply", err, len(stub.applies))
	}
}

func TestUnitDescriptorCrowdFailuresWriteNothing(t *testing.T) {
	ctx := context.Background()
	db := inmem.New()
	p, err := Parse([]byte("security:\n  crowdSettings:\n    serverUrl: https://h\n"), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	refusal := &accessapi.CrowdInvalid{Field: "session_validation_interval", Reason: "must not be negative"}
	for name, stub := range map[string]*stubCrowd{
		"plan refusal":  {planErr: refusal},
		"apply refusal": {applyErr: refusal},
	} {
		d := depsOf(t, db)
		d.Crowd = stub
		_, err := Apply(ctx, d, p, now, false)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "security.crowdSettings: sessionValidationInterval must not be negative") {
			t.Fatalf("%s: %v", name, err)
		}
		if name == "plan refusal" && len(stub.applies) != 0 {
			t.Fatal("a refused plan reached Apply")
		}
	}
	boom := errors.New("store down")
	d := depsOf(t, db)
	d.Crowd = &stubCrowd{planErr: boom}
	if _, err := Apply(ctx, d, p, now, false); !errors.Is(err, boom) || errors.Is(err, ErrInvalid) {
		t.Fatal("a store failure while planning", err)
	}
}

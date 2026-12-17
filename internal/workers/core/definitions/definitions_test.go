package definitions_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	wrkinmem "github.com/weaveplatform/artifactweave/internal/workers/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// fakeCompiler compiles any source except one holding "SYNTAX" (a compile
// error with a position) or "import" (the import refusal), and applies the
// source limit as the transpiler does.
type fakeCompiler struct{ sources []string }

func (c *fakeCompiler) Compile(_ context.Context, source string) (model.Program, error) {
	c.sources = append(c.sources, source)
	if err := model.ValidateWorkerSource(source, model.MaxWorkerSource); err != nil {
		return model.Program{}, fmt.Errorf("compile worker: %w", err)
	}
	switch {
	case strings.Contains(source, "SYNTAX"):
		return model.Program{}, model.CompileErrors{{Line: 1, Column: 7, Message: `Expected ";" but found "SYNTAX"`}}
	case strings.Contains(source, "import"):
		return model.Program{}, model.CompileErrors{{Line: 1, Column: 1, Message: "imports are not allowed in worker code"}}
	}
	sum := sha256.Sum256([]byte(source))
	return model.Program{Hash: hex.EncodeToString(sum[:])}, nil
}

var (
	admin   = caller(kernel.Principal{Name: "admin", Admin: true}, &accessapitest.Decider{Admin: true})
	p1Admin = caller(kernel.Principal{Name: "pa"}, &accessapitest.Decider{
		ManagesProjectFunc: func(key string, op accessapi.ProjectOperation) bool {
			return key == "p1" && op == accessapi.ProjectManage
		},
	})
	user      = caller(kernel.Principal{Name: "user"}, &accessapitest.Decider{})
	anonymous = caller(kernel.Principal{Name: "anonymous", Anonymous: true}, &accessapitest.Decider{})
)

func caller(p kernel.Principal, d accessapi.Decider) func(context.Context) context.Context {
	return func(ctx context.Context) context.Context { return accessapi.WithCaller(ctx, p, d) }
}

type fixture struct {
	svc      *definitions.Service
	store    port.Store
	compiler *fakeCompiler
}

var now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func newFixture(t *testing.T) fixture {
	t.Helper()
	st := wrkinmem.New(memtx.New())
	c := &fakeCompiler{}
	svc := definitions.New(definitions.Deps{
		Store: st, Compiler: c,
		Projects: &accessapitest.Projects{Projects: map[string]accessapitest.Project{"p1": {}, "p2": {}}},
		Now:      func() time.Time { return now },
	})
	return fixture{svc: svc, store: st, compiler: c}
}

func ptr[T any](v T) *T { return &v }

const source = "export default async () => ({ status: 1 });"

// valid is an enabled BEFORE_DOWNLOAD worker with a tri-state filter, a
// secret and a property.
func valid(key string) definitions.Save {
	return definitions.Save{
		Key: key, Action: ptr("BEFORE_DOWNLOAD"), Enabled: ptr(true), SourceCode: ptr(source),
		Description: ptr("blocks snapshots"),
		Filter: &definitions.Filter{Artifact: model.WorkerFilter{
			Present: true, RepoKeys: []string{}, AnyLocal: ptr(false), AnyRemote: ptr(true),
			IncludePatterns: []string{"**/*.jar"},
		}},
		Secrets:    []definitions.Entry{{Key: "token", Value: ptr("s3cret")}},
		Properties: []definitions.Entry{{Key: "team", Value: ptr("build")}},
	}
}

func wantInvalid(t *testing.T, err error, fragment string) {
	t.Helper()
	if !errors.Is(err, model.ErrInvalidWorker) || !strings.Contains(err.Error(), fragment) {
		t.Fatalf("err = %v, want an invalid worker naming %q", err, fragment)
	}
}

func wantStatus(t *testing.T, err error, status int) {
	t.Helper()
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != status {
		t.Fatalf("err = %v, want status %d", err, status)
	}
}

// TestUnitCreateAndGetKeepEveryField: a worker reads back exactly as sent:
// the source byte for byte, a switch sent false, a list sent empty, the
// secrets as keys only, and the creator and timestamps set.
func TestUnitCreateAndGetKeepEveryField(t *testing.T) {
	f := newFixture(t)
	ctx := admin(t.Context())
	if err := f.svc.Create(ctx, valid("w")); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.Get(ctx, "w", "")
	if err != nil {
		t.Fatal(err)
	}
	flt := got.Filter
	if got.SourceCode != source || got.Description != "blocks snapshots" || !got.Enabled ||
		got.Action != "BEFORE_DOWNLOAD" || got.CreatedBy != "admin" || !got.Created.Equal(now) ||
		got.ProgramHash == "" || got.Version != nil || got.Schedule != nil {
		t.Fatalf("worker %+v", got.Worker)
	}
	if !flt.Present || flt.RepoKeys == nil || len(flt.RepoKeys) != 0 || flt.AnyLocal == nil || *flt.AnyLocal ||
		flt.AnyFederated != nil || flt.ExcludePatterns != nil {
		t.Fatalf("filter %+v", flt)
	}
	if !slices.Equal(got.SecretKeys, []string{"token"}) || got.Properties["team"] != "build" {
		t.Fatalf("secrets %v, properties %v", got.SecretKeys, got.Properties)
	}
	secrets, err := f.store.Workers().Secrets(t.Context(), "w")
	if err != nil || secrets["token"] != "s3cret" {
		t.Fatalf("stored secrets %v, %v", secrets, err)
	}
	if err := f.svc.Create(ctx, valid("w")); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("duplicate: %v", err)
	}
}

// TestUnitCreateValidation: each rule refuses on its own with a message
// that names the field, and nothing is stored or compiled after a refusal
// that precedes compilation.
func TestUnitCreateValidation(t *testing.T) {
	cases := []struct {
		name     string
		edit     func(*definitions.Save)
		fragment string
	}{
		{"empty key", func(s *definitions.Save) { s.Key = "" }, "key must be 1 to 255"},
		{"long key", func(s *definitions.Save) { s.Key = strings.Repeat("k", 256) }, "key must be 1 to 255"},
		{"slash in key", func(s *definitions.Save) { s.Key = "a/b" }, "without /"},
		{"no action", func(s *definitions.Save) { s.Action = nil }, "action and sourceCode are required"},
		{"unknown action", func(s *definitions.Save) { s.Action = ptr("BEFORE_LUNCH") }, `action "BEFORE_LUNCH"`},
		{"wrong application", func(s *definitions.Save) { s.Application = ptr("access") }, "action.application"},
		{
			"filter on AFTER_BUILD_INFO_SAVE", func(s *definitions.Save) { s.Action = ptr("AFTER_BUILD_INFO_SAVE") },
			"filterCriteria is not allowed for AFTER_BUILD_INFO_SAVE",
		},
		{"schedule on BEFORE_DOWNLOAD", func(s *definitions.Save) {
			s.Filter.Schedule = &model.Schedule{Cron: "* * * * *"}
		}, "filterCriteria.schedule is not allowed"},
		{
			"enabled BEFORE_DOWNLOAD without filter", func(s *definitions.Save) { s.Filter = nil },
			"artifactFilterCriteria is required",
		},
		{"no repository", func(s *definitions.Save) {
			s.Filter.Artifact = model.WorkerFilter{Present: true, RepoKeys: []string{}, AnyLocal: ptr(false)}
		}, "must name a repository key"},
		// 7.x: a BEFORE_REPO_CREATE worker "must be configured with a
		// repository filter" (#2301).
		{"enabled BEFORE_REPO_CREATE without filter", func(s *definitions.Save) {
			s.Action, s.Filter = ptr("BEFORE_REPO_CREATE"), nil
		}, "filterCriteria.artifactFilterCriteria is required for BEFORE_REPO_CREATE"},
		{"enabled BEFORE_REPO_CREATE with an empty filter", func(s *definitions.Save) {
			s.Action, s.Filter = ptr("BEFORE_REPO_CREATE"), &definitions.Filter{}
		}, "filterCriteria.artifactFilterCriteria is required for BEFORE_REPO_CREATE"},
		{"BEFORE_REPO_CREATE naming no repository", func(s *definitions.Save) {
			s.Action = ptr("BEFORE_REPO_CREATE")
			s.Filter.Artifact = model.WorkerFilter{Present: true, AnyRemote: ptr(false)}
		}, "must name a repository key"},
		{
			"empty include pattern", func(s *definitions.Save) { s.Filter.Artifact.IncludePatterns = []string{""} },
			"includePatterns must not hold an empty pattern",
		},
		{
			"empty exclude pattern", func(s *definitions.Save) { s.Filter.Artifact.ExcludePatterns = []string{"a", ""} },
			"excludePatterns must not hold an empty pattern",
		},
		{
			"artifact filter on SCHEDULED_EVENT", func(s *definitions.Save) { s.Action = ptr("SCHEDULED_EVENT") },
			"artifactFilterCriteria is not allowed for SCHEDULED_EVENT",
		},
		{"SCHEDULED_EVENT without schedule", func(s *definitions.Save) {
			s.Action, s.Filter = ptr("SCHEDULED_EVENT"), nil
		}, "filterCriteria.schedule is required"},
		{"six-field cron", func(s *definitions.Save) {
			s.Action = ptr("SCHEDULED_EVENT")
			s.Filter = &definitions.Filter{Schedule: &model.Schedule{Cron: "0 * * * * *"}}
		}, "filterCriteria.schedule.cron: invalid cron expression"},
		{"unknown timezone", func(s *definitions.Save) {
			s.Action = ptr("SCHEDULED_EVENT")
			s.Filter = &definitions.Filter{Schedule: &model.Schedule{Cron: "0 * * * *", Timezone: "Mars/Base"}}
		}, "filterCriteria.schedule.timezone"},
		{"long version number", func(s *definitions.Save) {
			s.Version = &model.WorkerVersion{Number: strings.Repeat("1", 65)}
		}, "version.versionNumber must be at most 64"},
		{"long commit", func(s *definitions.Save) {
			s.Version = &model.WorkerVersion{CommitSha: strings.Repeat("a", 129)}
		}, "version.commitSha must be at most 128"},
		{"long version description", func(s *definitions.Save) {
			s.Version = &model.WorkerVersion{Description: strings.Repeat("d", 257)}
		}, "version.description must be at most 256"},
		{"access action in a project", func(s *definitions.Save) {
			s.Action, s.Filter, s.ProjectKey = ptr("BEFORE_CREATE_TOKEN"), nil, ptr("p1")
		}, "does not support project workers"},
		{"unknown project", func(s *definitions.Save) { s.ProjectKey = ptr("nope") }, `project "nope" does not exist`},
		{"query and body disagree", func(s *definitions.Save) {
			s.ProjectKey, s.QueryProject = ptr("p1"), "p2"
		}, "does not match"},
		{"secret without value", func(s *definitions.Save) {
			s.Secrets = []definitions.Entry{{Key: "token"}}
		}, `secret "token" needs a value`},
		{"secret without key", func(s *definitions.Save) {
			s.Secrets = []definitions.Entry{{Value: ptr("v")}}
		}, "a secret needs a key"},
		{"removing a missing secret", func(s *definitions.Save) {
			s.Secrets = []definitions.Entry{{Key: "nope", Remove: true}}
		}, `secret "nope" marked for removal does not exist`},
		{"property without value", func(s *definitions.Save) {
			s.Properties = []definitions.Entry{{Key: "team"}}
		}, `property "team" needs a value`},
		{"bad base64", func(s *definitions.Save) { s.SourceCode = ptr("base64:%%%") }, "not valid base64"},
		{
			"import", func(s *definitions.Save) { s.SourceCode = ptr("import x from 'y';") },
			"imports are not allowed in worker code",
		},
		{"syntax error", func(s *definitions.Save) { s.SourceCode = ptr("const SYNTAX") }, `1:7: Expected ";"`},
		{
			"oversize", func(s *definitions.Save) { s.SourceCode = ptr(strings.Repeat("x", model.MaxWorkerSource+1)) },
			"source must be 1 to 100000 characters",
		},
		{"empty source", func(s *definitions.Save) { s.SourceCode = ptr("") }, "source must be 1 to 100000"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			in := valid("w")
			c.edit(&in)
			wantInvalid(t, f.svc.Create(admin(t.Context()), in), c.fragment)
			if _, err := f.store.Workers().Get(t.Context(), in.Key); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("a refused worker was stored: %v", err)
			}
		})
	}
}

// TestUnitCreateAccepts: the rules that let a worker through.
func TestUnitCreateAccepts(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(*definitions.Save)
		check func(*testing.T, definitions.Definition)
	}{
		{"disabled without filter", func(s *definitions.Save) { s.Enabled, s.Filter = ptr(false), nil }, nil},
		{"disabled BEFORE_REPO_CREATE without filter", func(s *definitions.Save) {
			s.Action, s.Enabled, s.Filter = ptr("BEFORE_REPO_CREATE"), ptr(false), nil
		}, nil},
		{"BEFORE_REPO_CREATE by class", func(s *definitions.Save) {
			s.Action = ptr("BEFORE_REPO_CREATE")
			s.Filter.Artifact = model.WorkerFilter{Present: true, AnyLocal: ptr(true)}
		}, nil},
		// 7.x documents the filter as mandatory for BEFORE_REPO_CREATE alone
		// among the repository actions [I].
		{"enabled BEFORE_REPO_UPDATE without filter", func(s *definitions.Save) {
			s.Action, s.Filter = ptr("BEFORE_REPO_UPDATE"), nil
		}, nil},
		{"enabled BEFORE_REPO_DELETE without filter", func(s *definitions.Save) {
			s.Action, s.Filter = ptr("BEFORE_REPO_DELETE"), nil
		}, nil},
		{"enabled AFTER_REPO_CREATE without filter", func(s *definitions.Save) {
			s.Action, s.Filter = ptr("AFTER_REPO_CREATE"), nil
		}, nil},
		{"any switch alone", func(s *definitions.Save) {
			s.Filter.Artifact = model.WorkerFilter{Present: true, AnyFederated: ptr(true)}
		}, nil},
		{"empty filterCriteria on AFTER_BUILD_INFO_SAVE", func(s *definitions.Save) {
			s.Action, s.Filter = ptr("AFTER_BUILD_INFO_SAVE"), &definitions.Filter{}
		}, nil},
		{"schedule defaults to UTC", func(s *definitions.Save) {
			s.Action = ptr("SCHEDULED_EVENT")
			s.Filter = &definitions.Filter{Schedule: &model.Schedule{Cron: "*/5 * * * *"}}
		}, func(t *testing.T, d definitions.Definition) {
			if d.Schedule == nil || d.Schedule.Timezone != "UTC" || d.Schedule.Cron != "*/5 * * * *" {
				t.Fatalf("schedule %+v", d.Schedule)
			}
		}},
		{
			"alias stored as sent", func(s *definitions.Save) { s.Action = ptr("AFTER_SAVE") },
			func(t *testing.T, d definitions.Definition) {
				if d.Action != "AFTER_SAVE" {
					t.Fatalf("action %q", d.Action)
				}
			},
		},
		{"v2 application and version", func(s *definitions.Save) {
			s.Application = ptr("artifactory")
			s.Version = &model.WorkerVersion{Number: "1.0.0", CommitSha: "abc", Description: "first"}
		}, func(t *testing.T, d definitions.Definition) {
			if d.Version == nil || d.Version.Number != "1.0.0" || d.Version.CommitSha != "abc" {
				t.Fatalf("version %+v", d.Version)
			}
		}},
		{
			"empty version is none", func(s *definitions.Save) { s.Version = &model.WorkerVersion{} },
			func(t *testing.T, d definitions.Definition) {
				if d.Version != nil {
					t.Fatalf("version %+v", d.Version)
				}
			},
		},
		{"base64 source", func(s *definitions.Save) {
			s.SourceCode = ptr("base64:" + base64.StdEncoding.EncodeToString([]byte(source)))
		}, func(t *testing.T, d definitions.Definition) {
			if !strings.HasPrefix(d.SourceCode, "base64:") {
				t.Fatalf("source %q", d.SourceCode)
			}
			sum := sha256.Sum256([]byte(source))
			if d.ProgramHash != hex.EncodeToString(sum[:]) {
				t.Fatal("the program is not the decoded source's")
			}
		}},
		{
			"project worker", func(s *definitions.Save) { s.ProjectKey, s.QueryProject = ptr("p1"), "p1" },
			func(t *testing.T, d definitions.Definition) {
				if d.ProjectKey != "p1" {
					t.Fatalf("project %q", d.ProjectKey)
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			in := valid("w")
			c.edit(&in)
			ctx := admin(t.Context())
			if err := f.svc.Create(ctx, in); err != nil {
				t.Fatal(err)
			}
			d, err := f.svc.Get(ctx, "w", deref(in.ProjectKey))
			if err != nil {
				t.Fatal(err)
			}
			if c.check != nil {
				c.check(t, d)
			}
		})
	}
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// TestUnitUpdateMerges: absent fields keep their value, present ones
// replace it, and secrets and properties merge in the order sent, as `jf
// worker deploy` sends them: an existing secret as a removal followed by
// its value, and a dropped one as a removal.
func TestUnitUpdateMerges(t *testing.T) {
	f := newFixture(t)
	ctx := admin(t.Context())
	in := valid("w")
	in.Secrets = append(in.Secrets, definitions.Entry{Key: "slack", Value: ptr("xoxb")},
		definitions.Entry{Key: "keep", Value: ptr("kept")})
	if err := f.svc.Create(ctx, in); err != nil {
		t.Fatal(err)
	}
	compiled := len(f.compiler.sources)
	err := f.svc.Update(ctx, definitions.Save{
		Key: "w", Enabled: ptr(false),
		Secrets: []definitions.Entry{
			{Key: "token", Remove: true},
			{Key: "token", Value: ptr("rotated")},
			{Key: "slack", Remove: true},
			{Key: "keep"},
		},
		Properties: []definitions.Entry{{Key: "team", Remove: true}, {Key: "env", Value: ptr("prod")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.compiler.sources) != compiled {
		t.Fatal("an update without a source compiled")
	}
	got, err := f.svc.Get(ctx, "w", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || got.Description != "blocks snapshots" || got.SourceCode != source || !got.Filter.Present {
		t.Fatalf("absent fields changed: %+v", got.Worker)
	}
	if !slices.Equal(got.SecretKeys, []string{"keep", "token"}) || len(got.Properties) != 1 ||
		got.Properties["env"] != "prod" {
		t.Fatalf("secrets %v, properties %v", got.SecretKeys, got.Properties)
	}
	secrets, err := f.store.Workers().Secrets(t.Context(), "w")
	if err != nil || secrets["token"] != "rotated" || secrets["keep"] != "kept" {
		t.Fatalf("stored secrets %v, %v", secrets, err)
	}

	// A new source compiles, and one that does not leaves the worker as it
	// was.
	wantInvalid(t, f.svc.Update(ctx, definitions.Save{Key: "w", SourceCode: ptr("SYNTAX")}), "Expected")
	if err := f.svc.Update(ctx, definitions.Save{Key: "w", SourceCode: ptr("export default 1")}); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.svc.Get(ctx, "w", ""); got.SourceCode != "export default 1" || !got.Updated.Equal(now) {
		t.Fatalf("source %q", got.SourceCode)
	}
	// The merged result is validated: enabling it without the filter the
	// action needs is refused.
	wantInvalid(t, f.svc.Update(ctx, definitions.Save{
		Key: "w", Enabled: ptr(true), Filter: &definitions.Filter{},
	}), "artifactFilterCriteria is required")
	wantInvalid(t, f.svc.Update(ctx, definitions.Save{
		Key: "w", Secrets: []definitions.Entry{{Key: "gone", Remove: true}},
	}), `secret "gone" marked for removal does not exist`)
	wantInvalid(t, f.svc.Update(ctx, definitions.Save{
		Key: "w", Properties: []definitions.Entry{{Key: "nope", Remove: true}},
	}), `property "nope" marked for removal does not exist`)
	wantInvalid(t, f.svc.Update(ctx, definitions.Save{Key: ""}), "key must be")
	if err := f.svc.Update(ctx, definitions.Save{Key: "nope"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("unknown key: %v", err)
	}
}

// TestUnitListAndDelete: the list is one scope's workers ordered by key,
// filtered by action through its alias; a delete takes the secrets,
// properties and state with the worker.
func TestUnitListAndDelete(t *testing.T) {
	f := newFixture(t)
	ctx := admin(t.Context())
	for _, s := range []definitions.Save{
		valid("b"),
		func() definitions.Save { s := valid("a"); s.Action = ptr("AFTER_SAVE"); return s }(),
		func() definitions.Save { s := valid("c"); s.Action = ptr("AFTER_CREATE"); return s }(),
		func() definitions.Save { s := valid("p"); s.ProjectKey = ptr("p1"); return s }(),
	} {
		if err := f.svc.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	keys := func(action, project string) []string {
		t.Helper()
		list, err := f.svc.List(ctx, action, project)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, d := range list {
			if len(d.SecretKeys) != 1 {
				t.Fatalf("%s secrets %v", d.Key, d.SecretKeys)
			}
			out = append(out, d.Key)
		}
		return out
	}
	for _, c := range []struct {
		action, project string
		want            []string
	}{
		{"", "", []string{"a", "b", "c"}},
		{"AFTER_CREATE", "", []string{"a", "c"}},
		{"AFTER_SAVE", "", []string{"a", "c"}},
		{"BEFORE_DOWNLOAD", "p1", []string{"p"}},
		{"", "p2", []string{}},
		{"NOT_AN_ACTION", "", []string{}},
	} {
		if got := keys(c.action, c.project); !slices.Equal(got, c.want) {
			t.Errorf("List(%q, %q) = %v, want %v", c.action, c.project, got, c.want)
		}
	}

	ws := f.store.Workers()
	if err := ws.SetState(t.Context(), "b", "count", "1"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(ctx, "b", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Get(ctx, "b", ""); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Get after delete: %v", err)
	}
	for name, err := range map[string]error{
		"state":      errOf(ws.State(t.Context(), "b")),
		"secrets":    errOf(ws.Secrets(t.Context(), "b")),
		"properties": errOf(ws.Properties(t.Context(), "b")),
	} {
		if !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s after delete: %v", name, err)
		}
	}
	if err := f.svc.Delete(ctx, "b", ""); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	// The project named scopes a platform administrator's reads too.
	if _, err := f.svc.Get(ctx, "p", "p2"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Get in another project: %v", err)
	}
	if err := f.svc.Delete(ctx, "p", "p2"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Delete in another project: %v", err)
	}
}

func errOf[T any](_ T, err error) error { return err }

// TestUnitWorkerCodeUpdateAuthority lets the creator and any platform
// administrator change a worker's code, as 7.x's Update Worker asks only
// for Platform Admin (#2505), while another project administrator may
// repeat the saved code with metadata but not change it, and no token that
// caps execution scope may change it.
func TestUnitWorkerCodeUpdateAuthority(t *testing.T) {
	f := newFixture(t)
	owner, operator := p1Admin(t.Context()), admin(t.Context())
	peer := caller(kernel.Principal{Name: "pb"}, &accessapitest.Decider{
		ManagesProjectFunc: func(key string, op accessapi.ProjectOperation) bool {
			return key == "p1" && op == accessapi.ProjectManage
		},
	})(t.Context())
	in := valid("revision")
	in.ProjectKey = ptr("p1")
	if err := f.svc.Create(owner, in); err != nil {
		t.Fatal(err)
	}
	in.SourceCode = ptr("export default async () => 2")
	if err := f.svc.Update(owner, in); err != nil {
		t.Fatalf("creator update: %v", err)
	}
	in.SourceCode = ptr("export default async () => 4")
	if err := f.svc.Update(operator, in); err != nil {
		t.Fatalf("platform administrator update: %v", err)
	}
	approved := *in.SourceCode
	metadata := definitions.Save{
		Key: in.Key, ProjectKey: in.ProjectKey, Description: ptr("maintained"),
		SourceCode: ptr("base64:" + base64.StdEncoding.EncodeToString([]byte(approved))),
	}
	if err := f.svc.Update(peer, metadata); err != nil {
		t.Fatalf("another project administrator repeating the approved source: %v", err)
	}

	in.Description, in.SourceCode = ptr("uncommitted"), ptr("export default async () => 3")
	wantStatus(t, f.svc.Update(peer, in), http.StatusForbidden)
	narrow := kernel.Principal{
		Name: "pa", TokenID: "project-role",
		Scope: kernel.Scope{Entries: []kernel.ScopeEntry{{Kind: kernel.ScopeRoles, Project: "p1", Names: []string{"Project Admin"}}}},
	}
	d, _ := accessapi.DeciderFrom(owner)
	wantStatus(t, f.svc.Update(accessapi.WithCaller(t.Context(), narrow, d), in), http.StatusForbidden)
	narrow.Scope.Entries = []kernel.ScopeEntry{{Kind: kernel.ScopeUser}, {Kind: kernel.ScopeArtifact, Target: "sample", Actions: kernel.ScopeRead}}
	wantStatus(t, f.svc.Update(accessapi.WithCaller(t.Context(), narrow, d), in), http.StatusForbidden)
	capped := kernel.Principal{
		Name: "admin", Admin: true, TokenID: "capped",
		Scope: kernel.Scope{Entries: []kernel.ScopeEntry{{Kind: kernel.ScopeAdmin}, {Kind: kernel.ScopeRepo, Target: "libs", Actions: kernel.ScopeRead}}},
	}
	ad, _ := accessapi.DeciderFrom(operator)
	wantStatus(t, f.svc.Update(accessapi.WithCaller(t.Context(), capped, ad), in), http.StatusForbidden)
	got, err := f.svc.Get(owner, in.Key, "p1")
	if err != nil || got.CreatedBy != "pa" || got.SourceCode != *metadata.SourceCode || got.Description != "maintained" {
		t.Fatalf("saved revision after refusals: %+v, %v", got.Worker, err)
	}
}

// TestUnitProjectAdministrators: a project administrator manages their
// project's workers when they name the project, and is refused, with
// nothing changed, without it, with another project, or for a worker
// outside it. Anyone else is refused before anything is read.
func TestUnitProjectAdministrators(t *testing.T) {
	f := newFixture(t)
	pa := p1Admin(t.Context())
	project := valid("pw")
	project.ProjectKey = ptr("p1")
	if err := f.svc.Create(pa, project); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Create(admin(t.Context()), valid("global")); err != nil {
		t.Fatal(err)
	}
	if d, err := f.svc.Get(pa, "pw", "p1"); err != nil || d.CreatedBy != "pa" {
		t.Fatalf("Get: %+v, %v", d, err)
	}
	if list, err := f.svc.List(pa, "", "p1"); err != nil || len(list) != 1 {
		t.Fatalf("List: %v, %v", list, err)
	}
	if err := f.svc.Update(pa, definitions.Save{Key: "pw", ProjectKey: ptr("p1"), Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}

	other := valid("other")
	other.ProjectKey = ptr("p2")
	wantStatus(t, f.svc.Create(pa, other), http.StatusForbidden)
	wantStatus(t, f.svc.Create(pa, valid("noproject")), http.StatusForbidden)
	// Naming p1 in the query alone would save a global worker under p1's
	// rights.
	escape := valid("escape")
	escape.QueryProject = "p1"
	wantInvalid(t, f.svc.Create(pa, escape), "does not match")
	access := valid("token")
	access.Action, access.Filter, access.ProjectKey = ptr("BEFORE_CREATE_TOKEN"), nil, ptr("p1")
	wantInvalid(t, f.svc.Create(pa, access), "does not support project workers")
	_, err := f.svc.Get(pa, "pw", "")
	wantStatus(t, err, http.StatusForbidden)
	_, err = f.svc.Get(pa, "pw", "p2")
	wantStatus(t, err, http.StatusForbidden)
	_, err = f.svc.List(pa, "", "")
	wantStatus(t, err, http.StatusForbidden)
	wantStatus(t, f.svc.Delete(pa, "pw", ""), http.StatusForbidden)
	wantStatus(t, f.svc.Update(pa, definitions.Save{Key: "pw", Enabled: ptr(true)}), http.StatusForbidden)
	// A worker of another scope is not found from inside p1.
	if _, err := f.svc.Get(pa, "global", "p1"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Get of a global worker: %v", err)
	}
	if err := f.svc.Update(pa, definitions.Save{Key: "global", ProjectKey: ptr("p1")}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Update of a global worker: %v", err)
	}
	if err := f.svc.Delete(pa, "global", "p1"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Delete of a global worker: %v", err)
	}
	for _, key := range []string{"pw", "global"} {
		if _, err := f.store.Workers().Get(t.Context(), key); err != nil {
			t.Fatalf("%s was changed: %v", key, err)
		}
	}
	if err := f.svc.Delete(pa, "pw", "p1"); err != nil {
		t.Fatal(err)
	}

	for name, ctx := range map[string]context.Context{"user": user(t.Context()), "anonymous": anonymous(t.Context())} {
		want := http.StatusForbidden
		if name == "anonymous" {
			want = http.StatusUnauthorized
		}
		_, err := f.svc.Get(ctx, "global", "")
		wantStatus(t, err, want)
		_, err = f.svc.List(ctx, "", "p1")
		wantStatus(t, err, want)
		wantStatus(t, f.svc.Create(ctx, valid("x")), want)
		wantStatus(t, f.svc.Update(ctx, definitions.Save{Key: "global"}), want)
		wantStatus(t, f.svc.Delete(ctx, "global", ""), want)
		// A disagreement between query and body is not disclosed to
		// anonymous before it authenticates.
		mismatch := valid("x")
		mismatch.ProjectKey, mismatch.QueryProject = ptr("p1"), "p2"
		if name == "anonymous" {
			wantStatus(t, f.svc.Create(ctx, mismatch), want)
			wantStatus(t, f.svc.Update(ctx, mismatch), want)
		}
	}
	wantInvalid(t, f.svc.Update(admin(t.Context()), definitions.Save{
		Key: "global", ProjectKey: ptr("p1"), QueryProject: "p2",
	}), "does not match")
}

// TestUnitObserversAfterCommit: observers see each committed change once,
// with before and after, and never a change that rolled back.
func TestUnitObserversAfterCommit(t *testing.T) {
	f := newFixture(t)
	type seen struct{ before, after string }
	var calls []seen
	name := func(w *model.Worker) string {
		if w == nil {
			return ""
		}
		return w.Key + ":" + w.Description
	}
	f.svc.Observe(func(_ context.Context, before, after *model.Worker) {
		calls = append(calls, seen{name(before), name(after)})
	})
	ctx := admin(t.Context())
	if err := f.svc.Create(ctx, valid("w")); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Update(ctx, definitions.Save{Key: "w", Description: ptr("v2")}); err != nil {
		t.Fatal(err)
	}
	// Refused inside the transaction: no observer.
	wantInvalid(t, f.svc.Update(ctx, definitions.Save{
		Key: "w", Secrets: []definitions.Entry{{Key: "gone", Remove: true}},
	}), "does not exist")
	// Inside an enclosing transaction that rolls back: no observer either.
	errRollback := errors.New("roll back")
	if err := f.store.Tx(ctx, func(ctx context.Context) error {
		if err := f.svc.Update(ctx, definitions.Save{Key: "w", Description: ptr("lost")}); err != nil {
			return err
		}
		if len(calls) != 2 {
			t.Error("an observer ran before the enclosing transaction committed")
		}
		return errRollback
	}); !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
	if err := f.svc.Delete(ctx, "w", ""); err != nil {
		t.Fatal(err)
	}
	want := []seen{{"", "w:blocks snapshots"}, {"w:blocks snapshots", "w:v2"}, {"w:v2", ""}}
	if !slices.Equal(calls, want) {
		t.Fatalf("observed %v, want %v", calls, want)
	}
}

// failingSecrets fails every PutSecret, after the worker row is written.
type failingSecrets struct {
	port.Store
}

type failingSecretStore struct{ port.WorkerStore }

func (s failingSecrets) Workers() port.WorkerStore { return failingSecretStore{s.Store.Workers()} }

func (failingSecretStore) PutSecret(context.Context, string, string, string) error {
	return errors.New("disk full")
}

// TestUnitSaveIsOneTransaction: when a secret cannot be stored, the worker
// row written before it is not kept, and no observer runs.
func TestUnitSaveIsOneTransaction(t *testing.T) {
	st := wrkinmem.New(memtx.New())
	svc := definitions.New(definitions.Deps{Store: failingSecrets{st}, Compiler: &fakeCompiler{}})
	observed := false
	svc.Observe(func(context.Context, *model.Worker, *model.Worker) { observed = true })
	err := svc.Create(admin(t.Context()), valid("w"))
	if err == nil || errors.Is(err, model.ErrInvalidWorker) || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v", err)
	}
	if _, err := st.Workers().Get(t.Context(), "w"); !errors.Is(err, kernel.ErrNotFound) || observed {
		t.Fatalf("the failed save left a worker (%v) or told an observer (%t)", err, observed)
	}
	// Without a Projects, no project exists.
	in := valid("p")
	in.ProjectKey = ptr("p1")
	wantInvalid(t, svc.Create(admin(t.Context()), in), `project "p1" does not exist`)
}

// TestUnitWithoutDecider: a context with a principal but no decider admits
// only the principal's own administrator flag.
func TestUnitWithoutDecider(t *testing.T) {
	f := newFixture(t)
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "root", Admin: true})
	if err := f.svc.Create(ctx, valid("w")); err != nil {
		t.Fatal(err)
	}
	ctx = kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "someone"})
	_, err := f.svc.Get(ctx, "w", "")
	wantStatus(t, err, http.StatusForbidden)
}

// brokenStore fails the one WorkerStore method its fail names with errDown.
type brokenStore struct {
	port.Store
	fail string
}

type brokenWorkers struct {
	port.WorkerStore
	fail string
}

var errDown = errors.New("database unavailable")

func (s brokenStore) Workers() port.WorkerStore { return brokenWorkers{s.Store.Workers(), s.fail} }

func (w brokenWorkers) Get(ctx context.Context, key string) (model.Worker, error) {
	if w.fail == "Get" {
		return model.Worker{}, errDown
	}
	return w.WorkerStore.Get(ctx, key)
}

func (w brokenWorkers) Lock(ctx context.Context, key string) (model.Worker, error) {
	if w.fail == "Lock" {
		return model.Worker{}, errDown
	}
	return w.WorkerStore.Lock(ctx, key)
}

func (w brokenWorkers) Update(ctx context.Context, v model.Worker) error {
	if w.fail == "Update" {
		return errDown
	}
	return w.WorkerStore.Update(ctx, v)
}

func (w brokenWorkers) Delete(ctx context.Context, key string) error {
	if w.fail == "Delete" {
		return errDown
	}
	return w.WorkerStore.Delete(ctx, key)
}

func (w brokenWorkers) List(ctx context.Context, f port.WorkerFilter) ([]model.Worker, error) {
	if w.fail == "List" {
		return nil, errDown
	}
	return w.WorkerStore.List(ctx, f)
}

func (w brokenWorkers) Secrets(ctx context.Context, key string) (map[string]string, error) {
	if w.fail == "Secrets" {
		return nil, errDown
	}
	return w.WorkerStore.Secrets(ctx, key)
}

func (w brokenWorkers) DeleteSecret(ctx context.Context, key, name string) error {
	if w.fail == "DeleteSecret" {
		return errDown
	}
	return w.WorkerStore.DeleteSecret(ctx, key, name)
}

func (w brokenWorkers) PutSecret(ctx context.Context, key, name, value string) error {
	if w.fail == "PutSecret" {
		return errDown
	}
	return w.WorkerStore.PutSecret(ctx, key, name, value)
}

// brokenCompiler fails as a cancelled compile does: with an error that is
// no compile error.
type brokenCompiler struct{}

func (brokenCompiler) Compile(context.Context, string) (model.Program, error) {
	return model.Program{}, context.Canceled
}

// TestUnitStoreFailures: a store, compiler or project lookup that fails is
// passed on as a server fault, never as a refusal of the definition.
func TestUnitStoreFailures(t *testing.T) {
	ctx := admin(t.Context())
	fixtureWith := func(t *testing.T, fail string) *definitions.Service {
		t.Helper()
		f := newFixture(t)
		seed := valid("w")
		seed.Debug, seed.Shared = ptr(true), ptr(true)
		if err := f.svc.Create(ctx, seed); err != nil {
			t.Fatal(err)
		}
		if d, err := f.svc.Get(ctx, "w", ""); err != nil || !d.Debug || !d.Shared {
			t.Fatalf("seed %+v, %v", d.Worker, err)
		}
		return definitions.New(definitions.Deps{
			Store: brokenStore{f.store, fail}, Compiler: f.compiler,
			Projects: &accessapitest.Projects{Err: errDown},
		})
	}
	update := definitions.Save{Key: "w", Secrets: []definitions.Entry{{Key: "token", Remove: true}}}
	for _, c := range []struct {
		fail string
		call func(*definitions.Service) error
	}{
		{"Get", func(s *definitions.Service) error { return errOf(s.Get(ctx, "w", "")) }},
		{"Lock", func(s *definitions.Service) error { return s.Update(ctx, update) }},
		{"Get", func(s *definitions.Service) error { return s.Delete(ctx, "w", "") }},
		{"Secrets", func(s *definitions.Service) error { return errOf(s.Get(ctx, "w", "")) }},
		{"Secrets", func(s *definitions.Service) error { return errOf(s.List(ctx, "", "")) }},
		{"Secrets", func(s *definitions.Service) error { return s.Update(ctx, update) }},
		{"List", func(s *definitions.Service) error { return errOf(s.List(ctx, "", "")) }},
		{"Update", func(s *definitions.Service) error { return s.Update(ctx, update) }},
		{"DeleteSecret", func(s *definitions.Service) error { return s.Update(ctx, update) }},
		{"PutSecret", func(s *definitions.Service) error {
			return s.Update(ctx, definitions.Save{Key: "w", Secrets: []definitions.Entry{{Key: "n", Value: ptr("v")}}})
		}},
		{"Delete", func(s *definitions.Service) error { return s.Delete(ctx, "w", "") }},
		{"", func(s *definitions.Service) error {
			in := valid("p")
			in.ProjectKey = ptr("p1")
			return s.Create(ctx, in)
		}},
	} {
		if err := c.call(fixtureWith(t, c.fail)); !errors.Is(err, errDown) || errors.Is(err, model.ErrInvalidWorker) {
			t.Errorf("%s: %v", c.fail, err)
		}
	}
	svc := definitions.New(definitions.Deps{Store: wrkinmem.New(memtx.New()), Compiler: brokenCompiler{}})
	if err := svc.Create(ctx, valid("w")); !errors.Is(err, context.Canceled) {
		t.Fatalf("compiler failure: %v", err)
	}
}

func TestUnitDeleteForgetsMetrics(t *testing.T) {
	f := newFixture(t)
	var forgotten []string
	svc := definitions.New(definitions.Deps{Store: f.store, Forget: func(key string) { forgotten = append(forgotten, key) }})
	ctx := admin(t.Context())
	if err := f.svc.Create(ctx, valid("_unsaved")); err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("rollback")
	if err := f.store.Tx(ctx, func(ctx context.Context) error {
		if err := svc.Delete(ctx, "_unsaved", ""); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) || len(forgotten) != 0 {
		t.Fatalf("rolled back delete = %v, forgot %v", err, forgotten)
	}
	if err := svc.Delete(ctx, "_unsaved", ""); err != nil || !slices.Equal(forgotten, []string{"_unsaved"}) {
		t.Fatalf("committed delete = %v, forgot %v", err, forgotten)
	}
}

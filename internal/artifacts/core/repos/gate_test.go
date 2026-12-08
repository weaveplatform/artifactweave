package repos

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// repoGate is a fake artifactsapi.Gate: it wants the actions and keys in
// wants, answers each repository with answers[key] (PROCEED otherwise),
// and records each request it decides.
type repoGate struct {
	wants   map[string]bool
	answers map[string]artifactsapi.GateDecision
	err     error
	asked   []artifactsapi.GateRequest
	checks  int
}

func (g *repoGate) Wants(action, key, path string) bool {
	g.checks++
	return path == "" && (g.wants[action] || g.wants[action+" "+key])
}

func (g *repoGate) Before(_ context.Context, req artifactsapi.GateRequest) (artifactsapi.GateDecision, error) {
	g.asked = append(g.asked, req)
	return g.answers[req.RepoKey], g.err
}

func (g *repoGate) keys() string {
	out := make([]string, 0, len(g.asked))
	for _, r := range g.asked {
		out = append(out, r.Action+" "+r.RepoKey)
	}
	return strings.Join(out, ",")
}

func local(key string) repo.Config {
	return *repo.Defaults(&repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic})
}

// gateRun runs changes through GateChanges under GateWrites, the way the
// repositories API does inside its transaction, and counts the passes.
func gateRun(ctx context.Context, g artifactsapi.Gate, changes func() []Change) (int, error) {
	passes := 0
	_, err := GateWrites(ctx, g, func(ctx context.Context) (struct{}, error) {
		passes++
		return struct{}{}, GateChanges(ctx, g, changes())
	})
	return passes, err
}

// TestUnitGateChanges: under GateWrites each wanted change is asked once,
// outside the pass that found it, in the request's order, and the second
// pass goes through; a batch's first STOP refuses every change and asks no
// further one, with the worker's message or one naming the repository and
// the worker; WARN proceeds and adds the warning; a gate that cannot
// decide proceeds; no worker wanted means one pass and no payload.
func TestUnitGateChanges(t *testing.T) {
	user := kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "admin"})
	stored := local("team-libs")
	updated := stored
	updated.Description = "changed"
	batch := []Change{
		{Action: artifactsapi.ActionBeforeRepoCreate, Config: local("team-a")},
		{Action: artifactsapi.ActionBeforeRepoCreate, Config: local("plain")},
		{Action: artifactsapi.ActionBeforeRepoCreate, Config: local("team-b")},
	}
	t.Run("proceed", func(t *testing.T) {
		g := &repoGate{wants: map[string]bool{artifactsapi.ActionBeforeRepoCreate: true}}
		passes, err := gateRun(user, g, func() []Change { return batch })
		if err != nil || passes != 2 || g.keys() != "BEFORE_REPO_CREATE team-a,BEFORE_REPO_CREATE plain,BEFORE_REPO_CREATE team-b" {
			t.Fatalf("%d passes, %v, asked %s", passes, err, g.keys())
		}
		if g.asked[0].Principal.Name != "admin" || g.asked[0].Path != "" {
			t.Fatalf("request %+v", g.asked[0])
		}
	})
	t.Run("stop refuses the batch", func(t *testing.T) {
		g := &repoGate{
			wants:   map[string]bool{artifactsapi.ActionBeforeRepoCreate: true},
			answers: map[string]artifactsapi.GateDecision{"plain": {Outcome: artifactsapi.GateRefuse, Message: "keys start with team-", Worker: "w"}},
		}
		passes, err := gateRun(user, g, func() []Change { return batch })
		var refused *artifactsapi.GateRefusal
		if !errors.As(err, &refused) || refused.Message != "keys start with team-" || !errors.Is(err, kernel.ErrForbidden) ||
			passes != 1 || g.keys() != "BEFORE_REPO_CREATE team-a,BEFORE_REPO_CREATE plain" {
			t.Fatalf("%d passes, %v, asked %s", passes, err, g.keys())
		}
	})
	for action, want := range map[string]string{
		artifactsapi.ActionBeforeRepoCreate: "Creation of repository 'team-libs' was refused by worker 'w'",
		artifactsapi.ActionBeforeRepoUpdate: "Update of repository 'team-libs' was refused by worker 'w'",
		artifactsapi.ActionBeforeRepoDelete: "Deletion of repository 'team-libs' was refused by worker 'w'",
	} {
		t.Run("a silent stop of "+action, func(t *testing.T) {
			g := &repoGate{
				wants:   map[string]bool{action: true},
				answers: map[string]artifactsapi.GateDecision{"team-libs": {Outcome: artifactsapi.GateRefuse, Worker: "w"}},
			}
			_, err := gateRun(user, g, func() []Change { return []Change{{Action: action, Config: updated, Stored: &stored}} })
			if err == nil || err.Error() != want {
				t.Fatalf("refusal %v, want %s", err, want)
			}
		})
	}
	t.Run("warn", func(t *testing.T) {
		g := &repoGate{
			wants:   map[string]bool{artifactsapi.ActionBeforeRepoDelete: true},
			answers: map[string]artifactsapi.GateDecision{"team-libs": {Outcome: artifactsapi.GateWarn, Message: "deleting"}},
		}
		ctx := artifactsapi.WithGateWarnings(user)
		passes, err := gateRun(ctx, g, func() []Change {
			return []Change{{Action: artifactsapi.ActionBeforeRepoDelete, Config: stored}}
		})
		if err != nil || passes != 2 || strings.Join(artifactsapi.GateWarnings(ctx), ";") != "deleting" {
			t.Fatalf("%d passes, %v, warnings %v", passes, err, artifactsapi.GateWarnings(ctx))
		}
	})
	t.Run("undecided", func(t *testing.T) {
		g := &repoGate{wants: map[string]bool{artifactsapi.ActionBeforeRepoUpdate: true}, err: errors.New("no helper")}
		if _, err := gateRun(user, g, func() []Change {
			return []Change{{Action: artifactsapi.ActionBeforeRepoUpdate, Config: updated, Stored: &stored}}
		}); err != nil {
			t.Fatalf("an undecided gate refused: %v", err)
		}
	})
	t.Run("not wanted", func(t *testing.T) {
		g := &repoGate{wants: map[string]bool{artifactsapi.ActionBeforeRepoCreate + " team-a": true}}
		passes, err := gateRun(user, g, func() []Change { return batch[1:2] })
		if err != nil || passes != 1 || len(g.asked) != 0 {
			t.Fatalf("%d passes, %v, asked %s", passes, err, g.keys())
		}
		if Wanted(g, artifactsapi.ActionBeforeRepoCreate, "plain", "team-b") ||
			!Wanted(g, artifactsapi.ActionBeforeRepoCreate, "plain", "team-a") || Wanted(nil, "x", "team-a") {
			t.Fatal("Wanted does not follow Wants")
		}
		if _, err := gateRun(user, nil, func() []Change { return batch }); err != nil {
			t.Fatalf("without a gate: %v", err)
		}
	})
	t.Run("a change that changes again is asked again", func(t *testing.T) {
		g := &repoGate{wants: map[string]bool{artifactsapi.ActionBeforeRepoUpdate: true}}
		n := 0
		passes, err := gateRun(user, g, func() []Change {
			n++
			c := updated
			c.Description = strings.Repeat("x", n)
			return []Change{{Action: artifactsapi.ActionBeforeRepoUpdate, Config: c, Stored: &stored}}
		})
		if !errors.Is(err, errGateUnsettled) || passes != maxGatePasses || len(g.asked) != maxGatePasses {
			t.Fatalf("%d passes, %v, %d asked", passes, err, len(g.asked))
		}
	})
	t.Run("outside GateWrites", func(t *testing.T) {
		g := &repoGate{wants: map[string]bool{artifactsapi.ActionBeforeRepoCreate: true}}
		if err := GateChanges(user, g, batch); !errors.Is(err, ErrGateOutsideWrites) || len(g.asked) != 0 {
			t.Fatalf("GateChanges outside GateWrites = %v", err)
		}
	})
}

// TestUnitGateChangePayloads: a create's payload carries the configuration
// as an administrator's read answers it, an update's its changes, a
// delete's neither; none carries a credential, and the metadata names the
// repository as JFrog's samples do.
func TestUnitGateChangePayloads(t *testing.T) {
	p := kernel.Principal{Name: "admin", TokenID: "t1"}
	remote := *repo.Defaults(&repo.Config{
		Key: "team-remote", Class: repo.Remote, PackageType: repo.NPM, URL: "https://registry.example",
		Username: "bot", Password: "s3cret", ProjectKey: "pay", Environments: []string{"PROD"},
		CustomHTTPHeaders: []repo.CustomHTTPHeader{{Name: "X-Token", Value: "h3ader", Sensitive: true}},
	})
	encode := func(c Change) string {
		raw, err := json.Marshal(ChangePayload(p, c))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	created := encode(Change{Action: artifactsapi.ActionBeforeRepoCreate, Config: remote})
	wantHead := `{"context":{"actor":"admin"},"metadata":{"repositoryKey":"team-remote","repositoryType":"remote",` +
		`"packageType":"npm","isFederated":false,"project":"pay","hasSharedProjects":false,"hasReplication":false,` +
		`"environments":["PROD"]},"userContext":{"id":"admin","isToken":true,"realm":"internal","triggerSource":"REST_API"},` +
		`"config":{`
	if !strings.HasPrefix(created, wantHead) || !strings.Contains(created, `"url":"https://registry.example"`) {
		t.Fatalf("create payload %s", created)
	}
	changed := remote
	changed.Password, changed.Description = "n3w", "now described"
	changed.CustomHTTPHeaders = []repo.CustomHTTPHeader{{Name: "X-Token", Value: "r0tated", Sensitive: true}}
	updated := encode(Change{Action: artifactsapi.ActionBeforeRepoUpdate, Config: changed, Stored: &remote})
	if !strings.Contains(updated, `"changeAttributes":[{"attributeName":"customHttpHeaders","oldValue":"***","newValue":"***"},`+
		`{"attributeName":"description","oldValue":"","newValue":"now described"},`+
		`{"attributeName":"password","oldValue":"***","newValue":"***"}]`) || strings.Contains(updated, `"config"`) {
		t.Fatalf("update payload %s", updated)
	}
	deleted := encode(Change{Action: artifactsapi.ActionBeforeRepoDelete, Config: remote})
	if strings.Contains(deleted, `"config"`) || strings.Contains(deleted, "changeAttributes") {
		t.Fatalf("delete payload %s", deleted)
	}
	for _, payload := range []string{created, updated, deleted} {
		for _, secret := range []string{"s3cret", "n3w", "h3ader", "r0tated"} {
			if strings.Contains(payload, secret) {
				t.Fatalf("a payload carries %s: %s", secret, payload)
			}
		}
	}
	federated := encode(Change{Action: artifactsapi.ActionBeforeRepoDelete, Config: repo.Config{Key: "f", Class: repo.Federated}})
	if !strings.Contains(federated, `"repositoryType":"federated","packageType":"","isFederated":true,"project":null,`+
		`"hasSharedProjects":false,"hasReplication":false,"environments":[]`) {
		t.Fatalf("federated payload %s", federated)
	}
}

// TestUnitChangeAttributes: nested members are joined by », a member that
// appears or goes reads null on its missing side, a password set or
// cleared reads *** on the side that holds one, and an unchanged
// configuration lists nothing.
func TestUnitChangeAttributes(t *testing.T) {
	stored := *repo.Defaults(&repo.Config{Key: "r", Class: repo.Remote, PackageType: repo.Generic, URL: "https://a.example"})
	if got := ChangeAttributes(stored, stored); got != nil {
		t.Fatalf("no change listed %+v", got)
	}
	updated := stored
	updated.Password = "p"
	updated.ContentSynchronisation = &repo.ContentSynchronisation{Enabled: true}
	got := ChangeAttributes(stored, updated)
	var names []string
	for _, a := range got {
		old, now := "null", "null"
		if a.OldValue != nil {
			old = *a.OldValue
		}
		if a.NewValue != nil {
			now = *a.NewValue
		}
		names = append(names, a.AttributeName+"="+old+">"+now)
	}
	if s := strings.Join(names, " "); !strings.Contains(s, "contentSynchronisation»enabled=") ||
		!strings.Contains(s, ">true") || !strings.Contains(s, "password=null>***") {
		t.Fatalf("changes %s", s)
	}
	if back := ChangeAttributes(updated, stored); !strings.Contains(back[len(back)-1].AttributeName, "password") ||
		back[len(back)-1].NewValue != nil {
		t.Fatalf("a cleared password %+v", back)
	}
}

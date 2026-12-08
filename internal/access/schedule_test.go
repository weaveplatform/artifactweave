package access_test

import (
	"context"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
)

// expiryGate wants BEFORE_TOKEN_EXPIRY alone and records its batches.
type expiryGate struct{ batches [][]accessapi.GatedToken }

func (g *expiryGate) Wants(action string) bool { return action == accessapi.ActionBeforeTokenExpiry }

func (*expiryGate) BeforeCreate(context.Context, accessapi.TokenGateRequest) (accessapi.TokenDecision, error) {
	return accessapi.TokenDecision{}, nil
}

func (*expiryGate) BeforeRevoke(context.Context, accessapi.TokenGateRequest) (accessapi.TokenDecision, error) {
	return accessapi.TokenDecision{}, nil
}

func (g *expiryGate) BeforeExpiry(_ context.Context, tokens []accessapi.GatedToken) error {
	g.batches = append(g.batches, tokens)
	return nil
}

// TestUnitTokenExpirySchedule: the module creates the hourly sweep
// schedule once, a restart keeps its position, and its handler announces a
// token that expires within a day to the registered gate with the
// trigger's fence last; a module without a token service schedules
// nothing.
func TestUnitTokenExpirySchedule(t *testing.T) {
	ctx := t.Context()
	st := inmem.New()
	must(t, st.Instance().Init(ctx, instance.InstanceIdentity{
		InstanceID: "jfrt@01234567-89ab-4cde-8f01-23456789abcd", ProtocolVersion: 1,
	}))
	tokens, err := token.New(ctx, st, token.Options{Now: clock, KeyBits: 1024})
	must(t, err)
	m, err := access.New(access.Deps{Store: st, Tokens: tokens})
	must(t, err)

	must(t, m.EnsureSchedules(ctx, st, now))
	first, err := st.Schedules().List(ctx, access.ExpiryScheduleKind)
	must(t, err)
	must(t, m.EnsureSchedules(ctx, st, now.Add(5*time.Hour)))
	again, err := st.Schedules().List(ctx, access.ExpiryScheduleKind)
	must(t, err)
	if len(first) != 1 || !first[0].Enabled || first[0].Cron != access.ExpiryCron ||
		len(again) != 1 || again[0] != first[0] {
		t.Fatalf("schedules %+v then %+v", first, again)
	}

	must(t, st.Tokens().Create(ctx, model.Token{
		ID: "soon", Subject: "jfac@01234567-89ab-4cde-8f01-23456789abcd/users/ann", Scope: kernel.UserScope(),
		IssuedAt: now, ExpiresAt: now.Add(time.Hour), Revocable: true, AccessDigest: []byte("soon"),
	}))
	handler := m.ScheduleHandlers()[access.ExpiryScheduleKind]
	if handler == nil {
		t.Fatal("no expiry handler")
	}
	fenced := 0
	trigger := schedule.Trigger{Fence: func(context.Context) error { fenced++; return nil }}
	// No gate: the sweep reads nothing.
	must(t, handler(ctx, trigger))
	g := &expiryGate{}
	m.RegisterTokenGate(g)
	must(t, handler(ctx, trigger))
	if len(g.batches) != 1 || len(g.batches[0]) != 1 || g.batches[0][0].ID != "soon" || fenced != 1 {
		t.Fatalf("batches %+v, fenced %d", g.batches, fenced)
	}

	bare, err := access.New(access.Deps{Store: inmem.New()})
	must(t, err)
	bare.RegisterTokenGate(g)
	must(t, bare.EnsureSchedules(ctx, st, now))
	if len(bare.ScheduleHandlers()) != 0 {
		t.Fatal("a module without tokens has a schedule handler")
	}
}

package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// The token API's answers under BEFORE_CREATE_TOKEN and BEFORE_REVOKE_TOKEN
// workers (HOOK-08). The gate stands in for the workers module: it
// refuses tokens for the user gated and the revocation of gated-token, so
// its rows sit beside the shared fixture's without changing them. Every
// other mint passes it and answers as before. The real worker's answers
// are TestAccWorkersTokenGateOverStores's.

const stGatedToken = "gated-token"

// refuseGatedTokens refuses what the rows below ask of it.
type refuseGatedTokens struct{}

func (refuseGatedTokens) Wants(action string) bool {
	return action == accessapi.ActionBeforeCreateToken || action == accessapi.ActionBeforeRevokeToken
}

func (refuseGatedTokens) BeforeCreate(_ context.Context, r accessapi.TokenGateRequest) (accessapi.TokenDecision, error) {
	if strings.HasSuffix(r.TokenSpec.Subject, "/users/gated") {
		return accessapi.TokenDecision{Outcome: accessapi.TokenRefuse, Message: "refused", Worker: "status"}, nil
	}
	return accessapi.TokenDecision{}, nil
}

func (refuseGatedTokens) BeforeRevoke(_ context.Context, r accessapi.TokenGateRequest) (accessapi.TokenDecision, error) {
	if r.Token.ID == stGatedToken {
		return accessapi.TokenDecision{Outcome: accessapi.TokenRefuse, Message: "refused", Worker: "status"}, nil
	}
	return accessapi.TokenDecision{}, nil
}

func (refuseGatedTokens) BeforeExpiry(context.Context, []accessapi.GatedToken) error { return nil }

var tokenGateStatusPart = statusPart{
	tune: func(c *RouterConfig) { c.Tokens.SetGate(refuseGatedTokens{}, nil) },
	rows: func() []statusCase {
		const (
			create  = "POST /access/api/v1/tokens"
			revoke  = "DELETE /access/api/v1/tokens/{tokenId}"
			lCreate = "POST /artifactory/api/security/token"
			lRevoke = "POST /artifactory/api/security/token/revoke"
		)
		return []statusCase{
			{create, "/access/api/v1/tokens", "admin-token", `{"username":"gated","scope":"applied-permissions/admin"}`, 403},
			{lCreate, "/artifactory/api/security/token", "admin", "form:username=gated&scope=member-of-groups:readers", 403},
			// Authentication and the caller's rights are decided first.
			{create, "/access/api/v1/tokens", "", `{"username":"gated"}`, 401},
			{create, "/access/api/v1/tokens", "user-token", `{"username":"gated"}`, 403},
			{revoke, "/access/api/v1/tokens/" + stGatedToken, "admin", "", 403},
			{lRevoke, "/artifactory/api/security/token/revoke", "admin", "form:token_id=" + stGatedToken, 403},
			{revoke, "/access/api/v1/tokens/" + stGatedToken, "", "", 401},
			// A missing token answers 404 without asking the gate.
			{revoke, "/access/api/v1/tokens/gated-missing", "admin", "", 404},
		}
	},
	seed: func(t *testing.T, db *inmem.Store, _ blob.Store) {
		id, err := db.Instance().Get(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		rec := accesstest.Token{
			ID: stGatedToken, Subject: "jfac@" + strings.TrimPrefix(id.InstanceID, "jfrt@") + "/users/admin",
			Revocable: true, Scope: kernel.UserScope(), IssuedAt: time.Now().Truncate(time.Second),
			AccessDigest: []byte(stGatedToken),
		}
		if err := db.Tokens().Create(t.Context(), rec); err != nil {
			t.Fatal(err)
		}
	},
}

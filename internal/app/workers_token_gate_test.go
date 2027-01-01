package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/workers"
	wmodel "github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// TestAccWorkersTokenGateOverStores runs the three token workers (HOOK-08)
// through the real server, engine and worker-host pool over SQLite and
// PostgreSQL:
//   - BEFORE_CREATE_TOKEN refuses with 403 and its message (string and
//     numeric STOP), stores nothing, warns with X-JFrog-Worker-Warning,
//     lets a script error through, and never shapes the token it lets
//     through; the encrypted password, a registry token and a worker's own
//     platformToken never run it;
//   - BEFORE_REVOKE_TOKEN refuses revocation by id, by value, through the
//     legacy route, through Distribution and through npm logout, and the
//     token still authenticates;
//   - BEFORE_TOKEN_EXPIRY receives a token that expires within a day once,
//     from the access module's sweep, whose hourly schedule exists.
func TestAccWorkersTokenGateOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersTokenGateOverStores(t, backend) })
	}
}

// tokenCreateSource answers by the description the token asks for. Its
// PROCEED returns a broader scope, an endless lifetime and a whole
// tokenSpec, which must change nothing.
const tokenCreateSource = `export default async (context, data) => {
	if (data.tokenSpec.expiresIn === 61) return { status: "CREATE_TOKEN_STOP", message: "legacy stop" };
	switch (data.tokenSpec.description) {
	case "stop": return { status: "CREATE_TOKEN_STOP", message: "no admin tokens" };
	case "two": return { status: 2, message: "numeric stop" };
	case "three": return { status: 3, message: "careful" };
	case "boom": throw new Error("boom");
	}
	return {
		status: 1, message: "ok", scope: ["applied-permissions/admin"], expiresIn: 0,
		tokenSpec: { scope: ["applied-permissions/admin"], expiresIn: 0, audience: ["*@*"], refreshable: true },
	};
};`

const tokenRevokeSource = `export default async (context, data) =>
	data.token.description === "keep"
		? { status: "REVOKE_TOKEN_STOP", message: "keep this token" }
		: { status: "REVOKE_TOKEN_PROCEED", message: "" };`

const tokenExpirySource = `export default async (context, data) =>
	({ message: "expiring " + data.tokens.map(t => t.id + "/" + t.description).join(",") + " for " + data.userContext.id });`

// tokenCallerSource reads the token list through platformHttp, which
// issues the execution's platformToken.
const tokenCallerSource = `export default async (context) => {
	const res = await context.clients.platformHttp.get("/access/api/v1/tokens");
	return { status: res.status };
};`

func testWorkersTokenGateOverStores(t *testing.T, backend string) {
	const password = "workers-token-admin"
	var (
		mu     sync.Mutex
		router RouterConfig
	)
	origHandler := newHandler
	newHandler = func(c RouterConfig) http.Handler {
		mu.Lock()
		router = c
		mu.Unlock()
		return origHandler(c)
	}
	t.Cleanup(func() { newHandler = origHandler })

	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.Bootstrap.AdminPassword = password
	cfg.Workers.HistoryEnabled = true
	cfg.Token.AllowBasicAuth = true
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, slog.New(slog.DiscardHandler), ready) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	addr := "http://" + <-ready
	mu.Lock()
	rc := router
	mu.Unlock()
	store, ok := rc.Store.(workers.Store)
	if !ok {
		t.Fatal("the router's store holds no workers")
	}

	// send sends body as JSON when it starts with "{", as a form when it
	// starts with "form:"; bearer, when set, replaces admin's password. The
	// Access API takes accessToken instead, but for the token route, which
	// token.allow_basic_auth opens to the password.
	accessToken := ""
	send := func(method, path, body, bearer string) (*http.Response, string) {
		t.Helper()
		ctype := ""
		switch {
		case strings.HasPrefix(body, "{"):
			ctype = "application/json"
		case strings.HasPrefix(body, "form:"):
			body, ctype = strings.TrimPrefix(body, "form:"), "application/x-www-form-urlencoded"
		}
		req, err := http.NewRequestWithContext(t.Context(), method, addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if bearer == "" && strings.HasPrefix(path, "/access/") && method+" "+path != "POST /access/api/v1/tokens" {
			bearer = accessToken
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		} else {
			req.SetBasicAuth("admin", password)
		}
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp, strings.TrimSpace(string(b))
	}
	must := func(want int, method, path, body string) (*http.Response, string) {
		t.Helper()
		resp, out := send(method, path, body, "")
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, resp.StatusCode, out, want)
		}
		return resp, out
	}
	refused := func(method, path, body, message string) {
		t.Helper()
		if _, out := must(403, method, path, body); !strings.Contains(out, message) {
			t.Fatalf("%s %s refusal: %s, want %q", method, path, out, message)
		}
	}
	deploy := func(key, action, src string) {
		t.Helper()
		def, _ := json.Marshal(map[string]any{"key": key, "action": action, "enabled": true, "debug": true, "sourceCode": src})
		must(201, http.MethodPost, "/worker/api/v1/workers", string(def))
	}
	runs := func(key string) []wmodel.WorkerExecution {
		t.Helper()
		got, _, err := store.Workers().Executions(t.Context(), port.ExecutionQuery{Worker: key, Page: kernel.Page{Limit: 1000}})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	type minted struct {
		TokenID     string `json:"token_id"`
		AccessToken string `json:"access_token"`
		Scope       string `json:"scope"`
		ExpiresIn   int    `json:"expires_in"`
	}
	mint := func(body string) (*http.Response, minted) {
		t.Helper()
		resp, out := must(200, http.MethodPost, "/access/api/v1/tokens", body)
		var m minted
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			t.Fatal(err)
		}
		return resp, m
	}
	stored := func(description string) int {
		t.Helper()
		_, out := must(200, http.MethodGet, "/access/api/v1/tokens", "")
		var list struct {
			Tokens []struct {
				Description string `json:"description"`
			} `json:"tokens"`
		}
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, tok := range list.Tokens {
			if tok.Description == description {
				n++
			}
		}
		return n
	}

	must(200, http.MethodPut, "/artifactory/api/repositories/wtok-npm", `{"rclass":"local","packageType":"npm"}`)
	// Minted before the worker exists, which it would run, and for two days,
	// so the expiry sweep below leaves it out.
	_, session := mint(`{"description":"session","expires_in":172800}`)
	accessToken = session.AccessToken
	deploy("creator", "BEFORE_CREATE_TOKEN", tokenCreateSource)

	// STOP, as a string and as a number: 403 with the message, no token.
	refused(http.MethodPost, "/access/api/v1/tokens",
		`{"description":"stop","scope":"applied-permissions/admin","expires_in":0}`, "no admin tokens")
	refused(http.MethodPost, "/access/api/v1/tokens", `{"description":"two"}`, "numeric stop")
	refused(http.MethodPost, "/artifactory/api/security/token", "form:username=admin&expires_in=61",
		"legacy stop")
	if stored("stop")+stored("two") != 0 {
		t.Fatal("a refused token was stored")
	}
	execs := runs("creator")
	if len(execs) != 3 || execs[len(execs)-1].Status != wmodel.StatusSuccess {
		t.Fatalf("creator executions after the refusals: %+v", execs)
	}
	var payload struct {
		TokenSpec struct {
			Scope     []string `json:"scope"`
			ExpiresIn int64    `json:"expiresIn"`
			Subject   string   `json:"subject"`
		} `json:"tokenSpec"`
		UserContext struct {
			ID string `json:"id"`
		} `json:"userContext"`
	}
	if err := json.Unmarshal(execs[len(execs)-1].Payload, &payload); err != nil ||
		strings.Join(payload.TokenSpec.Scope, " ") != "applied-permissions/admin" || payload.TokenSpec.ExpiresIn != 0 ||
		!strings.HasSuffix(payload.TokenSpec.Subject, "/users/admin") || payload.UserContext.ID != "admin" {
		t.Fatalf("stop payload: %s", execs[len(execs)-1].Payload)
	}

	// PROCEED creates the token as asked, whatever else the worker returned.
	resp, one := mint(`{"description":"one","scope":"applied-permissions/user","expires_in":3600}`)
	if one.Scope != "applied-permissions/user" || one.ExpiresIn != 3600 || resp.Header.Get("X-JFrog-Worker-Warning") != "" {
		t.Fatalf("proceed: %+v %v", one, resp.Header)
	}
	// WARN creates it, with the warning header.
	resp, three := mint(`{"description":"three"}`)
	if resp.Header.Get("X-JFrog-Worker-Warning") != "careful" {
		t.Fatalf("warn header: %v", resp.Header)
	}
	// A failing worker lets the token through, and the failure is recorded.
	mint(`{"description":"boom"}`)
	if execs = runs("creator"); len(execs) != 6 || execs[0].ErrorCode != "WORKER_SCRIPT_ERROR" {
		t.Fatalf("creator executions: %d, newest %+v", len(execs), execs[0])
	}

	// The platform's own tokens run no worker.
	must(200, http.MethodGet, "/artifactory/api/security/encryptedPassword", "")
	must(200, http.MethodGet, "/v2/token", "")
	def, _ := json.Marshal(map[string]any{"key": "caller", "action": "GENERIC_EVENT", "enabled": true, "sourceCode": tokenCallerSource})
	must(201, http.MethodPost, "/worker/api/v1/workers", string(def))
	if _, out := must(200, http.MethodPost, "/worker/api/v1/execute/caller", `{}`); !strings.Contains(out, "200") {
		t.Fatalf("caller: %s", out)
	}
	if n := len(runs("creator")); n != 6 {
		t.Fatalf("the platform's tokens ran the creator: %d executions", n)
	}

	// Revocation refused everywhere; the token still authenticates.
	_, keep := mint(`{"description":"keep"}`)
	deploy("revoker", "BEFORE_REVOKE_TOKEN", tokenRevokeSource)
	refused(http.MethodDelete, "/access/api/v1/tokens/"+keep.TokenID, "", "keep this token")
	refused(http.MethodDelete, "/access/api/v1/tokens/revoke", `{"token":"`+keep.AccessToken+`"}`, "keep this token")
	refused(http.MethodPost, "/artifactory/api/security/token/revoke", "form:token_id="+keep.TokenID, "keep this token")
	refused(http.MethodPost, "/distribution/api/v1/security/token/revoke", "form:token_id="+keep.TokenID, "keep this token")
	refused(http.MethodDelete, "/artifactory/api/npm/wtok-npm/-/user/token/"+url.PathEscape(keep.AccessToken), "", "keep this token")
	if resp, out := send(http.MethodGet, "/access/api/v1/tokens/"+keep.TokenID, "", keep.AccessToken); resp.StatusCode != 200 {
		t.Fatalf("the kept token: %d %s", resp.StatusCode, out)
	}
	if n := len(runs("revoker")); n != 5 {
		t.Fatalf("revoker executions: %d", n)
	}
	// Another token's revocation proceeds.
	must(200, http.MethodDelete, "/access/api/v1/tokens/"+three.TokenID, "")

	// The expiry sweep: its schedule exists, and a token that expires
	// within a day reaches the worker once.
	sched, ok := rc.Store.(interface{ Schedules() schedule.Store })
	if !ok {
		t.Fatal("the router's store holds no schedules")
	}
	if states, err := sched.Schedules().List(t.Context(), access.ExpiryScheduleKind); err != nil || len(states) != 1 ||
		!states[0].Enabled || states[0].Cron != access.ExpiryCron {
		t.Fatalf("expiry schedule: %+v %v", states, err)
	}
	_, soon := mint(`{"description":"soon","expires_in":3600}`)
	deploy("expiry", "BEFORE_TOKEN_EXPIRY", tokenExpirySource)
	n, err := rc.Tokens.SweepExpiry(t.Context(), nil)
	// one, minted for an hour, is due too.
	if err != nil || n != 2 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	if n, err = rc.Tokens.SweepExpiry(t.Context(), nil); err != nil || n != 0 {
		t.Fatalf("second sweep: %d %v", n, err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for len(runs("expiry")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the expiry worker did not run")
		}
		time.Sleep(100 * time.Millisecond)
	}
	got := runs("expiry")
	if len(got) != 1 || got[0].Status != wmodel.StatusSuccess ||
		!strings.Contains(string(got[0].Result), soon.TokenID+"/soon") ||
		!strings.Contains(string(got[0].Result), one.TokenID+"/one") || !strings.HasSuffix(string(got[0].Result), " for system\"}") {
		t.Fatalf("expiry run: %+v %s", got, got[0].Result)
	}
}

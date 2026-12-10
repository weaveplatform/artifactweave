package execute

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
)

type historyTokens struct{ accessapi.Tokens }

func (historyTokens) Issue(context.Context, accessapi.TokenRequest) (accessapi.IssuedToken, error) {
	return accessapi.IssuedToken{AccessToken: "invented-session-value", TokenID: "session"}, nil
}

func (historyTokens) RevokeID(context.Context, string) error { return nil }

type historyIdentity struct{ accessapi.Identity }

func (historyIdentity) User(context.Context, string) (accessapi.UserInfo, error) {
	return accessapi.UserInfo{Name: "operator"}, nil
}

func TestUnitAllAccessibleWorkerSecretsRedacted(t *testing.T) {
	ctx := t.Context()
	for _, fail := range []bool{false, true} {
		f := newFixture(t, nil)
		w := f.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true, Debug: true, CreatedBy: "operator"})
		ws := f.store.Workers()
		const saved, shared, staged = "invented-saved", "invented-chain", "invented-staged"
		if err := ws.PutSecret(ctx, w.Key, "own", saved); err != nil {
			t.Fatal(err)
		}
		if err := ws.CreateChain(ctx, model.Chain{Key: "group"}, map[string]string{"common": shared, "number": "24680"}); err != nil {
			t.Fatal(err)
		}
		if err := ws.AddChainMember(ctx, "group", w.Key); err != nil {
			t.Fatal(err)
		}
		rt, err := runctx.New(runctx.Deps{Tokens: historyTokens{}, Identity: historyIdentity{}, Store: f.store})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(rt.Close)
		f.engine.d.Services = func(e runctx.Execution) Session { return rt.Services(e) }
		opts := RunOptions{
			TestRun: true, ForceRecord: true, KeepLogs: true,
			StagedSecrets: []definitions.Entry{{Key: "draft", Value: ptr(staged)}},
		}
		if fail {
			opts.ChainKey = "group"
		}
		f.sandbox.run = func(ctx context.Context, _ model.Program, _ model.RunInput, svc port.ContextServices) (model.RunOutput, error) {
			var values []string
			for _, call := range []struct{ service, args string }{
				{runctx.ServiceSecrets, `["own"]`},
				{runctx.ServiceSecrets, `["common"]`},
				{runctx.ServiceSecrets, `["draft"]`},
				{runctx.ServiceToken, `[]`},
			} {
				reply, callErr := svc.Call(ctx, call.service, "get", json.RawMessage(call.args))
				if callErr != nil {
					t.Fatal(callErr)
				}
				var v string
				if err := json.Unmarshal(reply, &v); err != nil || v == "" {
					t.Fatalf("fixture context value unavailable: %v", err)
				}
				values = append(values, v)
			}
			// The same execution must protect both versions when the saved value changes.
			if err := ws.PutSecret(ctx, w.Key, "own", "invented-next"); err != nil {
				t.Fatal(err)
			}
			message := strings.Join(append(values, "invented-next"), " / ")
			out := model.RunOutput{Logs: []model.LogEntry{{Level: "info", Message: message, Time: t0}}}
			if fail {
				out.ErrorCode, out.ErrorMessage = model.CodeScriptError, message
			} else {
				out.Value = json.RawMessage(`{"note":"` + message + `","number":24680}`)
			}
			return out, nil
		}
		out, err := f.engine.Run(ctx, w, model.TriggerTest, nil, opts)
		if err != nil || out.Failed() != fail {
			t.Fatalf("run failed=%t: %v", out.Failed(), err)
		}
		const masked = "*** / *** / *** / *** / ***"
		h := f.history(t)
		if len(h) != 1 || len(out.Logs) != 1 || out.Logs[0].Message != masked {
			t.Fatal("expected one history entry and one masked test console line")
		}
		var lines []model.LogEntry
		if err := json.Unmarshal(h[0].Logs, &lines); err != nil || len(lines) != 1 || lines[0].Message != masked {
			t.Fatalf("recorded console: %v", err)
		}
		if fail && h[0].Error != masked || !fail && string(h[0].Result) != `{"note":"`+masked+`","number":"***"}` {
			t.Fatal("unexpected recorded output")
		}
		if logs := f.log.String(); !strings.Contains(logs, masked) || strings.Contains(logs, "invented-") {
			t.Fatal("unexpected debug console output")
		}
	}
}

func TestUnitWorkerHistoryEntryBounds(t *testing.T) {
	t.Run("default off", func(t *testing.T) {
		f := newFixture(t, func(l *workersapi.Limits) { *l = workersapi.DefaultLimits() })
		w := f.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true, Debug: true})
		f.fail(model.CodeScriptError)
		if _, err := f.engine.Run(t.Context(), w, model.TriggerHTTP, nil, RunOptions{ForceRecord: true}); err != nil {
			t.Fatal(err)
		}
		if len(f.history(t)) != 0 {
			t.Fatal("default settings collected a forced failure")
		}
	})
	for _, tc := range []struct {
		name                                string
		limit                               int64
		payload, result, message, wantError string
	}{
		{"success with log", 100, `{"key":"input"}`, `"result"`, "", ""},
		{"success with large result", 24, `{}`, `"` + strings.Repeat("字", 60) + `"`, "", ""},
		{"failure with large input", 12, `{"key":"oversize"}`, "", "failure", "failure"},
		{"failure with large error", 7, `{}`, "", strings.Repeat("字", 50), "字字"},
		{"one byte", 1, `{}`, "", "字", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(l *workersapi.Limits) { l.HistoryMaxEntrySize = tc.limit })
			w := f.save(t, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true, Debug: true})
			f.sandbox.run = func(context.Context, model.Program, model.RunInput, port.ContextServices) (model.RunOutput, error) {
				out := model.RunOutput{Value: json.RawMessage(tc.result), Logs: []model.LogEntry{{Message: strings.Repeat("line", 100), Time: t0}}}
				if tc.message != "" {
					out.ErrorCode, out.ErrorMessage = model.CodeScriptError, tc.message
				}
				return out, nil
			}
			if _, err := f.engine.Run(t.Context(), w, model.TriggerHTTP, json.RawMessage(tc.payload), RunOptions{}); err != nil {
				t.Fatal(err)
			}
			h := f.history(t)
			if len(h) != 1 {
				t.Fatalf("record count %d", len(h))
			}
			e := h[0]
			if got := len(e.Payload) + len(e.Result) + len(e.Logs) + len(e.Error); int64(got) > tc.limit || !e.Truncated {
				t.Fatalf("truncated=%t, retained %d bytes, limit %d", e.Truncated, got, tc.limit)
			}
			for _, b := range [][]byte{e.Payload, e.Result, e.Logs} {
				if len(b) > 0 && !json.Valid(b) {
					t.Fatal("invalid retained JSON")
				}
			}
			if e.Error != tc.wantError || !utf8.ValidString(e.Error) || tc.message != "" && e.ErrorCode != model.CodeScriptError {
				t.Fatalf("retained error %q, code %q", e.Error, e.ErrorCode)
			}
		})
	}
}

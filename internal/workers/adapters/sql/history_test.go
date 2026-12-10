package sql_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	wrksql "github.com/weaveplatform/artifactweave/internal/workers/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runs"
)

type replayRecorder struct{ input string }

func (r *replayRecorder) Run(_ context.Context, _ model.Worker, _ model.WorkerTrigger, data json.RawMessage, _ execute.RunOptions) (model.Outcome, error) {
	r.input = string(data)
	return model.Outcome{Ran: true}, nil
}

func TestAccWorkerHistoryInputAtRest(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "operator", Admin: true})
	db := sqltest.OpenSQLite(t, wrksql.Module)
	keyed := wrksql.New(db)
	plain := wrksql.New(dialect.New(db.DB(), db.Dialect(), nil))
	if err := keyed.Workers().Create(ctx, model.Worker{Key: "w", Action: "GENERIC_EVENT", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	const marker = "invented-input-value"
	const input = `{ "fixture": "` + marker + `", "sequence": 9007199254740993 }`
	record := model.WorkerExecution{
		ID: "new", TraceID: "new", WorkerKey: "w", Payload: []byte(input),
		Result: []byte(`"result"`), Logs: []byte(`[]`), Status: model.StatusFailure, ErrorCode: model.CodeScriptError, Error: "***",
	}
	readStored := func(id string) []byte {
		t.Helper()
		var raw []byte
		if err := db.DB().QueryRowContext(ctx, "SELECT payload FROM worker_executions WHERE id = ?", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}

	if err := keyed.Workers().AddExecution(ctx, record); err != nil {
		t.Fatal(err)
	}
	stored := readStored(record.ID)
	if !crypt.IsSealed(stored) || bytes.Contains(stored, []byte(marker)) {
		t.Fatal("the SQL input column must contain a sealed envelope")
	}
	recorder := &replayRecorder{}
	svc := runs.New(runs.Deps{Store: keyed, Engine: recorder, HistoryEnabled: true})
	if _, err := svc.Rerun(ctx, "w", "", record.TraceID, false); err != nil || recorder.input != input {
		t.Fatalf("byte-exact authorized replay: %v", err)
	}
	withoutKeys := runs.New(runs.Deps{Store: plain, Engine: recorder, HistoryEnabled: true})
	list, err := withoutKeys.History(ctx, runs.HistoryQuery{Worker: "w"})
	if err != nil || len(list) != 1 {
		t.Fatalf("metadata listing without decryption: %v", err)
	}
	got := list[0]
	if got.TraceID != record.TraceID || got.Error != record.Error || got.ErrorCode != record.ErrorCode ||
		got.Payload != nil || got.Result != nil || got.Logs != nil {
		t.Fatal("unexpected history metadata or content")
	}
	recorder.input = ""
	if _, err := withoutKeys.Rerun(ctx, "w", "", record.TraceID, false); !errors.Is(err, dialect.ErrNoKeyring) || recorder.input != "" {
		t.Fatalf("sealed input without its keyring reached replay or lost its diagnostic: %v", err)
	}

	record.ID, record.TraceID = "unsealed", "unsealed"
	if err := plain.Workers().AddExecution(ctx, record); err != nil {
		t.Fatal(err)
	}
	if string(readStored(record.ID)) != input {
		t.Fatal("an explicitly unencrypted store must preserve the original input")
	}
	if _, err := svc.Rerun(ctx, "w", "", record.TraceID, false); err != nil || recorder.input != input {
		t.Fatalf("existing plaintext row must replay through a keyed store: %v", err)
	}
	if string(readStored(record.ID)) != input {
		t.Fatal("replay rewrote an existing row")
	}
	record.ID, record.TraceID, record.Payload = "dropped", "dropped", nil
	if err := keyed.Workers().AddExecution(ctx, record); err != nil || readStored(record.ID) != nil {
		t.Fatalf("a dropped input must remain NULL: %v", err)
	}
}

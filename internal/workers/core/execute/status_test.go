package execute

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// TestUnitEngineStatusTable: for every before-action of the catalogue, the
// number, the family's name and the bare name of each verdict normalise to
// the same decision, an alias behaving as the action it names; a name of
// another family, an unknown one or none is invalid.
func TestUnitEngineStatusTable(t *testing.T) {
	forms := 0
	for _, a := range catalogue.All() {
		if a.Result != catalogue.ResultStatus {
			continue
		}
		for i, verdict := range []string{"PROCEED", "STOP", "WARN"} {
			want := model.Decision(i + 1)
			for _, status := range append([]string{string(rune('1' + i))}, quoted(a.Statuses()[i]), quoted(verdict)) {
				out, err := normalise(a, json.RawMessage(`{"status":`+status+`,"message":"m"}`))
				if err != nil || out.Decision != want || out.Message != "m" {
					t.Errorf("%s status %s: %+v %v", a.Name, status, out, err)
				}
				forms++
			}
		}
		other := "UPLOAD_STOP"
		if a.StatusFamily == "UPLOAD" {
			other = "DOWNLOAD_STOP"
		}
		for _, bad := range []string{
			`{"status":` + quoted(other) + `}`, `{}`, `{"status":null}`, `{"status":0}`,
			`{"status":"MAYBE"}`, `{"status":true}`, `[]`, `null`, `{"status":"STOP_` + a.StatusFamily + `"}`,
		} {
			_, err := normalise(a, json.RawMessage(bad))
			var script *scriptError
			if !errors.As(err, &script) || !errors.Is(err, errInvalidStatus) || script.Error() != "invalid status for "+a.Name {
				t.Errorf("%s %s: %v", a.Name, bad, err)
			}
		}
	}
	if forms < 100 {
		t.Fatalf("only %d forms checked", forms)
	}
	// BEFORE_TOKEN_EXPIRY returns a message only (HOOK-08): the
	// CREATE_TOKEN_PROCEED of JFrog's sample is read past, never as a
	// decision.
	expiry, _ := catalogue.Lookup("BEFORE_TOKEN_EXPIRY")
	if out, err := normalise(expiry, json.RawMessage(`{"status":"CREATE_TOKEN_STOP","message":"due"}`)); err != nil ||
		out.Decision != model.Proceed || out.Message != "due" {
		t.Errorf("BEFORE_TOKEN_EXPIRY: %+v %v", out, err)
	}
	// An alias normalises as the action it names.
	upload, _ := catalogue.Lookup("BEFORE_UPLOAD_REQUEST")
	if out, err := normalise(upload, json.RawMessage(`{"status":"UPLOAD_WARN"}`)); err != nil || out.Decision != model.Warn {
		t.Errorf("alias: %+v %v", out, err)
	}
}

func quoted(s string) string { return `"` + s + `"` }

// TestUnitEngineExtras: modifiedRepoPath, requestHeaders and
// executionStatus survive for the actions that define them and are dropped
// for the others; an after-action and SCHEDULED_EVENT keep only the
// message, and GENERIC_EVENT its value unchanged.
func TestUnitEngineExtras(t *testing.T) {
	value := json.RawMessage(`{"status":"PROCEED","message":"m","modifiedRepoPath":{"key":"libs","path":"b.jar"},` +
		`"requestHeaders":{"X-A":{"value":["1"]}},"executionStatus":"WARN","extra":1}`)
	for _, a := range catalogue.All() {
		if a.Result != catalogue.ResultStatus {
			continue
		}
		raw := strings.Replace(string(value), `"status":"PROCEED"`, `"status":1`, 1)
		out, err := normalise(a, json.RawMessage(raw))
		if err != nil {
			t.Fatalf("%s: %v", a.Name, err)
		}
		has := func(extra string) bool { return slices.Contains(a.Extras, extra) }
		if (out.ModifiedRepoPath != nil) != has(extraModifiedRepoPath) ||
			(out.RequestHeaders != nil) != has(extraRequestHeaders) ||
			(out.ExecutionStatus == model.Warn) != has(extraExecutionStatus) {
			t.Errorf("%s (extras %v): %+v", a.Name, a.Extras, out)
		}
	}
	for name, extras := range map[string][]string{
		"BEFORE_UPLOAD":           {extraModifiedRepoPath},
		"BEFORE_DOWNLOAD_REQUEST": {extraModifiedRepoPath},
		"ALT_REMOTE_PATH":         {extraModifiedRepoPath},
		"BEFORE_REMOTE_INFO":      {extraHeaders, extraRequestHeaders, extraExecutionStatus},
		"BEFORE_REMOTE_DOWNLOAD":  {extraHeaders, extraRequestHeaders},
		"BEFORE_DOWNLOAD":         nil,
	} {
		a, _ := catalogue.Lookup(name)
		if !slices.Equal(a.Extras, extras) {
			t.Errorf("%s extras %v, want %v", name, a.Extras, extras)
		}
	}
	remote, _ := catalogue.Lookup("BEFORE_REMOTE_INFO")
	// Both spellings of the upstream headers are read (HOOK-10): JFrog's
	// headers wins over research 17's requestHeaders, which is read alone.
	for raw, want := range map[string]string{
		`{"status":1,"headers":{"A":{"value":["h"]}}}`:                                        `{"A":{"value":["h"]}}`,
		`{"status":1,"requestHeaders":{"A":{"value":["r"]}}}`:                                 `{"A":{"value":["r"]}}`,
		`{"status":1,"headers":{"A":{"value":["h"]}},"requestHeaders":{"A":{"value":["r"]}}}`: `{"A":{"value":["h"]}}`,
		`{"status":1,"headers":null,"requestHeaders":{"A":{"value":["r"]}}}`:                  `{"A":{"value":["r"]}}`,
	} {
		out, err := normalise(remote, json.RawMessage(raw))
		if err != nil || string(out.RequestHeaders) != want {
			t.Errorf("%s: %s %v", raw, out.RequestHeaders, err)
		}
	}
	if _, err := normalise(remote, json.RawMessage(`{"status":1,"executionStatus":"DOWNLOAD_STOP"}`)); !errors.Is(err, errInvalidStatus) {
		t.Errorf("an invalid executionStatus: %v", err)
	}
	if out, err := normalise(remote, json.RawMessage(`{"status":1,"executionStatus":null}`)); err != nil || out.ExecutionStatus != 0 {
		t.Errorf("a null executionStatus: %+v %v", out, err)
	}
	for _, name := range []string{"AFTER_CREATE", "SCHEDULED_EVENT"} {
		a, _ := catalogue.Lookup(name)
		out, err := normalise(a, value)
		if err != nil || out.Message != "m" || out.Decision != model.Proceed || out.ModifiedRepoPath != nil ||
			out.Data != nil || out.ExecutionStatus != 0 {
			t.Errorf("%s: %+v %v", name, out, err)
		}
		if out, err := normalise(a, json.RawMessage(`42`)); err != nil || out.Message != "" {
			t.Errorf("%s without an object: %+v %v", name, out, err)
		}
	}
	generic, _ := catalogue.Lookup("GENERIC_EVENT")
	if out, err := normalise(generic, value); err != nil || string(out.Data) != string(value) {
		t.Errorf("GENERIC_EVENT: %+v %v", out, err)
	}
}

package execute

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// errInvalidStatus is a before-action's status that is missing, unknown or
// of another action's family. Its text, with the action's name, is the
// WORKER_SCRIPT_ERROR message recorded for it.
var errInvalidStatus = errors.New("invalid status for")

// The extras a response may carry (research 17, Worker action table); the
// catalogue lists which ones each action defines.
const (
	extraModifiedRepoPath = "modifiedRepoPath"
	extraRequestHeaders   = "requestHeaders"
	extraExecutionStatus  = "executionStatus"
)

// tokenExpiryFamily is the family JFrog's BEFORE_TOKEN_EXPIRY sample
// returns, CREATE_TOKEN_PROCEED, although the action's own names are the
// bare ones; both are accepted for it.
const tokenExpiryFamily = "CREATE_TOKEN"

// normalise turns what the script returned for action a into the outcome its
// trigger applies (baseline rule 8):
//   - a before-action's status is the number 1, 2 or 3, or the name
//     <FAMILY>_PROCEED, _STOP or _WARN of the action's family, or the bare
//     PROCEED, STOP or WARN; anything else, or none, is errInvalidStatus.
//     The extras the action defines survive; the others are dropped.
//   - an after-action or SCHEDULED_EVENT keeps only its message.
//   - GENERIC_EVENT keeps the value unchanged as Data.
func normalise(a catalogue.Action, value json.RawMessage) (model.Outcome, error) {
	out := model.Outcome{Decision: model.Proceed}
	switch a.Result {
	case catalogue.ResultFree:
		out.Data = value
		return out, nil
	case catalogue.ResultStatus:
		return normaliseStatus(a, value)
	}
	// An after-action that returns no object, or no message, has nothing
	// to keep: the result is a note for the history, never a decision.
	var body struct {
		Message *string `json:"message"`
	}
	if json.Unmarshal(value, &body) == nil && body.Message != nil {
		out.Message = *body.Message
	}
	return out, nil
}

func normaliseStatus(a catalogue.Action, value json.RawMessage) (model.Outcome, error) {
	out := model.Outcome{Decision: model.Proceed}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(value, &body); err != nil || body == nil {
		return out, invalidStatus(a)
	}
	d, ok := decision(a, body["status"])
	if !ok {
		return out, invalidStatus(a)
	}
	out.Decision = d
	if raw, ok := body["message"]; ok {
		_ = json.Unmarshal(raw, &out.Message)
	}
	for _, extra := range a.Extras {
		raw, ok := body[extra]
		if !ok || isNull(raw) {
			continue
		}
		switch extra {
		case extraModifiedRepoPath:
			out.ModifiedRepoPath = raw
		case extraRequestHeaders:
			out.RequestHeaders = raw
		case extraExecutionStatus:
			if out.ExecutionStatus, ok = decision(a, raw); !ok {
				return model.Outcome{Decision: model.Proceed}, invalidStatus(a)
			}
		}
	}
	return out, nil
}

func invalidStatus(a catalogue.Action) error {
	return &scriptError{msg: errInvalidStatus.Error() + " " + a.Name, err: errInvalidStatus}
}

// decision reads one status value: the number 1, 2 or 3, or a name of the
// action's statuses (Statuses), the bare names, and for BEFORE_TOKEN_EXPIRY
// the CREATE_TOKEN names its sample returns.
func decision(a catalogue.Action, raw json.RawMessage) (model.Decision, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || isNull(raw) {
		return 0, false
	}
	if raw[0] != '"' {
		var n json.Number
		if json.Unmarshal(raw, &n) != nil {
			return 0, false
		}
		switch n.String() {
		case "1":
			return model.Proceed, true
		case "2":
			return model.Stop, true
		case "3":
			return model.Warn, true
		}
		return 0, false
	}
	var name string
	if json.Unmarshal(raw, &name) != nil {
		return 0, false
	}
	families := []string{a.StatusFamily, ""}
	if a.Name == "BEFORE_TOKEN_EXPIRY" {
		families = append(families, tokenExpiryFamily)
	}
	for _, family := range families {
		verdict, ok := name, family == ""
		if family != "" {
			verdict, ok = strings.CutPrefix(name, family+"_")
		}
		if !ok {
			continue
		}
		if i := slices.Index([]string{"PROCEED", "STOP", "WARN"}, verdict); i >= 0 {
			return model.Decision(i + 1), true
		}
	}
	return 0, false
}

func isNull(raw json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }

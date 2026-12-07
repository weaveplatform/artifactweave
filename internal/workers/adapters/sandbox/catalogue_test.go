package sandbox

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dop251/goja"
	"github.com/evanw/esbuild/pkg/api"

	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// TestUnitTranspileTargetMatchesScriptTarget: the transpiler compiles to the
// level GET /worker/api/v1/scaffold/tsconfig tells an author's editor to
// check against (model.ScriptTarget). esbuild's targets are numbers, so each
// one the transpiler could plausibly use is named here; raising target
// without raising ScriptTarget, or the reverse, fails.
func TestUnitTranspileTargetMatchesScriptTarget(t *testing.T) {
	names := map[api.Target]string{
		api.ES2020: "ES2020", api.ES2021: "ES2021", api.ES2022: "ES2022",
		api.ES2023: "ES2023", api.ES2024: "ES2024", api.ESNext: "ESNext",
	}
	if got := names[target]; got != model.ScriptTarget {
		t.Fatalf("the transpiler targets %q, the scaffold tsconfig %q", got, model.ScriptTarget)
	}
}

// TestUnitCatalogueSamplesRunOnGoja: every action's sample code, compiled
// with its type definitions as `jf worker init` lays them out, compiles and
// runs on goja over the action's sample payload, and returns the result the
// action takes: the first status of a before-action, a message for an
// after-action, and the input back for GENERIC_EVENT.
func TestUnitCatalogueSamplesRunOnGoja(t *testing.T) {
	tr := NewTranspiler(0)
	for _, a := range catalogue.All() {
		t.Run(a.Name, func(t *testing.T) {
			p, err := tr.Compile(context.Background(), a.TypesDefinitions+"\n"+a.SampleCode)
			if err != nil {
				t.Fatalf("compile: %v", err)
			}
			var payload any
			if err := json.Unmarshal([]byte(a.SamplePayload), &payload); err != nil {
				t.Fatal(err)
			}
			got := map[string]any{}
			if err := json.Unmarshal([]byte(runWithConsole(t, p, payload)), &got); err != nil {
				t.Fatal(err)
			}
			switch a.Result {
			case catalogue.ResultStatus:
				if got["status"] != float64(1) || got["message"] == "" {
					t.Fatalf("result %v, want status 1 (%s) and a message", got, a.Statuses()[0])
				}
			case catalogue.ResultMessage:
				if msg, _ := got["message"].(string); msg == "" {
					t.Fatalf("result %v, want a message", got)
				}
			default:
				if _, ok := got["echoed"]; !ok {
					t.Fatalf("result %v, want the input echoed", got)
				}
			}
		})
	}
}

// runWithConsole is run with a console whose log discards its arguments:
// the samples log, and goja has no console of its own.
func runWithConsole(t *testing.T, p model.Program, args ...any) string {
	t.Helper()
	vm := goja.New()
	if err := vm.Set("console", map[string]any{"log": func(goja.FunctionCall) goja.Value { return goja.Undefined() }}); err != nil {
		t.Fatal(err)
	}
	exports, err := vm.RunString(string(p.JS))
	if err != nil {
		t.Fatalf("run the program: %v", err)
	}
	fn, ok := goja.AssertFunction(exports.ToObject(vm).Get("default"))
	if !ok {
		t.Fatal("the default export is not a function")
	}
	jsArgs := []goja.Value{vm.NewObject()}
	for _, a := range args {
		jsArgs = append(jsArgs, vm.ToValue(a))
	}
	res, err := fn(goja.Undefined(), jsArgs...)
	if err != nil {
		t.Fatalf("call the default export: %v", err)
	}
	promise, ok := res.Export().(*goja.Promise)
	if !ok || promise.State() != goja.PromiseStateFulfilled {
		t.Fatalf("the worker did not settle: %v", res)
	}
	out, err := json.Marshal(promise.Result().Export())
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

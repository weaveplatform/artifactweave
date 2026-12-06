package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/dop251/goja"
	"github.com/evanw/esbuild/pkg/api"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// run executes a compiled program on a fresh goja runtime the way the helper
// will: run the script, take the default property of the exports it
// evaluates to and call it with args. It returns the settled result as JSON.
// It needs only goja.New and RunProgram; the helper protocol is RT-02's.
func run(t *testing.T, p model.Program, args ...any) string {
	t.Helper()
	prog, err := goja.Compile("worker.js", string(p.JS), false)
	if err != nil {
		t.Fatalf("goja cannot parse the compiled program: %v\n%s", err, p.JS)
	}
	vm := goja.New()
	exports, err := vm.RunProgram(prog)
	if err != nil {
		t.Fatalf("run the program: %v", err)
	}
	fn, ok := goja.AssertFunction(exports.ToObject(vm).Get("default"))
	if !ok {
		t.Fatalf("the default export is not a function: %v", exports.ToObject(vm).Get("default"))
	}
	jsArgs := make([]goja.Value, len(args))
	for i, a := range args {
		jsArgs[i] = vm.ToValue(a)
	}
	res, err := fn(goja.Undefined(), jsArgs...)
	if err != nil {
		t.Fatalf("call the default export: %v", err)
	}
	if p, ok := res.Export().(*goja.Promise); ok {
		switch p.State() {
		case goja.PromiseStateFulfilled:
			res = p.Result()
		default:
			t.Fatalf("the promise is %v: %v", p.State(), p.Result())
		}
	}
	stringify, _ := goja.AssertFunction(vm.Get("JSON").ToObject(vm).Get("stringify"))
	out, err := stringify(goja.Undefined(), res)
	if err != nil {
		t.Fatalf("stringify %v: %v", res, err)
	}
	return out.String()
}

// compileErrs compiles src and returns its compile errors, failing the test
// when it compiles or fails otherwise.
func compileErrs(t *testing.T, tr *Transpiler, src string) model.CompileErrors {
	t.Helper()
	_, err := tr.Compile(context.Background(), src)
	var list model.CompileErrors
	if !errors.Is(err, model.ErrCompile) || !errors.As(err, &list) {
		t.Fatalf("Compile(%q) = %v, want ErrCompile with its CompileErrors", src, err)
	}
	return list
}

func TestUnitTranspileCompilesTypeScript(t *testing.T) {
	src := `interface Data { n: number; label?: string }
enum Kind { Plain = 1, Doubled = 2 }
type Ctx = { factor: number };

function strict(this: unknown): boolean {
  return this === undefined;
}

export default async function (context: Ctx, data: Data): Promise<object> {
  const kind: Kind = data.n > 1 ? Kind.Doubled : Kind.Plain;
  return { value: data.n * context.factor * kind, label: data.label ?? "défaut", strict: strict() };
}
`
	p, err := NewTranspiler(0).Compile(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(src))
	if p.Hash != hex.EncodeToString(sum[:]) {
		t.Errorf("Hash = %s, want the SHA-256 of the source", p.Hash)
	}
	got := run(t, p, map[string]any{"factor": 10}, map[string]any{"n": 2})
	// strict: true shows the module's strict mode survived the conversion to
	// CommonJS; in sloppy mode an unbound this is the global object.
	if want := `{"value":40,"label":"défaut","strict":true}`; got != want {
		t.Errorf("result = %s, want %s", got, want)
	}
}

func TestUnitTranspileRefusesImports(t *testing.T) {
	tr := NewTranspiler(0)
	body := "\nexport default async () => 1;\n"
	refused := map[string]string{
		"default import":           "import x from 'y';",
		"named import":             "import { a } from './types';\nlet v: a;",
		"type-only import":         "import type { T } from 'jfrog-workers';",
		"re-export":                "export * from 'z';",
		"dynamic import":           "const q = async () => await import('q');",
		"require":                  "const fs = require('fs');",
		"inline type import":       "import { type T } from 'jfrog-workers';",
		"type-only re-export":      "export type { T } from 'z';",
		"import equals require":    "import fs = require('fs');",
		"require of a variable":    "const n = 'fs';\nconst fs = require(n);",
		"import() of a variable":   "const n = 'q';\nconst q = () => import(n);",
		"import of the entry file": "import x from 'worker.ts';",
	}
	for name, imp := range refused {
		t.Run(name, func(t *testing.T) {
			list := compileErrs(t, tr, imp+body)
			if len(list) != 1 || list[0].Message != importMessage || list[0].Line == 0 {
				t.Errorf("errors = %v, want one positioned %q", list, importMessage)
			}
		})
	}
	allowed := map[string]string{
		"comment": "// import x from 'y'\n/* import type { T } from 'z' */",
		"string":  "const s = \"import type { T } from 'q'\" + `export * from 'z'`;",
		"type alias export and regular expression": "export type T = string;\n" +
			"const r = /import type x/;",
	}
	for name, src := range allowed {
		t.Run(name, func(t *testing.T) {
			if _, err := tr.Compile(context.Background(), src+body); err != nil {
				t.Errorf("Compile = %v", err)
			}
		})
	}
}

func TestUnitTranspileSourceLimit(t *testing.T) {
	tr := NewTranspiler(0)
	// A string of "é" (two bytes each) sized so the source is exactly the
	// limit in characters, and twice that in bytes.
	head, tail := `export default () => "`, `";`
	fill := model.MaxWorkerSource - utf8.RuneCountInString(head+tail)
	atLimit := head + strings.Repeat("é", fill) + tail
	if n := utf8.RuneCountInString(atLimit); n != model.MaxWorkerSource {
		t.Fatalf("source is %d characters", n)
	}
	if _, err := tr.Compile(context.Background(), atLimit); err != nil {
		t.Errorf("100,000 characters: %v", err)
	}
	overLimit := head + strings.Repeat("é", fill+1) + tail
	want := "source must be 1 to 100000 characters"
	for name, src := range map[string]string{"100,001 characters": overLimit, "empty": ""} {
		list := compileErrs(t, tr, src)
		if len(list) != 1 || list[0].Message != want {
			t.Errorf("%s: %v, want %q", name, list, want)
		}
	}
	list := compileErrs(t, NewTranspiler(10), atLimit)
	if len(list) != 1 || list[0].Message != "source must be 1 to 10 characters" {
		t.Errorf("configured limit: %v", list)
	}
}

func TestUnitTranspileCompileErrorPosition(t *testing.T) {
	// The column counts characters: "é" is two bytes, and the error is at
	// the third "é" on line 3.
	src := "// a worker\nexport default async () => {\n  let é = é é;\n};\n"
	list := compileErrs(t, NewTranspiler(0), src)
	want := model.CompileError{Line: 3, Column: 13, Message: `Expected ";" but found "é"`}
	if len(list) != 1 || list[0] != want {
		t.Errorf("errors = %#v, want %#v", list, want)
	}
}

func TestUnitTranspileRequiresDefaultExport(t *testing.T) {
	tr := NewTranspiler(0)
	for name, src := range map[string]string{
		"no export":            "const a = 1;",
		"named export only":    "export const a = 1;",
		"type default export":  "export default interface Worker { a: number }",
		"CommonJS assignments": "module.exports = { a: 1 };",
	} {
		t.Run(name, func(t *testing.T) {
			list := compileErrs(t, tr, src)
			want := model.CompileError{Message: defaultExportMessage}
			if len(list) != 1 || list[0] != want {
				t.Errorf("errors = %v, want %v", list, want)
			}
		})
	}
}

func TestUnitTranspileCacheByHash(t *testing.T) {
	tr := NewTranspiler(0)
	var builds atomic.Int32
	tr.build = func(o api.BuildOptions) api.BuildResult {
		builds.Add(1)
		return api.Build(o)
	}
	src := "export default async () => 1;"
	first, err := tr.Compile(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	first.JS[0] = '!' // a caller's change must not reach the cache
	second, err := tr.Compile(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if builds.Load() != 1 {
		t.Errorf("esbuild ran %d times, want 1", builds.Load())
	}
	first.JS[0] = second.JS[0]
	if first.Hash != second.Hash || !bytes.Equal(first.JS, second.JS) {
		t.Errorf("the cache hit returned %q, want the first program", second.JS)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tr.Compile(ctx, src); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled context: %v", err)
	}
}

func TestUnitTranspileCacheEvictsLeastRecentlyUsed(t *testing.T) {
	c := newLRU(2)
	c.add("a", []byte("A"))
	c.add("b", []byte("B"))
	c.get("a") // b is now the least recently used
	c.add("a", []byte("A2"))
	c.add("c", []byte("C"))
	if _, ok := c.get("b"); ok {
		t.Error("b survived eviction")
	}
	for hash, want := range map[string]string{"a": "A", "c": "C"} {
		if js, ok := c.get(hash); !ok || string(js) != want {
			t.Errorf("%s = %q, %v; want %q", hash, js, ok, want)
		}
	}
}

// fixtureHeader reads a fixture's "// Feature:" line and its "// Expect:"
// (a JSON value) or "// Refused:" (a compile error message) line.
var fixtureHeader = regexp.MustCompile(
	`(?m)\A// Feature: (.+)\n// (Expect|Refused): (.+)\n`,
)

type fixture struct {
	file, feature, kind, want string
}

func fixtures(t *testing.T) []fixture {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "features", "*.ts"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	out := make([]fixture, 0, len(paths))
	for _, p := range paths {
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		m := fixtureHeader.FindStringSubmatch(string(src))
		if m == nil {
			t.Fatalf("%s: no Feature and Expect or Refused header", p)
		}
		out = append(out, fixture{filepath.Base(p), m[1], m[2], m[3]})
	}
	return out
}

func TestUnitTranspileFeatureMatrix(t *testing.T) {
	tr := NewTranspiler(0)
	for _, f := range fixtures(t) {
		t.Run(f.file, func(t *testing.T) {
			src, err := os.ReadFile(filepath.Join("testdata", "features", f.file))
			if err != nil {
				t.Fatal(err)
			}
			p, err := tr.Compile(context.Background(), string(src))
			if f.kind == "Refused" {
				var list model.CompileErrors
				if !errors.As(err, &list) || len(list) != 1 || list[0].Message != f.want {
					t.Fatalf("Compile = %v, want the compile error %q", err, f.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("Compile = %v", err)
			}
			if got := run(t, p); got != f.want {
				t.Errorf("result = %s, want %s", got, f.want)
			}
		})
	}
}

// guideRow is a row of the feature table in the authoring guide:
// | Feature | Status | Fixture |.
var guideRow = regexp.MustCompile("(?m)^\\| (.+?) \\| (Supported|Refused at save)[^|]* \\| `([a-z0-9-]+\\.ts)` \\|$")

func TestUnitAuthoringGuideMatchesFeatureMatrix(t *testing.T) {
	// A Windows checkout gives the guide CRLF line endings, which the
	// row pattern's line-end anchor would not match.
	guide := strings.ReplaceAll(string(repopath.Read(t, "docs/operations/workers.md")), "\r\n", "\n")
	rows := map[string][]string{}
	for _, m := range guideRow.FindAllStringSubmatch(guide, -1) {
		rows[m[3]] = m[1:3]
	}
	for _, f := range fixtures(t) {
		row, ok := rows[f.file]
		if !ok {
			t.Errorf("%s: no row in docs/operations/workers.md", f.file)
			continue
		}
		delete(rows, f.file)
		status := map[string]string{"Expect": "Supported", "Refused": "Refused at save"}[f.kind]
		if row[0] != f.feature || row[1] != status {
			t.Errorf("%s: the guide says %q is %q, the fixture %q is %q",
				f.file, row[0], row[1], f.feature, status)
		}
	}
	for file := range rows {
		t.Errorf("docs/operations/workers.md lists %s, which is not a fixture", file)
	}
}

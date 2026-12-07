package sandbox

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"unicode/utf8"

	"github.com/evanw/esbuild/pkg/api"

	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// The [I] messages logged on issue 216: JFrog publishes neither text.
const (
	importMessage        = "imports are not allowed in worker code"
	defaultExportMessage = "worker code must export a default function"
)

// errImport is the error denyPlugin returns for every refused resolution;
// esbuild reports it with the import's position.
var errImport = errors.New(importMessage)

const (
	// cacheSize bounds the program cache. A program is about the size of its
	// source plus esbuild's helpers, because the output keeps the source's
	// UTF-8 rather than escaping it: about 100 KiB for a 100,000-character
	// ASCII source and at most about 400 KiB, four bytes a character.
	cacheSize = 256
	// sourceFile names the author's source in compile errors.
	sourceFile = "worker.ts"
	// workerNamespace holds sourceFile, so no path an author writes can
	// resolve to it.
	workerNamespace = "worker"
	// stdin is the path esbuild gives the entry, in import arguments and in
	// error locations.
	stdin = "<stdin>"
	// denyPlugin fails every module resolution except the entry's one import
	// of the author's source.
	denyPlugin = "deny-imports"
)

// entry is the module esbuild bundles. It re-exports the author's default
// export, so a source without one fails the link with an error located in
// the entry rather than in the author's source.
const entry = `export { default } from "` + sourceFile + `";`

// banner and footer wrap esbuild's CommonJS output in a function whose
// return value, and so the script's completion value, is module.exports;
// its default property is the worker function. goja has no module loader, so
// the runtime runs the script and reads the exports it evaluates to. Strict
// mode keeps the semantics of the ES module the author wrote, which esbuild
// does not add when it converts a module to CommonJS.
//
// The banner also supplies Symbol.dispose and Symbol.asyncDispose, which goja
// lacks. esbuild lowers `using` and `await using` (newer than ES2022) to
// helpers that fall back to Symbol.for("Symbol.dispose") when Symbol.dispose
// is missing, while the author's `[Symbol.dispose]()` method reads
// Symbol.dispose itself; without the banner the two disagree and the
// declaration throws "Object not disposable" at its first execution
// (using.ts). ??= leaves a goja that
// defines them alone. The runtime is fresh for every execution, so the
// assignment never outlives the program.
const (
	banner = "(function () {\n\"use strict\";\n" +
		"Symbol.dispose ??= Symbol.for(\"Symbol.dispose\");\n" +
		"Symbol.asyncDispose ??= Symbol.for(\"Symbol.asyncDispose\");\n" +
		"var module = { exports: {} }, exports = module.exports;"
	footer = "return module.exports;\n})();"
)

// target is the ECMAScript level goja runs. goja implements ES5.1 and most of
// ES2015 to ES2022 natively, including async functions, generators, class
// fields and private members, optional chaining, BigInt and regular
// expression named groups, so esbuild keeps those as written (the feature
// matrix, testdata/features, runs each on goja). ES2023 and later are lowered
// or refused by esbuild.
const target = api.ES2022

// supported marks the ES2022 features goja lacks. Each is proven by a fixture
// in testdata/features.
var supported = map[string]bool{
	// goja refuses async generator functions ("Async generators are not
	// supported yet"); esbuild lowers them to generators and promises, which
	// goja runs (async-generators.ts).
	"async-generator": false,
	// goja refuses the d flag ("Invalid flags supplied to RegExp
	// constructor"). esbuild cannot lower a flag; marking it unsupported
	// makes esbuild report it, and logOverride turns that report into a
	// compile error (regexp-match-indices.ts).
	"regexp-match-indices": false,
}

// logOverride turns three esbuild reports into compile errors. esbuild
// reports a regular expression it cannot lower at debug level and rewrites it
// to a RegExp constructor call that would throw at first execution; it warns
// about a require or import() whose argument is not a string literal, which
// it cannot resolve and therefore cannot refuse through denyPlugin.
var logOverride = map[string]api.LogLevel{
	"unsupported-regexp":         api.LogLevelError,
	"unsupported-require-call":   api.LogLevelError,
	"unsupported-dynamic-import": api.LogLevelError,
}

// importIDs are the esbuild message IDs, besides denyPlugin's, that report an
// import.
var importIDs = []string{"unsupported-require-call", "unsupported-dynamic-import"}

// tsconfig keeps every value import, even one whose bindings are used only as
// types, so denyPlugin sees it. Without it esbuild elides such an import
// before resolving it, and `import { T } from './types'` would compile.
const tsconfig = `{"compilerOptions":{"verbatimModuleSyntax":true}}`

// typeOnly finds the keyword of a type-only import or re-export, which
// esbuild elides without resolving even under verbatimModuleSyntax. A match
// is only a candidate: it may sit in a string, a comment or a regular
// expression, and esbuild decides which (see Transpiler.typeImports).
var typeOnly = regexp.MustCompile(`\b(?:import|export)\s+(type)\b`)

// Transpiler compiles worker TypeScript with esbuild into a program goja
// runs. It implements port.Compiler and is safe for concurrent use.
type Transpiler struct {
	limit int
	cache *lru
	// build is esbuild's Build; tests count the calls through it.
	build func(api.BuildOptions) api.BuildResult
}

var _ port.Compiler = (*Transpiler)(nil)

// NewTranspiler returns a Transpiler that refuses a source over limit
// characters; limit is model.MaxWorkerSource when it is zero or less.
func NewTranspiler(limit int) *Transpiler {
	if limit <= 0 {
		limit = model.MaxWorkerSource
	}
	return &Transpiler{limit: limit, cache: newLRU(cacheSize), build: api.Build}
}

// Compile validates the size of source, refuses its imports and transpiles
// it, or returns the program cached for the same source. Apart from the
// context's error, every error matches model.ErrCompile.
func (t *Transpiler) Compile(ctx context.Context, source string) (model.Program, error) {
	if err := ctx.Err(); err != nil {
		return model.Program{}, fmt.Errorf("compile worker: %w", err)
	}
	if err := model.ValidateWorkerSource(source, t.limit); err != nil {
		return model.Program{}, fmt.Errorf("compile worker: %w", err)
	}
	sum := sha256.Sum256([]byte(source))
	hash := hex.EncodeToString(sum[:])
	js, ok := t.cache.get(hash)
	if !ok {
		var err error
		if js, err = t.transpile(source); err != nil {
			return model.Program{}, err
		}
		t.cache.add(hash, js)
	}
	// A copy, so a caller that changes its program cannot change the cached
	// one every later execution runs.
	return model.Program{Hash: hash, JS: bytes.Clone(js)}, nil
}

// transpile runs esbuild over source and, when the source has a type-only
// import candidate, once more to decide it.
func (t *Transpiler) transpile(source string) ([]byte, error) {
	res := t.build(buildOptions(source))
	if len(res.Errors) > 0 {
		return nil, compileErrors(res.Errors)
	}
	if errs := t.typeImports(source); len(errs) > 0 {
		return nil, errs
	}
	return res.OutputFiles[0].Contents, nil
}

// typeImports refuses the type-only imports and re-exports of source. It
// blanks the type keyword of each candidate typeOnly finds, which turns a
// real `import type { T } from "x"` into a value import that denyPlugin
// refuses, and changes only the text of a candidate in a string, comment or
// regular expression. Blanking keeps every offset, so positions still point
// into the author's source. Errors other than denyPlugin's are ignored: a
// candidate that is not a type-only import may not parse once blanked
// (`export type T = string`), and the source itself already compiled.
func (t *Transpiler) typeImports(source string) model.CompileErrors {
	matches := typeOnly.FindAllStringSubmatchIndex(source, -1)
	if len(matches) == 0 {
		return nil
	}
	blanked := []byte(source)
	for _, m := range matches {
		copy(blanked[m[2]:m[3]], "    ")
	}
	res := t.build(buildOptions(string(blanked)))
	var errs model.CompileErrors
	for _, m := range res.Errors {
		if m.PluginName == denyPlugin {
			errs = append(errs, compileError(m, importMessage))
		}
	}
	return errs
}

// buildOptions bundles entry, which imports the author's source, to CommonJS
// at target, with denyPlugin refusing every other import.
func buildOptions(source string) api.BuildOptions {
	return api.BuildOptions{
		Stdin:       &api.StdinOptions{Contents: entry, Loader: api.LoaderJS},
		Bundle:      true,
		Write:       false,
		Format:      api.FormatCommonJS,
		Platform:    api.PlatformNeutral,
		Charset:     api.CharsetUTF8,
		Target:      target,
		Supported:   supported,
		LogLevel:    api.LogLevelSilent,
		LogOverride: logOverride,
		TsconfigRaw: tsconfig,
		Banner:      map[string]string{"js": banner},
		Footer:      map[string]string{"js": footer},
		Plugins:     []api.Plugin{denyImports(source)},
	}
}

// denyImports resolves the entry's import to source and fails every other
// resolution: a static import, an export … from, an import() or a require()
// of a string literal, and an `import x = require(…)`.
func denyImports(source string) api.Plugin {
	return api.Plugin{Name: denyPlugin, Setup: func(b api.PluginBuild) {
		b.OnResolve(
			api.OnResolveOptions{Filter: ".*"},
			func(a api.OnResolveArgs) (api.OnResolveResult, error) {
				if a.Path == sourceFile && a.Importer == stdin {
					return api.OnResolveResult{Path: sourceFile, Namespace: workerNamespace}, nil
				}
				return api.OnResolveResult{}, errImport
			},
		)
		// The appended empty export makes the source an ES module whatever it
		// holds. esbuild treats a file without import or export as CommonJS,
		// and the entry's re-export of its default would then be its
		// module.exports object, so a source without a default export would
		// compile. It follows a line break, so the author's last line comment
		// cannot swallow it, and it changes no position in the author's lines.
		module := source + "\nexport {};"
		b.OnLoad(
			api.OnLoadOptions{Filter: ".*", Namespace: workerNamespace},
			func(api.OnLoadArgs) (api.OnLoadResult, error) {
				return api.OnLoadResult{Contents: &module, Loader: api.LoaderTS}, nil
			},
		)
	}}
}

// compileErrors maps esbuild's errors to the author's source: an import to
// importMessage, an error in the entry (only its re-export of a missing
// default can fail) to defaultExportMessage, and anything else to esbuild's
// own text.
func compileErrors(msgs []api.Message) model.CompileErrors {
	errs := make(model.CompileErrors, 0, len(msgs))
	for _, m := range msgs {
		text := m.Text
		switch {
		case m.PluginName == denyPlugin || slices.Contains(importIDs, m.ID):
			text = importMessage
		case m.Location != nil && m.Location.File == stdin:
			text, m.Location = defaultExportMessage, nil
		}
		errs = append(errs, compileError(m, text))
	}
	return errs
}

// compileError places text at m's location: esbuild's 1-based line, and its
// 0-based byte column as a 1-based character column, the unit the source
// limit counts in.
func compileError(m api.Message, text string) model.CompileError {
	e := model.CompileError{Message: text}
	if loc := m.Location; loc != nil {
		col := min(max(loc.Column, 0), len(loc.LineText))
		e.Line = loc.Line
		e.Column = utf8.RuneCountInString(loc.LineText[:col]) + 1
	}
	return e
}

// lru is a bounded least-recently-used cache of compiled programs by hash.
type lru struct {
	mu    sync.Mutex
	size  int
	order *list.List // front is the most recently used
	items map[string]*list.Element
}

type lruEntry struct {
	hash string
	js   []byte
}

func newLRU(size int) *lru {
	return &lru{size: size, order: list.New(), items: map[string]*list.Element{}}
}

func (c *lru) get(hash string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[hash]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lruEntry).js, true
}

func (c *lru) add(hash string, js []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[hash]; ok {
		// A concurrent compile of the same source got here first; both
		// produced the same bytes.
		c.order.MoveToFront(el)
		return
	}
	c.items[hash] = c.order.PushFront(&lruEntry{hash: hash, js: js})
	if c.order.Len() > c.size {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.items, oldest.Value.(*lruEntry).hash)
	}
}

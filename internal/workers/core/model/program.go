package model

import (
	"errors"
	"fmt"
	"strings"
)

// ScriptTarget is the ECMAScript level worker programs are compiled to: the
// target of adapters/sandbox's esbuild transpiler, and the target, module and
// lib of the TypeScript settings GET /worker/api/v1/scaffold/tsconfig serves,
// so an author's editor checks the source against the language the runtime
// runs. It is a string because core never imports esbuild; the sandbox's
// TestUnitTranspileTargetMatchesScriptTarget holds its esbuild target to it.
const ScriptTarget = "ES2022"

// ErrCompile reports a worker source that does not compile. Every error a
// Compiler returns matches it with errors.Is, and errors.As extracts its
// CompileErrors.
var ErrCompile = errors.New("compile error")

// Program is a compiled worker.
type Program struct {
	// Hash is the lowercase hex SHA-256 of the source exactly as it was
	// passed to Compile, so a program is found again by the source that
	// produced it.
	Hash string
	// JS is a script whose completion value is the module's exports object;
	// its default property is the worker function.
	JS []byte
}

// CompileError is one reason a source does not compile. Line and Column are
// 1-based and count characters in the author's source; both are zero when the
// error belongs to the whole source rather than a position in it.
type CompileError struct {
	Line    int
	Column  int
	Message string
}

// Error returns the message, prefixed with its position when it has one.
func (e CompileError) Error() string {
	if e.Line == 0 {
		return e.Message
	}
	return fmt.Sprintf("%d:%d: %s", e.Line, e.Column, e.Message)
}

// CompileErrors is the list of reasons a source does not compile, in source
// order. It matches ErrCompile.
type CompileErrors []CompileError

// Error joins the reasons.
func (l CompileErrors) Error() string {
	msgs := make([]string, len(l))
	for i, e := range l {
		msgs[i] = e.Error()
	}
	return strings.Join(msgs, "; ")
}

// Is reports whether target is ErrCompile.
func (CompileErrors) Is(target error) bool { return target == ErrCompile }

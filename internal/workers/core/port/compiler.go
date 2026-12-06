package port

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// Compiler turns a worker's TypeScript into a program the runtime executes.
// It runs on save, so a worker that is stored will compile, and a source that
// does not compile is refused then rather than at its first execution
// (decision 0026, Compilation).
type Compiler interface {
	// Compile compiles source, the plain TypeScript (a base64: sourceCode is
	// decoded before this call). Apart from the context's error, every error
	// matches model.ErrCompile and carries a model.CompileErrors list. The
	// same source always yields the same Program.
	Compile(ctx context.Context, source string) (model.Program, error)
}

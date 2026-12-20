// Command openapi31trial converts the spec fragments to OpenAPI 3.1.0 and
// runs the trial that proves the conversion across every service: generation,
// build, tests and parity comparison in a discarded worktree (make
// openapi31-trial, make openapi31-trial-check).
//
// # Role
//
// Command, with the repository tooling under tools/: not part of the server
// binary. The conversion and the results file are
// internal/devtools/openapi31; this command drives git, go and make and
// shells out to nothing else, so it runs the same on every host.
//
// # Inputs
//
//		openapi31trial convert -src api/src [-unwrap] [-w]
//		openapi31trial run -out <file> [-generator <module@version>]... [-kin-openapi <version>]
//		openapi31trial check -out <file>
//
//	  - convert: every *.yaml under -src, the service directories and
//	    components-shared.yaml. -unwrap adds rule W1; -w writes in place.
//	  - run: the repository at HEAD. Without the flags the generators are the
//	    Makefile's OAPI_CODEGEN pin and, if different, the newest tagged release
//	    go list -m -versions reports, and the kin-openapi version is the newest
//	    tag, each resolved once at the start. With the flags exactly the
//	    versions given are used and no version list is asked for.
//	  - check: the generators and kin_openapi_newest of the results file.
//
// # Outputs
//
//   - convert: the edit counts per service and rule, and each refusal as
//     <file>:<line> <key>; the converted fragments with -w.
//   - run: the results file. For each generator, and for the minimal and the
//     unwrapped variant, it takes a git worktree of HEAD at
//     <temporary directory>/openapi31trial/wt, outside the repository, and
//     records seven criteria. H1: every
//     fragment converts. H3: make generate OAPI_CODEGEN=<generator> succeeds.
//     H2: kin-openapi loads and validates each bundled document, as the
//     server's loadEmbeddedSpec does; on failure it is repeated with the
//     recorded newest kin-openapi and recorded apart. H4: go build ./... and
//     go vet ./... H5: the tests of ./api/..., ./internal/devtools/...,
//     ./tools/..., ./internal/federation/adapters/peer/... and the named
//     spec and generated-client tests of ./internal/app/. H6:
//     specoracle.LoadOurs gives the same operations as in the repository and
//     the operation table is byte-identical. H7: each service's
//     unimplemented.gen.go declares the same methods. It also records git
//     diff --numstat of the generated code and the paths H4 and H5 name.
//   - check: exit status 1 and a diff when a rerun with the recorded versions
//     writes different results.
//
// # Invariants
//
//   - Nothing in the repository's working tree changes but the results file:
//     the conversion happens in a worktree that is removed when the run
//     ends, also on failure.
//   - One trial runs at a time on a machine: every run uses the same
//     worktree path, so the go build cache serves the packages a variant
//     did not change.
//   - A failed criterion is a result, not an error; the command fails only
//     when the trial itself cannot run.
//   - Every child process runs with GOWORK=off.
//   - A recorded failure is an identifier: H1 <file>:<line> <key>; H2
//     <service> and the first line of the validation error; H3 <service>
//     <configuration file> and download or generate; H4 the first
//     <file>:<line>; H5 <package> <TestName>, the first in package then name
//     order; H6 the first differing operation key, or operations.gen.go; H7
//     <service> <method>.
//   - A newest version is never asked for by the check, so a release
//     published after the results were committed cannot fail it.
//
// # References
//
//   - Research 43: docs/research/43-openapi-3-1-trial.md.
//   - Decision 0002:
//     docs/research/decisions/0002-spec-first-flat-crud-handwritten-item-paths.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2536
//
// # Status
//
// Implemented #2536 (OAS-01).
package main

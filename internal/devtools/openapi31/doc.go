// Package openapi31 converts the project's OpenAPI 3.0.3 spec fragments to
// OpenAPI 3.1.0 and defines the results file of the trial that runs the
// conversion, generation, build, tests and parity comparison across every
// service (OAS-01). The specs on main stay 3.0.3 (decision 0002): the trial
// converts a discarded copy.
//
// # Role
//
// devtools layer: the library behind tools/openapi31trial; never linked into
// the server binary. It imports only the standard library and
// gopkg.in/yaml.v3.
//
// # Inputs
//
//   - Convert: the bytes of one fragment under api/src, an info.yaml head or
//     a paths or components fragment, and Options.Unwrap.
//   - ReadResults: the JSON of a results file.
//
// # Outputs
//
//   - Convert: the rewritten fragment and how many times each rule fired.
//     N1: the top-level openapi: 3.0.3 becomes 3.1.0. N2: type: T beside
//     nullable: true becomes type: [T, "null"]. N3: nullable: true with no
//     type, beside a $ref, allOf, oneOf or anyOf, makes the whole schema the
//     first member of an anyOf whose second member is {type: "null"}. N4:
//     nullable: false is removed. W1, only with Options.Unwrap: an allOf with
//     one member that is a bare $ref, beside only description and extension
//     keys, becomes that $ref with the siblings kept.
//   - A RefusalError naming the line and the key, and no output, for:
//     exclusiveMinimum or exclusiveMaximum with a boolean value; nullable with
//     a value that is not true or false; nullable: true beside a type that is
//     already a list; nullable: true beside an enum; and nullable: true that
//     neither N2 nor N3 matches. Convert detects these keys and no others.
//   - Results, with WriteJSON and ReadResults: the versions a trial used and,
//     for each generator and variant, the edits per service and rule, the
//     seven criteria H1 to H7, the generated-code difference, the paths that
//     would need a hand edit and the verdict.
//
// # Invariants
//
//   - Convert is pure: no file or network access.
//   - Lines Convert does not edit keep their bytes: comments, key order,
//     quoting and line endings.
//   - Converting converted output makes no edit.
//   - A key under properties, schemas and the other maps of names is a name,
//     never a keyword; example, default, enum, const, value and extension
//     values are data and are not searched.
//   - Results holds no time, duration or absolute path, and every list is
//     sorted, so two runs on one commit write the same bytes on any machine.
//   - A failure is recorded as an identifier, never as tool output.
//
// # References
//
//   - Decision 0002:
//     docs/research/decisions/0002-spec-first-flat-crud-handwritten-item-paths.md.
//   - Research 43: docs/research/43-openapi-3-1-trial.md.
//   - The results: docs/research/evidence/openapi-3.1-trial.json.
//   - https://github.com/weaveplatform/artifactweave/issues/2536
//
// # Status
//
// Implemented #2536 (OAS-01).
//
// # Testing
//
//   - TestUnitConvert: each rule on a fixture fragment against its golden
//     output, with the edit counts, and a second conversion that changes
//     nothing; and one fixture per refused construct, by line and key.
//   - TestUnitConvertKeepsUntouchedBytes: comments, quoting, CRLF line
//     endings and a missing final newline survive.
//   - TestUnitConvertErrors: a fragment that does not parse and each layout
//     that cannot be rewritten.
//   - TestUnitConvertEdges: an empty fragment, a list, an alias, wide
//     characters, quoted flow text and comments inside a rewritten schema.
//   - TestUnitResults: the results file round trip and its refusals.
//   - TestUnitTrialResultsCommitted: the form of the committed results.
package openapi31

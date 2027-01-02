// Package gateway roots the driving adapters that own no data: the OneModel
// GraphQL gateway and, later, the web console.
//
// # Role
//
// gateway layer. A gateway package imports only module api packages, kernel
// and platform/httpkit (decision 0044, dependency rules), and declares no
// migrations (target layout, "Summary").
//
// # Inputs
//
// None: onemodel and console take the module api packages they call.
//
// # Outputs
//
// None. The target layout names no code for this directory itself (lines
// 364-366); its subpackages are onemodel (the evidence queries since P23
// and release bundles since P24, the other subgraphs in P25 and P26) and
// console (P39).
//
// # References
//
//   - Context map: the gateway is not one of its thirteen rows; the target
//     layout's module status table gives its phases.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//   - Plan:
//     docs/implementation/plan.md#p23-evidence-and-provenance,
//     #p24-lifecycle-and-release-bundles-v2,
//     #p25-apptrust-and-policy-governance,
//     #p26-security-scanning-and-intelligence, #p39-web-console.
//
// # Status
//
// Placeholder: implemented by P39. onemodel has served the evidence
// queries since P23 (#2778) and the release bundle queries since P24
// (#2859).
package gateway

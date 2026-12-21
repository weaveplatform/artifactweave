// Package gateway will root the driving adapters that own no data: the
// OneModel GraphQL gateway and the web console.
//
// # Role
//
// gateway layer. A gateway package imports only module api packages, kernel
// and platform/httpkit (decision 0044, dependency rules), and declares no
// migrations (target layout, lines 37-39).
//
// # Inputs
//
// None yet. Planned: the module api packages that onemodel and console call.
//
// # Outputs
//
// None yet. The target layout names no code for this directory itself (lines
// 364-366); its subpackages are onemodel (P26, with the P23 to P25
// subgraphs) and console (P39).
//
// # References
//
//   - Context map: the gateway is not one of its thirteen rows; the target
//     layout's module status table gives its phases (line 99).
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", lines 99 and 364-366.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//   - Plan:
//     docs/implementation/plan.md#p23-evidence-and-provenance,
//     #p24-lifecycle-and-release-bundles-v2,
//     #p25-apptrust-and-policy-governance,
//     #p26-security-scanning-and-intelligence, #p39-web-console.
//   - Consumer rows: docs/implementation/capability-inventory/consumers.json,
//     whose gaps' owners this Status lists.
//
// # Status
//
// Placeholder: implemented by P23, P24, P25, P26, P39.
package gateway

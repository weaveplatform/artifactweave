// Package lifecycleproof compares the stages and the lifecycle that a running
// server holds with the ones the Terraform lifecycle reference configured.
//
// # Role
//
// devtools layer: the covered engine behind tools/lifecycleproof. It reads the
// server over HTTP and the repository's own files; it changes neither.
//
// # Inputs
//
// The step; the reference's fixture output, as terraform output -json prints
// it; a private state file that carries the spare stage's times from the first
// revision to the second; the server's base URL and an administrator's access
// token. The import plan takes the fixture and the plan on the imported state, as
// terraform show -json prints it. The inventory takes the repository root alone.
//
// # Outputs
//
// Run, ImportPlan and Inventory return the first difference they find. Errors hold names,
// paths, statuses and times, never the token or a response body.
//
// # Invariants
//
// Every expected stage, category and order comes from the fixture, so the
// reference cannot change without its proof. The one thing the package knows
// itself is what the reference does not configure: PROD is the release stage,
// the global lifecycle keeps its default, and the pinned jfrog/project provider
// does not import five attributes of a project.
//
// # References
//
// ADR 0013; ADR 0030; docs/research/47-release-lifecycle.md; issue 2838;
// test/terraform/run.sh.
//
// # Status
//
// Implemented for the lifecycle reference, which the Terraform provider
// conformance job runs against the pinned provider.
package lifecycleproof

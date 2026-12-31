// Command lifecycleproof exposes the Terraform lifecycle reference's checker.
//
// # Role
//
// Thin developer command over internal/devtools/lifecycleproof, invoked by
// test/terraform/run.sh; not part of the public server or release CLI.
//
// # Inputs
//
// A step (revision-1, revision-2, revision-3 or destroyed), the reference's
// fixture output and a private state file as arguments, with the server's URL
// and the access token in TF_VAR_url and TF_VAR_access_token, as Terraform
// takes them. The step inventory takes the repository root instead and reads
// no environment.
//
// # Outputs
//
// Exit status 2 for usage, 1 for a failed step and 0 for success, which prints
// "lifecycleproof: <step> ok". Neither prints the token.
//
// # References
//
// ADR 0013; ADR 0030; issue 2838; internal/devtools/lifecycleproof.
//
// # Status
//
// Implemented for the lifecycle reference.
package main

// Command imagefixture launches the release image for the Terraform scenarios.
//
// # Role
//
// The shell driver owns the Docker client and its lifetime. The forwarder
// checks socket ownership using the server's host process ID.
//
// # Inputs
//
// A private work directory, public loopback port, local TERRAFORM_IMAGE and
// optional TERRAFORM_FIXTURE_ORIGINS. PID resolution takes the launcher's PID.
//
// # Outputs
//
// A private server configuration, an empty data directory and a container
// name for inspection and cleanup. The pid command prints a positive host PID.
//
// # References
//
// Decision 0030, test/terraform/README.md and issue 2360.
//
// # Status
//
// SEC-08 serves verified loopback HTTPS to the federation fixture and checks its
// provider readbacks, signed exchanges, and cleanup on all three members.
// Its verifier rejects an untrusted member before sending credentials or recording a result.
// Implemented for the P18 release-image Terraform scenarios.
package main

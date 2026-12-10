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
// Implemented for the P18 release-image Terraform scenarios.
package main

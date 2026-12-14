// Command goversion preserves the module's Go minimum during dependency refreshes.
//
// # Role
//
// The Go dependency refresh workflow runs this command before updating modules.
//
// # Inputs
//
// The installed stable Go version and the current go.mod directive.
//
// # Outputs
//
// The selected Go minimum in go.mod and a summary of the selection.
//
// # References
//
// docs/testing/dependency-maintenance.md.
//
// # Status
//
// Implemented in P18 (issue 2455).
package main

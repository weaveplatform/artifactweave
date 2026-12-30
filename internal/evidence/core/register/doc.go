// Package register derives what the server names an evidence by: the slug
// and category of its predicate type, its id, and the paths of its
// document and attachments below a repository's evidence folder.
//
// # Role
//
// evidence module, core layer. It is the code form of the register in
// research 46, "Artifactweave choices": every later reader and writer of
// evidence takes these rules from here, so a document stored by one is
// found by the others.
//
// # Inputs
//
// A statement's predicateType, the subject's path and SHA-256, the
// document's SHA-256 and upload time, and an attachment's SHA-256 and name.
//
// # Outputs
//
// Slug and Category; ID; Folder, FileName and AttachmentPath. All are pure
// functions.
//
// # Invariants
//
//   - A slug holds only a-z, 0-9 and "-", is never empty and is at most 64
//     characters, so it is safe as the start of a file name.
//   - An id is the SHA-256 of "<repository>:<document path>": two documents
//     never share one, and the same document copied to another repository
//     gets another.
//   - An attachment's path holds its whole SHA-256, so a path names one
//     content: a file already at the path is the same attachment.
//   - An attachment's name is reduced to its last path segment before it
//     is used in a path.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "Storage and generated
//     evidence", "Signed document" and "Artifactweave choices".
//   - https://github.com/weaveplatform/artifactweave/issues/2767
//
// # Status
//
// P23 EVD-01 (#2767): the rules for evidence about a file.
//
// # Testing
//
// register_test.go: TestUnitSlug and TestUnitCategory, the documented and
// captured values and the general rule's edges; TestUnitID;
// TestUnitPaths, the folder, the two file name forms and the attachment
// path.
package register

// Package metered records logical blob operations on one storage tier.
//
// # Role
//
// The platform wraps each configured store outside any mirror. Replication
// and repair therefore contribute no extra operations.
//
// # Inputs
//
// Wrap takes a blob.Store, the runtime's meter provider and the hot or cold
// tier name. A missing store stays absent.
//
// # Outputs
//
// The returned store preserves signing, part sizing and collection deletion
// exactly when the backend implements them. The operations counter reports
// ok, not_found or error for begin_upload, resume_upload, commit, open,
// stat, exists, delete and walk. The duration histogram uses seconds.
// Bytes written count accepted Append bytes, even on short writes and
// resumed uploads. Bytes read count the bytes returned before Close.
//
// # References
//
// Decisions 0015, 0016 and 0028 in docs/research/decisions.
//
// # Status
//
// Implemented in P18. The filesystem wrapper runs the blobtest contract.
package metered

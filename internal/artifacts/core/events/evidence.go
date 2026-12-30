package events

import (
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
)

// IsEvidenceFile reports whether it is a file of the evidence folder the
// server keeps to itself. Every repository that stores items reserves the
// folder, a local or federated one in its own items and a remote one in
// its cache, so the path decides without the repository's configuration.
func IsEvidenceFile(it model.Item) bool {
	return !it.Folder && api.IsEvidencePath(it.FullPath())
}

// EmitEvidenceFile stages api.EvidenceFileChanged for the evidence file at
// path of repository, in ctx's transaction. The event names the file and
// not what happened to it: its one consumer reads the file's present
// state, so a repeated or late event still leaves the index right.
func EmitEvidenceFile(ctx context.Context, s Store, repository, path string, at time.Time) error {
	return Emit(ctx, s, api.EvidenceFileChanged, Key("evidence_file", repository, path), at,
		api.EvidenceFileEvent{Repository: repository, Path: path})
}

// EmitEvidenceChange is EmitEvidenceFile for a change of the evidence file
// it that reached the item service as an ordinary write, delete or
// property change. One a federated member made publishes nothing: the file
// carries the sender's verdict, and a record rebuilt from it here would
// show that verdict as this member's own, which each member must decide
// for itself (P23 decision 72). LIFE-02 (#2784) indexes such a file once
// it is judged.
func EmitEvidenceChange(ctx context.Context, s Store, it model.Item, at time.Time) error {
	if IsRemote(ctx) {
		return nil
	}
	return EmitEvidenceFile(ctx, s, it.RepoKey, it.FullPath(), at)
}

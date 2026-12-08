package api

import "github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"

// The replication before-actions (HOOK-12). Single push replication, which
// the federation module runs, asks them through the same Gate before it
// changes a target. Their statuses are the bare PROCEED, STOP and WARN.
const (
	// ActionBeforeDirectoryReplication runs before a push creates a folder
	// on its target.
	ActionBeforeDirectoryReplication = "BEFORE_DIRECTORY_REPLICATION"
	// ActionBeforeFileReplication runs before a push sends a file whose
	// content the target lacks.
	ActionBeforeFileReplication = "BEFORE_FILE_REPLICATION"
	// ActionBeforePropertyReplication runs before a push replaces an item's
	// properties on its target.
	ActionBeforePropertyReplication = "BEFORE_PROPERTY_REPLICATION"
	// ActionBeforeDeleteReplication runs before a push deletes a file from
	// its target.
	ActionBeforeDeleteReplication = "BEFORE_DELETE_REPLICATION"
	// ActionBeforeStatisticsReplication runs before statistics are
	// replicated. Statistics replication is refused at admission, so no
	// site asks it yet; P37 owns its producer.
	ActionBeforeStatisticsReplication = "BEFORE_STATISTICS_REPLICATION"
)

// ReplicationMetadata is a replication payload's metadata: the source item
// and the class of its repository.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (workers code samples, 7.x)
type ReplicationMetadata struct {
	RepoPath GateRepoPath `json:"repoPath"`
	RepoType int          `json:"repoType"`
}

// ReplicationTargetInfo names where a replication sends the item.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (workers code samples, 7.x)
type ReplicationTargetInfo struct {
	// InstanceURL is the target instance's URL: the configured repository
	// URL without its repository key, user information, query or fragment
	// [I]. JFrog's sample shows a bare host name.
	InstanceURL string `json:"instanceUrl"`
	// RepoKey is the target repository's key.
	RepoKey string `json:"repoKey"`
}

// ReplicationPayload is the input of every replication before-action
// (JFrog's Before*ReplicationRequest, workers code samples [D]): the five
// share one shape, so a property replication carries no properties and a
// statistics replication no counts.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (workers code samples, 7.x)
type ReplicationPayload struct {
	Metadata    ReplicationMetadata   `json:"metadata"`
	UserContext GateUserContext       `json:"userContext"`
	TargetInfo  ReplicationTargetInfo `json:"targetInfo"`
}

// GateClass returns repo.Local: only a local repository pushes
// (federation's model.DirectionFor), so a FILTER_REPO worker's anyLocal
// selects every pushed item.
func (ReplicationPayload) GateClass() repo.Class { return repo.Local }

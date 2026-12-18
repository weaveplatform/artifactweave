package model

import "time"

// ArchivedProject identifies the original repository's project at publication.
// An empty pair identifies a repository that had no project.
type ArchivedProject struct {
	Key         string
	Incarnation string
}

// Valid reports whether the project key and lifetime are both present or both empty.
func (p ArchivedProject) Valid() bool {
	return (p.Key == "") == (p.Incarnation == "")
}

// ArchivedItem is the record an archived item leaves behind: its full
// metadata, so a restore recreates it and AQL over archives can search it.
type ArchivedItem struct {
	ID             int64
	Namespace      string
	Item           Item
	Properties     Properties
	Stats          ItemStats
	PackageType    string
	PackageName    string
	PackageVersion string
	PolicyKey      string
	ExecutionID    int64
	ArchivedAt     time.Time
	ExpiresAt      time.Time
	ColdBlobSHA256 string
	Project        *ArchivedProject // nil when historical provenance is unknown
	// ManifestName is the Smart Archiving manifest name the package archive
	// search shows and the package restore takes. One record of each archived
	// version carries it, unique within the namespace; the others leave it empty.
	ManifestName string
}

// Expired reports whether the record is due for purging.
func (a ArchivedItem) Expired(now time.Time) bool {
	return !a.ExpiresAt.IsZero() && a.ExpiresAt.Before(now)
}

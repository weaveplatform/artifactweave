package model

import (
	"reflect"
	"time"
)

// CleanupTarget names a release bundle or a build a policy may delete, with
// the project that owns the name. An empty ProjectKey is the default project.
type CleanupTarget struct {
	Name       string `json:"name"`
	ProjectKey string `json:"project_key,omitempty"`
}

// CleanupSubject is one release bundle version or one build run that a policy
// of that item type lists and removes. It is stored whole in its cleanup entry
// and has no numeric identity of its own: Revision detects a replaced subject.
// The fields carry no JSON names because the SQL totals read Subject.Bytes.
type CleanupSubject struct {
	ItemType   CleanupItemType
	ProjectKey string // "" when none
	// Repository is where the subject is stored: a release bundle's storing
	// repository or a build's build-info repository. Never empty.
	Repository string
	// Name and Version are a bundle's name and version, or a build's name and
	// number.
	Name, Version string
	// Created is what createdBeforeInDays compares.
	Created time.Time
	// Revision changes whenever the subject does.
	Revision string
	// Stages are a release bundle's stages of completed promotions.
	Stages []string
	// InBundle marks a build from which a live release bundle v2 version was made.
	InBundle bool
	// Files and Bytes are what removing the subject frees; 0 when unknown.
	Files, Bytes int64
	// Kept is set by Remove: the paths the removal left in place.
	Kept []string
}

// sameCleanupSubject compares two stored subjects as one intent. Remove sets
// Kept on the entry it advances, so Kept is not part of the intent. Created
// compares as an instant: a stored copy loses the monotonic reading and may
// come back in another location.
func sameCleanupSubject(a, b *CleanupSubject) bool {
	if a == nil || b == nil {
		return a == b
	}
	left, right := *a, *b
	if !left.Created.Equal(right.Created) {
		return false
	}
	left.Kept, right.Kept = nil, nil
	left.Created, right.Created = time.Time{}, time.Time{}
	return reflect.DeepEqual(left, right)
}

package item

import (
	"fmt"
	"path"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
)

// TransferRefusal is what a copy or move with Transfer.CanOverwritePath
// refused, which its caller answers as an error even though the other items
// were transferred.
type TransferRefusal int

const (
	// NothingRefused is the zero TransferRefusal. Items may still have
	// failed for another reason, which the report's messages give.
	NothingRefused TransferRefusal = iota
	// ItemRefused is a file the target's patterns reject, or an item whose
	// replacement needs a delete right the caller lacks.
	ItemRefused
	// FolderRejected is a folder whose own path the target's patterns
	// reject, left out with everything below it.
	FolderRejected
)

// patternRefusal is the message of a path the target's patterns reject.
func patternRefusal(key, dst string) string {
	return fmt.Sprintf("The repository '%s' rejected the resolution of artifact in path '%s' "+
		"due to a conflict with its include/exclude patterns.", key, dst)
}

// rejectFolder refuses the folder st plans when the target's patterns
// reject its own path. No write of a folder asks a format, so the patterns
// are asked here, and only for a copy or move through the API: a promotion
// writes folders it was not asked for.
func (t Transfer) rejectFolder(st *step) string {
	if t.CanOverwritePath == nil || repo.PatternsOf(t.To.Repo).AcceptsRequest(st.dst, true) {
		return ""
	}
	st.refused = FolderRejected
	return patternRefusal(t.To.Repo.Key, st.dst)
}

// rejectFile is the message for the file st plans at dst, which refused
// keeps out of the target.
func (t Transfer) rejectFile(st *step, dst string, refused *format.RejectionError) string {
	if t.CanOverwritePath != nil && refused.Patterns {
		st.refused = ItemRefused
		return patternRefusal(t.To.Repo.Key, dst)
	}
	return fmt.Sprintf("Cannot transfer %s:%s to %s:%s: %s",
		t.From.Repo.Key, st.src.FullPath(), t.To.Repo.Key, dst, refused.Message)
}

// keepExisting refuses st, which lands on an item of its own kind, when the
// caller may not replace that item. A folder counts as replaced only for a
// copy or move through the API, whatever either folder holds.
func (t Transfer) keepExisting(st *step) string {
	switch {
	case t.CanOverwritePath != nil:
		if t.CanOverwritePath(st.dst) {
			return ""
		}
		st.refused = ItemRefused
	case st.src.Folder || t.CanOverwrite:
		return ""
	}
	// A copy's or move's refusal is not a deploy's: Artifactory's mover
	// words it so, naming no user (7.x's reports in RTFACT-27202 and
	// RTFACT-29286; 6.20's BaseRepoPathMover.canMove).
	return fmt.Sprintf("User doesn't have permissions to override '%s:%s'. "+
		"Needs delete permissions.", t.To.Repo.Key, st.dst)
}

// fail reports st as an item that did not go, because of problem.
func (res *TransferResult) fail(t Transfer, st step, problem string) {
	res.Failed++
	res.Messages = append(res.Messages, Message{LevelError, problem})
	if st.refused == NothingRefused {
		return
	}
	// The last refusal decides the answer, as JFrog 7.184.0's does.
	res.Refused = st.refused
	if st.refused == FolderRejected {
		res.Messages = append(res.Messages, Message{LevelError, fmt.Sprintf(
			"Cannot create/override the path '%s:%s'. Skipping this path and all its children.",
			t.To.Repo.Key, st.dst)})
	}
}

// withhold keeps note of st, which does not go, when the copy or move came
// through the API: a promoted file may refuse the whole request although
// something else refuses that file already (protectSource, protectTarget).
// Folders are withheld before what is below them.
func (res *TransferResult) withhold(t Transfer, st step) {
	if t.CanOverwritePath == nil || st.dst == "" {
		return
	}
	st.kept = st.kept || !t.CanOverwritePath(st.dst) || below(res.closed, st.dst)
	switch {
	case !st.src.Folder:
		res.held = append(res.held, st)
	case st.kept:
		if res.closed == nil {
			res.closed = map[string]bool{}
		}
		res.closed[st.dst] = true
	}
}

// withoutHollow returns steps without the folders that only refused items
// lie below: JFrog 7.184.0 creates no folder whose whole content it
// refused, though it does create one that is empty at the source.
func withoutHollow(steps []step, refused []model.Item) []step {
	if len(refused) == 0 {
		return steps
	}
	above, holds := map[string]bool{}, map[string]bool{}
	for _, it := range refused {
		for dir := path.Dir(it.FullPath()); dir != "."; dir = path.Dir(dir) {
			above[dir] = true
		}
	}
	out := make([]step, 0, len(steps))
	// Children come after their folder, so backwards a folder is reached
	// once everything kept below it is known.
	for _, st := range slices.Backward(steps) {
		full := st.src.FullPath()
		if st.src.Folder && above[full] && !holds[full] {
			continue
		}
		holds[path.Dir(full)] = true
		out = append(out, st)
	}
	slices.Reverse(out)
	return out
}

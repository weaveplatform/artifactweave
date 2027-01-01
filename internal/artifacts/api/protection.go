package api

import "context"

// Protection names the release bundle version whose promotion placed a
// file, or found it at its target with the same content.
type Protection struct{ Repository, Path, BundleName, BundleVersion string }

// cancelPrefix is what JFrog writes before the sentence when it refuses a
// write.
const cancelPrefix = "org.artifactory.exception.CancelException: "

// ProtectedError refuses a change to a promoted file. Error is JFrog's
// text (captured on JFrog 7.184.0), the one place the sentence is written.
type ProtectedError struct {
	Protection
	// Deploy is a write over the file, whose text carries the exception
	// prefix.
	Deploy bool
	// Context is what JFrog writes before the sentence when the request
	// named something other than the file: the folder of a delete, or the
	// source and target of a copy or move. Empty for the file itself.
	Context string
}

func (e *ProtectedError) Error() string {
	text := "The artifact " + e.Repository + "/" + e.Path + " is protected by Release Bundle v2 " +
		e.BundleName + ":" + e.BundleVersion + " and cannot be deleted directly. Delete that promotion."
	if e.Deploy {
		text = cancelPrefix + text
	}
	return e.Context + text
}

// Undeploy returns e as the refusal of a delete of the folder at path of
// repository, "" for its root, which holds the protected file.
func (e *ProtectedError) Undeploy(repository, path string) *ProtectedError {
	out := *e
	out.Context = "Undeploy of path: '" + repository + "/" + path + "' was canceled: "
	return &out
}

// Transfer returns e as the refusal of the copy or move (verb) of from to
// to, both "<repository>/<path>", that did not name the protected file as
// its source.
func (e *ProtectedError) Transfer(verb, from, to string) *ProtectedError {
	out := *e
	out.Context = "Failed to " + verb + " from src=" + from + " to target=/" + to + ": "
	return &out
}

// ItemProtector says whether a file is one a live promotion of a release
// bundle v2 version holds. The item service asks it inside the transaction
// that removes or replaces the file, so an implementation reads through
// the transaction in ctx and does no network I/O. The releases module
// implements it; nil protects nothing.
type ItemProtector interface {
	// Protected reports the protection of the file repository/path.
	Protected(ctx context.Context, repository, path string) (Protection, bool, error)
	// ProtectedBelow reports the first protected file at or below folder,
	// in path order; "" is the repository's root.
	ProtectedBelow(ctx context.Context, repository, folder string) (Protection, bool, error)
}

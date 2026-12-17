package source

// HardFailure is a remote repository with hardFail set failing to reach its
// upstream for a file, by a connection failure or a timeout, with no
// expired copy in its cache to fall back on. 7.161.26 turns that into an
// exception rather than an unfound resource
// (RemoteRepoBase.handleGenericException), which no download walk catches:
// ArtifactoryVirtualDownloadStrategy.processStandard stops on it instead of
// passing over the member, and RepoFilter.doDownload answers it 500.
//
// Err is the failure itself, so a check for the upstream's error still
// finds it; Repo and Path are the remote's key and the file's path in it,
// which the message names.
type HardFailure struct {
	Repo, Path string
	Err        error
}

// Error is the exception's message, which 7.x's 500 carries after "Could
// not process download request: ".
func (e *HardFailure) Error() string {
	return e.Repo + ": Error in getting information for '" + e.Path + "'."
}

func (e *HardFailure) Unwrap() error { return e.Err }

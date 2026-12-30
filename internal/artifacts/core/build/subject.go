package build

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// secondsDigits is the most digits a start time in seconds has: JFrog's
// example of a build_timestamp has ten, and a time in milliseconds has had
// thirteen since 2001.
const secondsDigits = 10

// startedAt returns the test a run's start time must pass to be the run a
// build_timestamp names: any run for an empty one, a run started in that
// second for up to ten digits, and at that millisecond for more [I]. JFrog
// documents the member as "numeric only" with a ten-digit example, while a
// run's identity has milliseconds.
func startedAt(started string) (func(time.Time) bool, error) {
	if started == "" {
		return func(time.Time) bool { return true }, nil
	}
	for _, c := range started {
		if c < '0' || c > '9' {
			return nil, fmt.Errorf("build: started %q is not digits: %w", started, kernel.ErrInvalid)
		}
	}
	n, err := strconv.ParseInt(started, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("build: started %q is out of range: %w", started, kernel.ErrInvalid)
	}
	if len(started) <= secondsDigits {
		return func(t time.Time) bool { return t.Unix() == n }, nil
	}
	return func(t time.Time) bool { return t.UnixMilli() == n }, nil
}

// DocumentOf returns the repository and path of the stored document of one
// run of a build: the most recently started run with the number that
// started names (startedAt) and whose document readable accepts.
//
// The number is compared as published; Latest is no alias here. A run the
// caller may not read is passed over exactly as one that does not exist,
// so the answer for both is kernel.ErrNotFound; a started that is not
// digits is kernel.ErrInvalid.
func (s *Service) DocumentOf(
	ctx context.Context, projectKey, name, number, started string, readable func(repoKey, path string) bool,
) (repoKey, path string, err error) {
	match, err := startedAt(started)
	if err != nil {
		return "", "", err
	}
	projectKey = ProjectKey(projectKey)
	// Newest first, so the first that qualifies is the latest.
	all, err := s.runs(ctx, projectKey, name)
	if err != nil {
		return "", "", err
	}
	repoKey = model.BuildInfoRepo(projectKey)
	for _, r := range all {
		if r.Number != number || !match(r.Started) {
			continue
		}
		if p := documentPath(r); readable(repoKey, p) {
			return repoKey, p, nil
		}
	}
	return "", "", fmt.Errorf("build: run %s/%s: %w", name, number, kernel.ErrNotFound)
}

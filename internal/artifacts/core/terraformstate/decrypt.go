package terraformstate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	tfbe "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// ErrUndecrypted reports a decryption that left states sealed.
var ErrUndecrypted = errors.New("terraformstate: states left sealed")

// DecryptReport is what Decrypt did.
type DecryptReport struct {
	// Decrypted counts the states now stored plain.
	Decrypted int
	// Failed lists the states that stay sealed, by repository and path,
	// each with why.
	Failed []string
}

// maxReported bounds the states a failed decryption names in its error,
// which the work queue keeps and logs; each is logged on its own as well.
const maxReported = 10

// RegisterWork registers with q the decryption a repository owes once its
// encryptStates is turned off (tfbe.KindDecrypt). Call it before q.Run.
func (s *Service) RegisterWork(q *work.Queue) error {
	if err := q.Handle(tfbe.KindDecrypt, s.decryptWork); err != nil {
		return fmt.Errorf("terraformstate: register %s: %w", tfbe.KindDecrypt, err)
	}
	return nil
}

// decryptWork runs a queued decryption. A repository that is gone, is no
// longer a Terraform backend one, or has encryptStates on again owes
// nothing. One that left states sealed fails, so the queue retries it and,
// once its retries run out, parks it until the next state write asks again
// (WriteState).
func (s *Service) decryptWork(ctx context.Context, it work.WorkItem) error {
	c, err := s.store().Repos().Get(ctx, it.Key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("terraformstate: repository %s: %w", it.Key, err)
	case !tfbe.Serves(c.PackageType) || c.Class != repo.Local || tfbe.Encrypts(c):
		return nil
	}
	rep, err := s.Decrypt(ctx, c)
	if err != nil {
		return err
	}
	if len(rep.Failed) == 0 {
		return nil
	}
	failed, more := rep.Failed, ""
	if n := len(failed) - maxReported; n > 0 {
		failed, more = failed[:maxReported], fmt.Sprintf("; and %d more", n)
	}
	return fmt.Errorf("%w in %s: %s%s", ErrUndecrypted, c.Key, strings.Join(failed, "; "), more)
}

// Decrypt stores every sealed state of c plain, as 7.x does once
// encryptStates is turned off (decision 0041, "encryptStates"). Each state
// is its own change, keeping its path, times and properties, so a state
// that fails stays sealed and readable, and is logged and reported while
// the rest go on. It stops, reporting what it did, once c's encryptStates
// is on again. Only a store failure outside one state's change is an
// error.
func (s *Service) Decrypt(ctx context.Context, c repo.Config) (DecryptReport, error) {
	var rep DecryptReport
	hits, err := s.store().Items().Search(ctx, &aql.Query{Criteria: aql.And{
		aql.RepoSet{Refs: []aql.RepoRef{{Key: c.Key}}},
		&aql.FieldCriterion{Field: aql.FieldType, Op: aql.OpEq, Text: "file"},
		&aql.FieldCriterion{Field: aql.FieldPath, Op: aql.OpMatch, Text: tfbe.Root + "/*"},
	}}, aql.Options{})
	if err != nil {
		return rep, fmt.Errorf("terraformstate: states of %s: %w", c.Key, err)
	}
	stillOff := func(ctx context.Context) (bool, error) {
		cur, err := s.store().Repos().Get(ctx, c.Key)
		if err != nil {
			return false, fmt.Errorf("terraformstate: repository %s: %w", c.Key, err)
		}
		return !tfbe.Encrypts(cur), nil
	}
	for _, h := range hits {
		f, ok := tfbe.FileOf(h.Item)
		if !ok {
			continue
		}
		if off, err := stillOff(ctx); err != nil || !off {
			return rep, err
		}
		done, err := s.decrypt(ctx, c, f.Workspace, h.Item, stillOff)
		if err != nil {
			p := c.Key + "/" + h.Item.FullPath()
			s.log().WarnContext(ctx, "terraform state left sealed after encryptStates was turned off",
				"repository", c.Key, "path", h.Item.FullPath(), "error", err)
			rep.Failed = append(rep.Failed, p+": "+err.Error())
			continue
		}
		if done {
			rep.Decrypted++
		}
	}
	return rep, nil
}

// decrypt stores it, a state of workspace ws, plain when it is sealed, and
// reports whether it did.
func (s *Service) decrypt(
	ctx context.Context,
	c repo.Config,
	ws string,
	it model.Item,
	still func(context.Context) (bool, error),
) (bool, error) {
	stored, err := tfbe.ReadStored(ctx, s.Items.Blobs, it.Actual.SHA256)
	if err != nil {
		return false, err //nolint:wrapcheck // the format names it
	}
	if !crypt.IsSealed(stored) {
		return false, nil
	}
	plain, err := tfbe.Open(s.Keys, c.Key, ws, stored)
	if err != nil {
		return false, err //nolint:wrapcheck // the format names it
	}
	return s.replace(ctx, c, ws, it, plain, still)
}

func (s *Service) log() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}

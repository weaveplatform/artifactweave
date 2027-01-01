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

// ErrUnencrypted reports an encryption that left states plain.
var ErrUnencrypted = errors.New("terraformstate: states left plain")

// DecryptReport is what Decrypt did.
type DecryptReport struct {
	// Decrypted counts the states now stored plain.
	Decrypted int
	// Failed lists the states that stay sealed, by repository and path,
	// each with why.
	Failed []string
}

// EncryptReport is what Encrypt did.
type EncryptReport struct {
	// Encrypted counts the states now stored sealed.
	Encrypted int
	// Failed lists the states that stay plain, by repository and path,
	// each with why.
	Failed []string
}

// maxReported bounds the states failed work names in its error, which the
// work queue keeps and logs; each is logged on its own as well.
const maxReported = 10

// RegisterWork registers with q the decryption a repository owes once its
// encryptStates is turned off (tfbe.KindDecrypt), and the encryption it
// owes once it is turned on (tfbe.KindEncrypt). Call it before q.Run.
func (s *Service) RegisterWork(q *work.Queue) error {
	for kind, handle := range map[string]func(context.Context, work.WorkItem) error{
		tfbe.KindDecrypt: s.decryptWork,
		tfbe.KindEncrypt: s.encryptWork,
	} {
		if err := q.Handle(kind, handle); err != nil {
			return fmt.Errorf("terraformstate: register %s: %w", kind, err)
		}
	}
	return nil
}

// decryptWork runs a queued decryption, and encryptWork a queued
// encryption. One that left states as they were fails, so the queue
// retries it and, once its retries run out, parks it until the next state
// write asks again (WriteState).
func (s *Service) decryptWork(ctx context.Context, it work.WorkItem) error {
	c, owes, err := s.owing(ctx, it.Key, false)
	if err != nil || !owes {
		return err
	}
	rep, err := s.Decrypt(ctx, c)
	if err != nil {
		return err
	}
	return leftOver(ErrUndecrypted, c, rep.Failed)
}

func (s *Service) encryptWork(ctx context.Context, it work.WorkItem) error {
	c, owes, err := s.owing(ctx, it.Key, true)
	if err != nil || !owes {
		return err
	}
	rep, err := s.Encrypt(ctx, c)
	if err != nil {
		return err
	}
	return leftOver(ErrUnencrypted, c, rep.Failed)
}

// owing returns the repository key, and whether its states still have to
// be made sealed, or plain. A repository that is gone, is no longer a
// Terraform backend one, or has encryptStates the other way again owes
// nothing.
func (s *Service) owing(ctx context.Context, key string, sealed bool) (repo.Config, bool, error) {
	c, err := s.store().Repos().Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return repo.Config{}, false, nil
	case err != nil:
		return repo.Config{}, false, fmt.Errorf("terraformstate: repository %s: %w", key, err)
	}
	return c, tfbe.Serves(c.PackageType) && c.Class == repo.Local && tfbe.Encrypts(c) == sealed, nil
}

// leftOver is the failure of work that left the states failed of c as they
// were; nil when it left none.
func leftOver(as error, c repo.Config, failed []string) error {
	if len(failed) == 0 {
		return nil
	}
	more := ""
	if n := len(failed) - maxReported; n > 0 {
		failed, more = failed[:maxReported], fmt.Sprintf("; and %d more", n)
	}
	return fmt.Errorf("%w in %s: %s%s", as, c.Key, strings.Join(failed, "; "), more)
}

// Decrypt stores every sealed state of c plain, as 7.x does once
// encryptStates is turned off (decision 0041, "encryptStates"). Each state
// is its own change, keeping its path, times and properties, so a state
// that fails stays sealed and readable, and is logged and reported while
// the rest go on. It stops, reporting what it did, once c's encryptStates
// is on again. Only a store failure outside one state's change is an
// error.
func (s *Service) Decrypt(ctx context.Context, c repo.Config) (DecryptReport, error) {
	n, failed, err := s.convert(ctx, c, false)
	return DecryptReport{Decrypted: n, Failed: failed}, err
}

// Encrypt stores every plain state of c sealed, its earlier versions too,
// as captured on JFrog 7.184.0 once encryptStates is turned on. It works
// as Decrypt does, and stops once c's encryptStates is off again.
func (s *Service) Encrypt(ctx context.Context, c repo.Config) (EncryptReport, error) {
	n, failed, err := s.convert(ctx, c, true)
	return EncryptReport{Encrypted: n, Failed: failed}, err
}

// maxPasses bounds how often one run lists a repository's states again
// (settle).
const maxPasses = 5

// errBusy is a repository whose states changed during every pass of a run.
var errBusy = errors.New("terraformstate: the states changed during every pass")

// settle runs pass, which lists a repository's states and changes them, until
// a pass finds nothing left to do. A state write moves the current state to a
// name that the listing before it does not hold, so one pass may miss it and
// report success. errBusy when maxPasses were not enough.
func settle(pass func() (moved bool, err error)) error {
	for range maxPasses {
		if moved, err := pass(); err != nil || !moved {
			return err
		}
	}
	return errBusy
}

// listed returns the items that hold c's states now.
func (s *Service) listed(ctx context.Context, c repo.Config) ([]aql.Hit, error) {
	hits, err := s.store().Items().Search(ctx, &aql.Query{Criteria: aql.And{
		aql.RepoSet{Refs: []aql.RepoRef{{Key: c.Key}}},
		&aql.FieldCriterion{Field: aql.FieldType, Op: aql.OpEq, Text: "file"},
		&aql.FieldCriterion{Field: aql.FieldPath, Op: aql.OpMatch, Text: tfbe.Root + "/*"},
	}}, aql.Options{})
	if err != nil {
		return nil, fmt.Errorf("terraformstate: states of %s: %w", c.Key, err)
	}
	return hits, nil
}

// convert stores every state of c sealed, or plain, and returns how many it
// changed and those it could not.
func (s *Service) convert(ctx context.Context, c repo.Config, sealed bool) (int, []string, error) {
	var (
		changed int
		failed  []string
	)
	// A state that failed is not tried again in this run: the queue does that.
	gaveUp := map[string]bool{}
	still := func(ctx context.Context) (bool, error) {
		cur, err := s.store().Repos().Get(ctx, c.Key)
		if err != nil {
			return false, fmt.Errorf("terraformstate: repository %s: %w", c.Key, err)
		}
		return tfbe.Encrypts(cur) == sealed, nil
	}
	err := settle(func() (bool, error) {
		hits, err := s.listed(ctx, c)
		if err != nil {
			return false, err
		}
		moved := false
		for _, h := range hits {
			f, ok := tfbe.FileOf(h.Item)
			known := h.Item.FullPath() + " " + h.Item.Actual.SHA256
			if !ok || gaveUp[known] {
				continue
			}
			if ok, err := still(ctx); err != nil || !ok {
				return false, err
			}
			did, err := s.convertOne(ctx, c, f.Workspace, h.Item, sealed, still)
			if err != nil {
				message := "terraform state left sealed after encryptStates was turned off"
				if sealed {
					message = "terraform state left plain after encryptStates was turned on"
				}
				s.log().WarnContext(ctx, message,
					"repository", c.Key, "path", h.Item.FullPath(), "error", err)
				gaveUp[known] = true
				failed = append(failed, c.Key+"/"+h.Item.FullPath()+": "+err.Error())
				continue
			}
			if did == replaced {
				changed++
			}
			moved = moved || did != untouched
		}
		return moved, nil
	})
	if errors.Is(err, errBusy) {
		return changed, append(failed, c.Key+": "+err.Error()), nil
	}
	return changed, failed, err
}

// convertOne stores it, a state of workspace ws, sealed or plain unless it
// is so already, and reports what it did.
func (s *Service) convertOne(
	ctx context.Context,
	c repo.Config,
	ws string,
	it model.Item,
	sealed bool,
	still func(context.Context) (bool, error),
) (replacement, error) {
	stored, err := tfbe.ReadStored(ctx, s.Items.Blobs, it.Actual.SHA256)
	if err != nil {
		return untouched, err //nolint:wrapcheck // the format names it
	}
	if crypt.IsSealed(stored) == sealed {
		return untouched, nil
	}
	turn := tfbe.Open
	if sealed {
		turn = tfbe.Seal
	}
	content, err := turn(s.Keys, c.Key, ws, stored)
	if err != nil {
		return untouched, err //nolint:wrapcheck // the format names it
	}
	return s.replace(ctx, c, ws, it, content, still)
}

func (s *Service) log() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}

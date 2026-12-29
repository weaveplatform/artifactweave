package artifactshttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/keymaterial"
)

// The operations under /api/v2/repositories/{repoName}/keyPairs. The seven
// writes are repository updates that change primaryKeyPairRef and
// secondaryKeyPairRef alone, so they live beside
// UpdateRepositoryConfiguration and share its path (storeUpdate), not beside
// the access module's key pair operations. Texts and statuses research 46
// ("Repository key pairs") did not capture are [I].

// keyPairSlot is one of the two references a repository's configuration
// holds to a signing key pair.
type keyPairSlot struct {
	// name is the slot in the answers' texts, field its configuration field.
	name, field string
	ref         func(repo.Config) string
}

var (
	primarySlot = keyPairSlot{
		name: "primary", field: "primaryKeyPairRef",
		ref: func(c repo.Config) string { return c.PrimaryKeyPairRef },
	}
	secondarySlot = keyPairSlot{
		name: "secondary", field: "secondaryKeyPairRef",
		ref: func(c repo.Config) string { return c.SecondaryKeyPairRef },
	}
)

// unset is the 404 for a repository that names no pair in slot.
func (slot keyPairSlot) unset(key string) error {
	return apierror.New(http.StatusNotFound,
		fmt.Sprintf("Repository '%s' has no %s key pair", key, slot.name))
}

// keyPairPatch is the update of a repository's configuration, as an update
// body would send it, that a key pair operation makes to stored, or the
// operation's refusal.
type keyPairPatch func(stored repo.Config) (map[string]json.RawMessage, error)

// clearField is the update body's null, which resets a field to its default.
var clearField = json.RawMessage("null")

// updateKeyPairs applies patch to the repository key as
// UpdateRepositoryConfiguration applies the same body: one transaction reads
// the configuration under the authority lock every repository update takes,
// merges patch and stores the result, so no concurrent update is lost.
// missing is the status of a repository that does not exist.
//
// Only administrators may, and the refusal comes before the repository is
// looked up: existingRepositoryPermission would admit a project's manager
// and tell the caller which repositories exist.
func (s ArtifactoryAPI) updateKeyPairs(ctx context.Context, key string, missing int, patch keyPairPatch) error {
	if err := httpkit.AdminOnly(ctx); err != nil {
		return err //nolint:wrapcheck // the kernel's refusal, already wrapped
	}
	_, err := gatedRepositoryMutation(ctx, s, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, s.changeKeyPairs(ctx, key, missing, patch)
	})
	return err
}

func (s ArtifactoryAPI) changeKeyPairs(ctx context.Context, key string, missing int, patch keyPairPatch) error {
	// Again, now with the caller's current rights.
	if err := httpkit.AdminOnly(ctx); err != nil {
		return err //nolint:wrapcheck // the kernel's refusal, already wrapped
	}
	// An administrator's token narrowed to some content updates no
	// repository. The zero repository asks that without naming one.
	if err := repositoryPermission(ctx, repo.Config{}, accessapi.RepositoryUpdate); err != nil {
		return err
	}
	st, err := s.content()
	if err != nil {
		return err
	}
	stored, err := st.Repos().Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return apierror.New(missing, fmt.Sprintf("Repository '%s' does not exist", key))
	case err != nil:
		return s.InternalError(ctx, "get repository", err)
	}
	fields, err := patch(stored)
	if err != nil {
		return err
	}
	updated, err := repos.Merge(stored, fields)
	if err != nil {
		return fmt.Errorf("repositories: %w", err)
	}
	return s.storeUpdate(ctx, st, stored, updated, false)
}

// setKeyPair names the pair in body in slot and returns the confirmation.
func (s ArtifactoryAPI) setKeyPair(ctx context.Context, key string, slot keyPairSlot, body *string) (string, error) {
	var name string
	err := s.updateKeyPairs(ctx, key, http.StatusBadRequest,
		func(repo.Config) (map[string]json.RawMessage, error) {
			var err error
			if name, err = keyPairName(body); err != nil {
				return nil, err
			}
			ref, err := json.Marshal(name)
			if err != nil {
				return nil, fmt.Errorf("encode key pair name: %w", err)
			}
			return map[string]json.RawMessage{slot.field: ref}, nil
		})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Key Pair '%s' of repo '%s' was set as %s.", name, key, slot.name), nil
}

// keyPairName is the pair a setter's body names, without the white space
// around it: curl --data-binary @file sends the file's last newline. A body
// that is a private key, posted here in place of the key pair API, is
// refused without repeating it, which the refusal of an unknown pair would.
func keyPairName(body *string) (string, error) {
	var name string
	if body != nil {
		name = strings.TrimSpace(*body)
	}
	switch {
	case name == "":
		return "", httpkit.BadRequestf("A key pair name is required")
	case strings.Contains(name, "PRIVATE KEY") || strings.ContainsFunc(name, unicode.IsControl):
		return "", httpkit.BadRequestf("The request body is not a key pair name")
	}
	return name, nil
}

// clearKeyPair clears slot, which must name a pair.
func (s ArtifactoryAPI) clearKeyPair(ctx context.Context, key string, slot keyPairSlot) error {
	return s.updateKeyPairs(ctx, key, http.StatusNotFound,
		func(stored repo.Config) (map[string]json.RawMessage, error) {
			if slot.ref(stored) == "" {
				return nil, slot.unset(key)
			}
			return map[string]json.RawMessage{slot.field: clearField}, nil
		})
}

// SetRepositoryKey names the repository's primary key pair, as SetPrimaryKey
// does.
func (s ArtifactoryAPI) SetRepositoryKey(
	ctx context.Context,
	req artgen.SetRepositoryKeyRequestObject,
) (artgen.SetRepositoryKeyResponseObject, error) {
	text, err := s.setKeyPair(ctx, req.RepoName, primarySlot, req.Body)
	if err != nil {
		return nil, err
	}
	return artgen.SetRepositoryKey200TextResponse(text), nil
}

// SetPrimaryKey names the pair the repository signs with.
func (s ArtifactoryAPI) SetPrimaryKey(
	ctx context.Context,
	req artgen.SetPrimaryKeyRequestObject,
) (artgen.SetPrimaryKeyResponseObject, error) {
	text, err := s.setKeyPair(ctx, req.RepoName, primarySlot, req.Body)
	if err != nil {
		return nil, err
	}
	return artgen.SetPrimaryKey200TextResponse(text), nil
}

// SetSecondaryKey names the pair staged for the next rotation. Nothing signs
// with it, but the formats that publish or verify with both references use
// it at once.
func (s ArtifactoryAPI) SetSecondaryKey(
	ctx context.Context,
	req artgen.SetSecondaryKeyRequestObject,
) (artgen.SetSecondaryKeyResponseObject, error) {
	text, err := s.setKeyPair(ctx, req.RepoName, secondarySlot, req.Body)
	if err != nil {
		return nil, err
	}
	return artgen.SetSecondaryKey200TextResponse(text), nil
}

// PromoteSecondaryKey makes the secondary pair the primary one and clears
// the secondary, in one update, so no reader finds the repository without a
// pair.
func (s ArtifactoryAPI) PromoteSecondaryKey(
	ctx context.Context,
	req artgen.PromoteSecondaryKeyRequestObject,
) (artgen.PromoteSecondaryKeyResponseObject, error) {
	key := req.RepoName
	err := s.updateKeyPairs(ctx, key, http.StatusNotFound,
		func(stored repo.Config) (map[string]json.RawMessage, error) {
			if stored.SecondaryKeyPairRef == "" {
				return nil, httpkit.BadRequestf("Repository '%s' has no secondary key pair to promote", key)
			}
			ref, err := json.Marshal(stored.SecondaryKeyPairRef)
			if err != nil {
				return nil, fmt.Errorf("encode key pair name: %w", err)
			}
			return map[string]json.RawMessage{
				primarySlot.field: ref, secondarySlot.field: clearField,
			}, nil
		})
	if err != nil {
		return nil, err
	}
	return artgen.PromoteSecondaryKey200TextResponse(
		fmt.Sprintf("Secondary Key Pair of repo '%s' promoted.", key),
	), nil
}

// DeletePrimaryKey clears the primary reference; the pair itself stays.
func (s ArtifactoryAPI) DeletePrimaryKey(
	ctx context.Context,
	req artgen.DeletePrimaryKeyRequestObject,
) (artgen.DeletePrimaryKeyResponseObject, error) {
	if err := s.clearKeyPair(ctx, req.RepoName, primarySlot); err != nil {
		return nil, err
	}
	return artgen.DeletePrimaryKey200TextResponse(
		fmt.Sprintf("Primary Key Pair of repo '%s' deleted successfully.", req.RepoName),
	), nil
}

// DeleteSecondaryKey clears the secondary reference; the pair itself stays.
func (s ArtifactoryAPI) DeleteSecondaryKey(
	ctx context.Context,
	req artgen.DeleteSecondaryKeyRequestObject,
) (artgen.DeleteSecondaryKeyResponseObject, error) {
	if err := s.clearKeyPair(ctx, req.RepoName, secondarySlot); err != nil {
		return nil, err
	}
	return artgen.DeleteSecondaryKey200TextResponse(
		fmt.Sprintf("Secondary Key Pair of repo '%s' deleted successfully.", req.RepoName),
	), nil
}

// DeleteRepositoryKey clears each reference that names the pair, both when
// one pair is primary and secondary; the pair itself stays.
func (s ArtifactoryAPI) DeleteRepositoryKey(
	ctx context.Context,
	req artgen.DeleteRepositoryKeyRequestObject,
) (artgen.DeleteRepositoryKeyResponseObject, error) {
	key, name := req.RepoName, req.KeyName
	err := s.updateKeyPairs(ctx, key, http.StatusNotFound,
		func(stored repo.Config) (map[string]json.RawMessage, error) {
			fields := map[string]json.RawMessage{}
			for _, slot := range []keyPairSlot{primarySlot, secondarySlot} {
				if name != "" && slot.ref(stored) == name {
					fields[slot.field] = clearField
				}
			}
			if len(fields) == 0 {
				return nil, apierror.New(http.StatusNotFound,
					fmt.Sprintf("Key pair '%s' is not assigned to repository '%s'", name, key))
			}
			return fields, nil
		})
	if err != nil {
		return nil, err
	}
	return artgen.DeleteRepositoryKey200TextResponse(
		fmt.Sprintf("Key Pair '%s' of repo '%s' deleted successfully.", name, key),
	), nil
}

// DownloadPrimaryKey returns the public half of the primary pair
// (repositoryPublicKey).
func (s ArtifactoryAPI) DownloadPrimaryKey(
	ctx context.Context,
	req artgen.DownloadPrimaryKeyRequestObject,
) (artgen.DownloadPrimaryKeyResponseObject, error) {
	public, err := s.repositoryPublicKey(ctx, req.RepoName, primarySlot)
	if err != nil {
		return nil, err
	}
	return artgen.DownloadPrimaryKey200TextResponse(public), nil
}

// DownloadSecondaryPublicKey returns the public half of the secondary pair
// (repositoryPublicKey).
func (s ArtifactoryAPI) DownloadSecondaryPublicKey(
	ctx context.Context,
	req artgen.DownloadSecondaryPublicKeyRequestObject,
) (artgen.DownloadSecondaryPublicKeyResponseObject, error) {
	public, err := s.repositoryPublicKey(ctx, req.RepoName, secondarySlot)
	if err != nil {
		return nil, err
	}
	return artgen.DownloadSecondaryPublicKey200TextResponse(public), nil
}

// repositoryPublicKey is the public half of the pair the repository key names
// in slot, for a caller with Read on the repository. A repository naming none
// answers 404, even where its metadata is signed with the instance GPG key:
// that key is not the repository's (getGpgPublicKey serves it).
func (s ArtifactoryAPI) repositoryPublicKey(ctx context.Context, key string, slot keyPairSlot) (string, error) {
	st, err := s.content()
	if err != nil {
		return "", err
	}
	c, err := s.readableRepository(ctx, st, key)
	if err != nil {
		return "", err
	}
	ref := slot.ref(c)
	if ref == "" {
		return "", slot.unset(key)
	}
	k, err := s.cfg.Access.Keys.Keypair(ctx, ref)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		// Deleted since the configuration was read, which cleared the slot.
		return "", slot.unset(key)
	case err != nil:
		return "", s.InternalError(ctx, "get key pair", err)
	case k.PublicKey == "":
		// The instance GPG pair, when a repository names it, is stored one
		// half at a time.
		return "", apierror.New(http.StatusNotFound, fmt.Sprintf("Key pair '%s' has no public key", ref))
	}
	// Older versions stored private material in the public field.
	if err := keymaterial.CheckPublic(string(k.Type), k.PublicKey); err != nil {
		return "", s.InternalError(ctx, "download key pair public material", err)
	}
	return k.PublicKey, nil
}

// readableRepository is the configuration of the repository key for a caller
// with Read on it: on a virtual repository, on one of its members (Admits).
// Any other caller gets one refusal whether or not the repository exists;
// only an administrator is told that it does not.
func (s ArtifactoryAPI) readableRepository(ctx context.Context, st Store, key string) (repo.Config, error) {
	p, err := httpkit.Principal(ctx)
	if err != nil {
		return repo.Config{}, err //nolint:wrapcheck // the kernel's refusal
	}
	d, _ := accessapi.DeciderFrom(ctx)
	acc, err := itemkit.AccessFor(ctx, s.cfg.Access.Authorizer, p, d)
	if err != nil {
		return repo.Config{}, s.InternalError(ctx, "repository read rights", err)
	}
	c, err := st.Repos().Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		// An administrator's token narrowed to some content is one only
		// where that content is.
		if p.Admin && acc.Folder(repo.Config{Key: key}, "", accessapi.ActionRead) {
			return repo.Config{}, itemkit.NotFoundRepo(key)
		}
		return repo.Config{}, httpkit.Denied(p)
	case err != nil:
		return repo.Config{}, s.InternalError(ctx, "get repository", err)
	}
	ok, err := acc.Admits(ctx, st.Repos(), c, "")
	switch {
	case err != nil:
		return repo.Config{}, s.InternalError(ctx, "read gate", err)
	case !ok:
		return repo.Config{}, httpkit.Denied(p)
	}
	return c, nil
}

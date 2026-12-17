package configuration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/configuration/core/system"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// cloneBases are the stored base URL scalars a clone must not keep: the
// signed pairing token carries this instance's base URL (decision 0021,
// "Pairing"), and federatedRepoUrlBase names its federated members.
var cloneBases = []struct {
	kind  configdoc.ConfigKind
	field string
}{
	{configdoc.ConfigURLBase, configdoc.URLBaseField},
	{configdoc.ConfigFederatedRepoURLBase, configdoc.FederatedRepoURLBaseField},
}

// StoredBaseURLs returns the descriptor names of the base URL scalars the
// store holds, urlBase and federatedRepoUrlBase in that order, so that
// `artifactweave instance clone` can require --base-url before it changes
// anything.
func StoredBaseURLs(ctx context.Context, configs configdoc.ConfigStore) ([]string, error) {
	var stored []string
	for _, b := range cloneBases {
		_, ok, err := configdoc.StoredScalar(ctx, configs, b.kind, b.field)
		if err != nil {
			return nil, fmt.Errorf("clone: %w", err)
		}
		if ok {
			stored = append(stored, b.field)
		}
	}
	return stored, nil
}

// PrepareClone is the configuration module's clone hook, in the transaction
// ctx carries: each base URL scalar the store holds is set to c.BaseURL,
// checked as a descriptor write checks it, so the clone never advertises
// the original's address. A scalar the store does not hold stays unset, and
// the installation's base_url goes on standing in for it. The document is
// rewritten in place rather than through a descriptor patch, which needs an
// administrator's request.
func PrepareClone(ctx context.Context, configs configdoc.ConfigStore, cdnHosts []string, c instance.Clone, r *instance.CloneReport) error {
	base := strings.TrimSpace(c.BaseURL)
	var written int64
	for _, b := range cloneBases {
		doc, err := configs.Get(ctx, b.kind, configdoc.BaseURLKey)
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("clone: %s: %w", b.field, err)
		}
		if base == "" {
			return fmt.Errorf("clone: %s is stored: %w", b.field, kernel.ErrInvalid)
		}
		if err := system.CheckBaseURL(b.field, base, cdnHosts); err != nil {
			return fmt.Errorf("clone: --base-url: %w", err)
		}
		fields := map[string]any{}
		if err := json.Unmarshal(doc.Document, &fields); err != nil {
			return fmt.Errorf("clone: stored %s: %w", b.field, err)
		}
		fields[b.field] = base
		if doc.Document, err = json.Marshal(fields); err != nil {
			return fmt.Errorf("clone: %s: %w", b.field, err)
		}
		if err := configs.Put(ctx, doc); err != nil {
			return fmt.Errorf("clone: write %s: %w", b.field, err)
		}
		written++
	}
	r.Count(instance.CloneChanged, "stored base URLs set to --base-url", written)
	return nil
}

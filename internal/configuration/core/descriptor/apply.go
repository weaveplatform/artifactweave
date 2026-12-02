package descriptor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
	"github.com/weaveplatform/artifactweave/internal/configuration/core/system"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

type repoOp struct {
	name         string
	shouldCreate bool
	cfg          repo.Config
	// shouldReindex is an update that owes the repository a reindex
	// (Repositories.OwesReindex), queued in the patch's transaction.
	shouldReindex bool
}

type configOp struct {
	name         string
	shouldDelete bool
	doc          configdoc.ConfigDocument
}

// Apply checks the whole patch against the current state that d reads,
// then, unless dryRun, writes it in one transaction of d.Tx, so a patch with
// one bad entry, or one whose last write fails, changes nothing. Entries
// that would not change are left alone, which makes applying the same
// descriptor twice a no-op the second time; the result names what was, or
// with dryRun would be, created, updated, deleted and left alone. An
// anonymous access setting that was never written counts as off. A patch the
// checks refuse answers an error matching ErrInvalid; a failed write is
// wrapped as "apply configuration: %w". A repository the patch deletes is
// removed as Repositories.Remove removes it, by ctx's principal, or by no
// one when ctx carries none.
func Apply(
	ctx context.Context,
	d Deps,
	p *Patch,
	now time.Time,
	dryRun bool,
) (configapi.Result, error) {
	if d.Projects == nil {
		return applyPlan(ctx, d, p, now, dryRun)
	}
	var result configapi.Result
	err := d.Tx.Tx(ctx, func(ctx context.Context) error {
		if err := d.Projects.Guard(ctx); err != nil {
			return fmt.Errorf("guard configuration authority: %w", err)
		}
		var err error
		result, err = applyPlan(ctx, d, p, now, dryRun)
		return err
	})
	return result, err //nolint:wrapcheck // preserve the descriptor's authored errors
}

func applyPlan(ctx context.Context, d Deps, p *Patch, now time.Time, dryRun bool) (configapi.Result, error) {
	res := configapi.Result{Changes: p.Changes, DryRun: dryRun}
	deletes, writes, repositories, err := planRepos(ctx, d.Repositories, d.Settings.EdgeRole, p.Repos, &res)
	if err != nil {
		return res, err
	}
	configs, err := planConfigs(ctx, d, p.Configs, repositories, now, &res)
	if err != nil {
		return res, err
	}
	if err := planAnonymous(ctx, d, p, &res); err != nil {
		return res, err
	}
	if err := planSecurity(ctx, d, p, &res); err != nil {
		return res, err
	}
	if err := planLDAP(ctx, d, p, &res); err != nil {
		return res, err
	}
	if err := planLDAPGroups(ctx, d, p, &res); err != nil {
		return res, err
	}
	if err := planStorage(ctx, d, p, now, &res); err != nil {
		return res, err
	}
	// After every section is planned, so the check sees the state the whole
	// patch leaves, and before the dry run returns, so a dry run refuses it too.
	if err := checkXMLIDs(ctx, d, configs); err != nil {
		return res, err
	}
	if dryRun {
		return res, nil
	}
	// A repository the patch deletes is trashed as deleted by the caller of
	// PATCH /api/system/configuration; config apply and the bootstrap
	// descriptor run outside a request and name no one.
	by := ""
	if p, ok := kernel.FromContext(ctx); ok {
		by = p.Name
	}
	err = d.Tx.Tx(ctx, func(ctx context.Context) error {
		for _, key := range deletes {
			if _, _, err := d.Repositories.Remove(ctx, key, by); err != nil {
				return err //nolint:wrapcheck // names the repository
			}
		}
		for _, op := range writes {
			write := d.Repositories.Update
			if op.shouldCreate {
				write = d.Repositories.Create
			}
			if err := write(ctx, op.cfg); err != nil {
				return fmt.Errorf("%s: %w", op.name, err)
			}
			if op.shouldReindex {
				// The runtime's queue polls the store, so the reindex runs
				// whether or not a server applied the patch.
				if err := d.Repositories.RequestReindex(ctx, op.cfg.Key, by, now); err != nil {
					return fmt.Errorf("%s: queue its reindex: %w", op.name, err)
				}
			}
		}
		if err := ensureEdgeUploads(ctx, d.Repositories, d.Settings.EdgeRole, len(deletes)+len(writes)); err != nil {
			return err
		}
		for _, op := range configs {
			if op.shouldDelete {
				err = d.Configs.Delete(ctx, op.doc.Kind, op.doc.Key)
			} else {
				err = d.Configs.Put(ctx, op.doc)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", op.name, err)
			}
		}
		if err := applySecurity(ctx, d, p); err != nil {
			return err
		}
		if err := applyLDAP(ctx, d, p); err != nil {
			return err
		}
		if err := applyLDAPGroups(ctx, d, p); err != nil {
			return err
		}
		if err := applyStorage(ctx, d, p, now); err != nil {
			return err
		}
		// Write whenever requested: another admin may have changed the setting
		// after the planning read and before this transaction began.
		if p.AnonymousAccess != nil {
			if err := d.AnonymousAccess.SetEnabled(ctx, *p.AnonymousAccess); err != nil {
				return fmt.Errorf("security.anonAccessEnabled: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return res, fmt.Errorf("apply configuration: %w", err)
	}
	return res, nil
}

// planAnonymous records whether the patch changes the anonymous access
// switch. A setting that was never written counts as off.
func planAnonymous(ctx context.Context, d Deps, p *Patch, res *configapi.Result) error {
	if p.AnonymousAccess == nil {
		return nil
	}
	current, err := d.AnonymousAccess.Enabled(ctx)
	if errors.Is(err, kernel.ErrNotFound) {
		current, err = false, nil
	}
	if err != nil {
		return fmt.Errorf("read security.anonAccessEnabled: %w", err)
	}
	if current != *p.AnonymousAccess {
		res.Updated = append(res.Updated, "security.anonAccessEnabled")
	} else {
		res.Unchanged = append(res.Unchanged, "security.anonAccessEnabled")
	}
	return nil
}

// planRepos works out the repository changes against the state the patch
// leaves behind: a virtual repository may list members created by the same
// patch, and a member it deletes is dropped from a virtual repository the
// patch updates (repos.CheckMembers) as from every other (Remove). On an
// edge a delete of artifactory-edge-uploads answers 403.
func planRepos(
	ctx context.Context,
	repos artifactsapi.Repositories,
	edge bool,
	changes []RepoChange,
	res *configapi.Result,
) ([]string, []repoOp, map[string]bool, error) {
	existing, err := repos.List(ctx, artifactsapi.RepoFilter{})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("list repositories: %w", err)
	}
	stored := map[string]repo.Config{}
	for _, c := range existing {
		stored[c.Key] = c
	}
	final := map[string]repo.Config{}
	maps.Copy(final, stored)
	var deletes []string
	for _, c := range changes {
		name := c.Section + "." + c.Key
		if !c.Delete {
			continue
		}
		cur, ok := stored[c.Key]
		switch {
		case edge && strings.EqualFold(c.Key, artifactsapi.EdgeUploadsRepository):
			// 7.161.26 EdgeUploadReposConfigInterceptor.java:86-88.
			return nil, nil, nil, apierror.New(http.StatusForbidden, artifactsapi.MsgEdgeUploadsDelete)
		case repos.Protected(c.Key):
			return nil, nil, nil, fmt.Errorf(
				"%w: %s: this repository cannot be deleted",
				ErrInvalid,
				name,
			)
		case !ok:
			res.Unchanged = append(res.Unchanged, name)
			continue
		case cur.Class != c.Class:
			return nil, nil, nil, fmt.Errorf(
				"%w: %s: %s is a %s repository",
				ErrInvalid,
				name,
				c.Key,
				cur.Class,
			)
		}
		deletes = append(deletes, c.Key)
		delete(final, c.Key)
		res.Deleted = append(res.Deleted, name)
	}
	var writes []repoOp
	for _, c := range changes {
		if c.Delete {
			continue
		}
		name := c.Section + "." + c.Key
		op, changed, err := planRepo(repos, c, stored, final, func(c *repo.Config) error {
			return repos.CheckEnvironments(ctx, c)
		})
		if err != nil {
			return nil, nil, nil, entryError(name, err)
		}
		switch {
		case !changed:
			res.Unchanged = append(res.Unchanged, name)
		case op.shouldCreate:
			res.Created = append(res.Created, name)
		default:
			res.Updated = append(res.Updated, name)
		}
		if changed {
			op.name = name
			writes = append(writes, op)
			final[op.cfg.Key] = op.cfg
		}
	}
	known := make([]repo.Config, 0, len(final))
	for _, c := range final {
		known = append(known, c)
	}
	for i := range writes {
		op := &writes[i]
		var before *repo.Config
		if cur, ok := stored[op.cfg.Key]; ok && !op.shouldCreate {
			before = &cur
		}
		// A member the patch deletes and the update still lists was stored
		// before, so it is dropped from the update rather than refused, as
		// 7.x's RepoConfigReferencesInterceptor drops it.
		if err := repos.CheckMembers(&op.cfg, before, known); err != nil {
			return nil, nil, nil, entryError(op.name, err)
		}
		if err := repos.CheckKeypairs(ctx, op.cfg); err != nil {
			return nil, nil, nil, entryError(op.name, err)
		}
	}
	keys := make(map[string]bool, len(final))
	for key := range final {
		keys[key] = true
	}
	return deletes, writes, keys, nil
}

// planRepo plans one entry. environments validates the planned environments
// and rewrites them to their stored spelling before the comparison with the
// stored configuration, so a descriptor spelling "dev" for DEV is unchanged
// on the second apply.
func planRepo(
	repos artifactsapi.Repositories,
	c RepoChange,
	stored, final map[string]repo.Config,
	environments func(*repo.Config) error,
) (repoOp, bool, error) {
	if cur, ok := stored[c.Key]; ok {
		// Merge consumes its patch, so it gets a copy.
		updated, err := repos.Merge(cur, maps.Clone(c.Fields))
		if err != nil {
			return repoOp{}, false, err //nolint:wrapcheck // named by entryError
		}
		if err := environments(&updated); err != nil {
			return repoOp{}, false, err
		}
		same, err := sameJSON(cur, updated)
		return repoOp{cfg: updated, shouldReindex: repos.OwesReindex(cur, updated)}, !same, err
	}
	fields := map[string]json.RawMessage{}
	for k, v := range c.Fields {
		// A null on a new repository is its default anyway.
		if !artifactsapi.IsNull(v) {
			fields[k] = v
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return repoOp{}, false, fmt.Errorf("encode repository: %w", err)
	}
	var cfg repo.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return repoOp{}, false, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	all := make([]repo.Config, 0, len(final))
	for _, f := range final {
		all = append(all, f)
	}
	if cfg, err = repos.PrepareCreate(cfg, all); err != nil {
		return repoOp{}, false, err //nolint:wrapcheck // named by entryError
	}
	if err := environments(&cfg); err != nil {
		return repoOp{}, false, err
	}
	return repoOp{shouldCreate: true, cfg: cfg}, true, nil
}

// ensureEdgeUploads creates artifactory-edge-uploads, inside the patch's
// transaction, when the patch saves repositories (saved is how many) on an
// edge and left no repository under its key, as an edge's every repository
// save does (7.161.26 EdgeUploadReposConfigInterceptor.java:76-82). A
// repository of another kind under the key is kept, as at start.
func ensureEdgeUploads(ctx context.Context, repos artifactsapi.Repositories, edge bool, saved int) error {
	if !edge || saved == 0 {
		return nil
	}
	_, err := repos.Get(ctx, artifactsapi.EdgeUploadsRepository)
	if !errors.Is(err, kernel.ErrNotFound) {
		return err //nolint:wrapcheck // the read names itself; nil when present
	}
	// A conflict is a key taken in another case, kept as at start.
	if err := repos.Create(ctx, artifactsapi.EdgeUploads()); err != nil && !errors.Is(err, kernel.ErrConflict) {
		return fmt.Errorf("%s: %w", artifactsapi.EdgeUploadsRepository, err)
	}
	return nil
}

func sameJSON(a, b any) (bool, error) {
	ja, err := json.Marshal(a)
	if err != nil {
		return false, fmt.Errorf("encode: %w", err)
	}
	jb, err := json.Marshal(b)
	if err != nil {
		return false, fmt.Errorf("encode: %w", err)
	}
	return bytes.Equal(ja, jb), nil
}

// entryError names the entry in a validation error, keeping it an
// ErrInvalid so every entry point answers 400. Errors that are not about the
// configuration pass through.
func entryError(name string, err error) error {
	var ae *apierror.Error
	switch {
	case errors.As(err, &ae) && ae.Status < 500:
		return fmt.Errorf("%w: %s: %s", ErrInvalid, name, ae.Message)
	case errors.Is(err, ErrInvalid):
		return fmt.Errorf("%s: %w", name, err)
	default:
		return err
	}
}

func planConfigs(
	ctx context.Context,
	d Deps,
	changes []ConfigChange,
	repositories map[string]bool,
	now time.Time,
	res *configapi.Result,
) ([]configOp, error) {
	var ops []configOp
	for _, c := range changes {
		name := c.Section + "." + c.Key
		if singleton(c) {
			name = c.Section
		}
		cur, err := d.Configs.Get(ctx, c.Kind, c.Key)
		found := err == nil
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if c.Delete {
			if !found {
				res.Unchanged = append(res.Unchanged, name)
				continue
			}
			res.Deleted = append(res.Deleted, name)
			ops = append(ops, configOp{name: name, shouldDelete: true, doc: cur})
			continue
		}
		doc, secrets, err := mergeConfig(cur, found, c)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if err := validateConfig(d.Layouts, c.Kind, c.Key, doc); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if err := validateWebServer(d, c.Kind, doc); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if err := validateQuota(d, c.Kind, doc); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if c.Kind == configdoc.ConfigBackup {
			if err := checkBackupRepositories(c, doc, repositories); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
		enabled, sameEnabled := true, true
		// Both default to enabled (MailServerType, BackupType).
		if c.Kind == configdoc.ConfigMailServer || c.Kind == configdoc.ConfigBackup {
			if flag, present := doc["enabled"].(bool); present {
				enabled = flag
			}
			sameEnabled = cur.Enabled == enabled
		}
		// ConfigStore omits empty secrets. Compare the state it will retain so
		// reapplying an explicit password clear does not rewrite the document.
		for field, value := range secrets {
			if value == "" {
				delete(secrets, field)
			}
		}
		encoded, err := json.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, name, err)
		}
		if found && sameEnabled && sameDocument(cur, encoded, secrets) {
			res.Unchanged = append(res.Unchanged, name)
			continue
		}
		if found {
			res.Updated = append(res.Updated, name)
		} else {
			res.Created = append(res.Created, name)
		}
		ops = append(ops, configOp{name: name, doc: configdoc.ConfigDocument{
			Kind:     c.Kind,
			Key:      c.Key,
			Enabled:  enabled,
			Document: encoded,
			Secrets:  secrets,
			Updated:  now,
		}})
	}
	return ops, nil
}

// mergeConfig applies a change to the stored document field by field.
// Secret fields go to the sealed secrets, never the document.
func mergeConfig(
	cur configdoc.ConfigDocument,
	found bool,
	c ConfigChange,
) (map[string]any, map[string]string, error) {
	doc := map[string]any{}
	secrets := map[string]string{}
	if found {
		if len(cur.Document) > 0 {
			if err := json.Unmarshal(cur.Document, &doc); err != nil {
				return nil, nil, fmt.Errorf("stored document: %w", err)
			}
		}
		maps.Copy(secrets, cur.Secrets)
	}
	for k, v := range c.Fields {
		secret := false
		for _, s := range c.secrets {
			secret = secret || s == k
		}
		switch {
		case secret && v == nil:
			delete(secrets, k)
		case secret:
			s, ok := v.(string)
			if !ok {
				return nil, nil, fmt.Errorf("%w: %s must be a string", ErrInvalid, k)
			}
			secrets[k] = s
		case v == nil && !c.keepNulls:
			delete(doc, k)
		default:
			doc[k] = v
		}
	}
	if len(secrets) == 0 {
		secrets = nil
	}
	return doc, secrets, nil
}

// sameDocument compares through a re-encoding of the stored document, so a
// store that returns it with different whitespace still compares equal.
func sameDocument(cur configdoc.ConfigDocument, encoded []byte, secrets map[string]string) bool {
	var stored any
	if err := json.Unmarshal(cur.Document, &stored); err != nil {
		return false
	}
	again, err := json.Marshal(stored)
	if err != nil {
		return false
	}
	return bytes.Equal(again, encoded) && maps.Equal(cur.Secrets, secrets)
}

func validateConfig(
	layouts artifactsapi.Layouts,
	kind configdoc.ConfigKind,
	key string,
	doc map[string]any,
) error {
	switch kind {
	case configdoc.ConfigMailServer:
		_, err := system.MailServerFields(doc)
		return err //nolint:wrapcheck // the mail validator names its field and ErrInvalid
	case configdoc.ConfigProxy:
		if host, _ := doc["host"].(string); host == "" {
			return fmt.Errorf("%w: a proxy needs a host", ErrInvalid)
		}
		if port, ok := number(
			doc["port"],
		); !ok || port < 1 || port > 65535 ||
			port != float64(int(port)) {
			return fmt.Errorf("%w: a proxy needs a port between 1 and 65535", ErrInvalid)
		}
		return validateProxyFields(doc)
	case configdoc.ConfigLayout:
		def := artifactsapi.LayoutDefinition{Name: key}
		strs := map[string]*string{
			"artifactPathPattern":             &def.ArtifactPathPattern,
			"descriptorPathPattern":           &def.DescriptorPathPattern,
			"folderIntegrationRevisionRegExp": &def.FolderIntegrationRevisionRegExp,
			"fileIntegrationRevisionRegExp":   &def.FileIntegrationRevisionRegExp,
		}
		for field, dst := range strs {
			if v, ok := doc[field]; ok {
				s, ok := v.(string)
				if !ok {
					return fmt.Errorf("%w: %s must be a string", ErrInvalid, field)
				}
				*dst = s
			}
		}
		if v, ok := doc["distinctiveDescriptorPathPattern"]; ok {
			b, ok := v.(bool)
			if !ok {
				return fmt.Errorf(
					"%w: distinctiveDescriptorPathPattern must be a boolean",
					ErrInvalid,
				)
			}
			def.DistinctiveDescriptorPathPattern = b
		}
		if def.ArtifactPathPattern == "" {
			return fmt.Errorf("%w: a layout needs an artifactPathPattern", ErrInvalid)
		}
		if err := layouts.Check(def); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	case configdoc.ConfigPropertySet:
		return validatePropertySetFields(doc)
	case configdoc.ConfigBackup:
		return validateBackup(doc)
	}
	return nil
}

// number reads a YAML integer (int) or a stored JSON number (float64).
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case float64:
		return n, true
	default:
		return 0, false
	}
}

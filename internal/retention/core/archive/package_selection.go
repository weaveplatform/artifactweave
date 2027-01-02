package archive

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/selection"
)

//nolint:tagliatelle // Uses the legacy archive API's JSON field names.
type legacyPackageForm struct {
	PackageType      string   `json:"packageType"`
	PackageRepos     []string `json:"packageRepos"`
	ComponentName    string   `json:"componentName"`
	Version          string   `json:"version"`
	CreatedBefore    *int64   `json:"createdBefore"`
	DownloadedBefore *int64   `json:"downloadedBefore"`
}

//nolint:tagliatelle // Uses the smart archive API's JSON field names.
type smartPackageForm struct {
	PackageTypes            []string            `json:"packageTypes"`
	Repos                   []string            `json:"repos"`
	ExcludedRepos           []string            `json:"excludedRepos"`
	IncludedPackages        []string            `json:"includedPackages"`
	ExcludedPackages        []string            `json:"excludedPackages"`
	IncludeAllProjects      bool                `json:"includeAllProjects"`
	IncludedProjects        []string            `json:"includedProjects"`
	CreatedBefore           int                 `json:"createdBeforeInDays"`
	CreatedBeforeMonths     int                 `json:"createdBeforeInMonths"`
	LastDownloadedBefore    int                 `json:"lastDownloadedBeforeInDays"`
	LastDownloadedMonths    int                 `json:"lastDownloadedBeforeInMonths"`
	KeepLast                int                 `json:"keepLastNVersions"`
	IncludedProperties      map[string][]string `json:"includedProperties"`
	ExcludedProperties      map[string][]string `json:"excludedProperties"`
	IncludedPackageVersions []string            `json:"includedPackageVersions"`
	ExcludedPackageVersions []string            `json:"excludedPackageVersions"`
	IncludedFolderPaths     []string            `json:"includedFolderPaths"`
	ExcludedFolderPaths     []string            `json:"excludedFolderPaths"`
}

type packageRule struct {
	repositories                           artifactsapi.IndexRepositoryQuery
	packages, versions, excludedVersions   []*regexp.Regexp
	excludedPackages                       []string
	keep                                   int
	protectNewest                          bool
	matchesAge                             func(artifactsapi.IndexVersion) bool
	includedProperties, excludedProperties map[string][]string
	folders                                selection.Folders
}

func legacyPackages(project string, raw []byte) (packageRule, error) {
	form, err := decodeSelection[legacyPackageForm](raw)
	if err != nil {
		return packageRule{}, err
	}
	q := packageRepositories(project)
	q.Repositories = form.PackageRepos
	if len(q.Repositories) == 0 {
		q.Repositories = []string{"**"}
	}
	for _, key := range form.PackageRepos {
		if !validToken(key) || strings.ContainsAny(key, "*?") {
			return packageRule{}, invalidSelection("packageRepos accepts repository keys")
		}
	}
	q.PackageTypes = archivableTypes()
	if form.PackageType != "" {
		q.PackageTypes, err = archivePackageTypes([]string{form.PackageType})
		if err != nil {
			return packageRule{}, err
		}
	}
	return packageRule{
		repositories: q,
		packages:     optionalPatterns(form.ComponentName),
		versions:     optionalPatterns(form.Version),
		matchesAge: func(v artifactsapi.IndexVersion) bool {
			return beforeMillis(v.Created, form.CreatedBefore) && (v.LastDownloaded.IsZero() || beforeMillis(v.LastDownloaded, form.DownloadedBefore))
		},
	}, nil
}

func beforeMillis(at time.Time, cutoff *int64) bool {
	return cutoff == nil || (!at.IsZero() && at.Before(time.UnixMilli(*cutoff)))
}

func optionalPatterns(value string) []*regexp.Regexp {
	if value == "" {
		return nil
	}
	return selection.CompilePatterns([]string{value})
}

func smartPackages(policy model.ArchivePolicy, at time.Time) (packageRule, error) {
	form, err := decodeSelection[smartPackageForm](policy.Criteria)
	if err != nil {
		return packageRule{}, err
	}
	if err := validateSmartPackages(policy.ProjectKey, form); err != nil {
		return packageRule{}, err
	}
	q := packageRepositories(policy.ProjectKey)
	q.PackageTypes, err = archivePackageTypes(form.PackageTypes)
	if err != nil {
		return packageRule{}, err
	}
	q.Repositories, q.ExcludedRepositories = form.Repos, form.ExcludedRepos
	if policy.ProjectKey == "" {
		q.Projects, q.AllProjects = form.IncludedProjects, form.IncludeAllProjects
		if len(q.Projects) == 0 {
			q.Projects = []string{""}
		}
		for i, project := range q.Projects {
			if project == "default" {
				q.Projects[i] = ""
			}
		}
	}
	return packageRule{
		repositories: q, keep: form.KeepLast, protectNewest: true,
		packages:           selection.CompilePatterns(form.IncludedPackages),
		versions:           selection.CompilePatterns(form.IncludedPackageVersions),
		excludedPackages:   form.ExcludedPackages,
		excludedVersions:   selection.CompilePatterns(form.ExcludedPackageVersions),
		includedProperties: form.IncludedProperties, excludedProperties: form.ExcludedProperties,
		folders: selection.NewFolders(form.IncludedFolderPaths, form.ExcludedFolderPaths),
		matchesAge: func(v artifactsapi.IndexVersion) bool {
			downloaded := v.LastDownloaded
			if downloaded.IsZero() {
				downloaded = v.Created
			}
			return selection.OldEnough(v.Created, at, form.CreatedBefore, form.CreatedBeforeMonths) &&
				selection.OldEnough(downloaded, at, form.LastDownloadedBefore, form.LastDownloadedMonths)
		},
	}, nil
}

func validateSmartPackages(project string, f smartPackageForm) error {
	if len(f.PackageTypes) == 0 || len(f.Repos) == 0 || len(f.IncludedPackages) != 1 {
		return invalidSelection("searchCriteria requires packageTypes, repos and exactly one included package")
	}
	if f.KeepLast < 0 || f.CreatedBefore < 0 || f.LastDownloadedBefore < 0 || f.CreatedBeforeMonths < 0 || f.LastDownloadedMonths < 0 {
		return invalidSelection("age and keepLastNVersions must be nonnegative")
	}
	if project != "" && (f.IncludeAllProjects || len(f.IncludedProjects) != 0) {
		return invalidSelection("only global policies can select projects")
	}
	for _, entries := range [][]string{
		f.Repos, f.ExcludedRepos, f.IncludedPackages, f.ExcludedPackages,
		f.IncludedPackageVersions, f.ExcludedPackageVersions, f.IncludedProjects,
	} {
		for _, value := range entries {
			if !validToken(value) {
				return invalidSelection("package criteria entries must be nonempty strings")
			}
		}
	}
	for _, name := range f.ExcludedPackages {
		if strings.ContainsAny(name, "*?") {
			return invalidSelection("excludedPackages accepts exact names only")
		}
	}
	if err := selection.ValidateFolders(f.IncludedFolderPaths, f.ExcludedFolderPaths); err != nil {
		return invalidSelection(err.Error())
	}
	for _, list := range [][]string{f.IncludedPackageVersions, f.ExcludedPackageVersions} {
		for _, version := range list {
			trimmed := strings.Trim(version, "*")
			if strings.ContainsAny(trimmed, "*?") || (trimmed != "" &&
				strings.HasPrefix(version, "*") && strings.HasSuffix(version, "*")) {
				return invalidSelection("package versions accept exact values or a wildcard on one end")
			}
		}
	}
	return nil
}

func packageRepositories(project string) artifactsapi.IndexRepositoryQuery {
	return artifactsapi.IndexRepositoryQuery{
		Classes:     []repo.Class{repo.Local, repo.Federated},
		AllProjects: project == "", Projects: []string{project},
	}
}

// archivableTypes is the package types a package archive policy may name:
// the local types. Every type a federated repository holds a package index
// for is a local type too; the federated class also accepts the remote-only
// types (VCS, P2, AI Editor Extensions, JetBrains Plugins, NIM), whose
// repositories index no packages, and admitting them here would change the
// policy's answers with no 7.x evidence for it (#2577).
func archivableTypes() []repo.PackageType { return repo.AllowedPackageTypes(repo.Local) }

func archivePackageTypes(names []string) ([]repo.PackageType, error) {
	out := make([]repo.PackageType, 0, len(names))
	for _, name := range names {
		types := slices.DeleteFunc(repo.PackageTypesNamed(name), func(typ repo.PackageType) bool {
			return !slices.Contains(archivableTypes(), typ)
		})
		if len(types) == 0 {
			return nil, invalidSelection(fmt.Sprintf("unknown package type %q", name))
		}
		out = append(out, types...)
	}
	return out, nil
}

func walkIndex[T any](read func(kernel.Page) ([]T, string, error), visit func(T) error) error {
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		rows, next, err := read(page)
		if err != nil {
			return fmt.Errorf("read archive index page: %w", err)
		}
		for _, row := range rows {
			if err := visit(row); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		page.After = next
	}
}

func (s Selector) walkPackages(ctx context.Context, rule packageRule, emit func(Candidate) error) error {
	index := s.PackageIndex
	if s.Tx == nil || index == nil {
		return fmt.Errorf("archive package index unavailable: %w", kernel.ErrStore)
	}
	if err := s.Tx.ReadTx(ctx, func(ctx context.Context) error {
		return walkIndex(func(page kernel.Page) ([]artifactsapi.IndexRepository, string, error) {
			return index.Repositories(ctx, rule.repositories, page)
		}, func(repository artifactsapi.IndexRepository) error {
			return s.walkRepositoryPackages(ctx, repository, rule, emit)
		})
	}); err != nil {
		return fmt.Errorf("select archive packages: %w", err)
	}
	return nil
}

func (s Selector) walkRepositoryPackages(
	ctx context.Context, repository artifactsapi.IndexRepository, rule packageRule, emit func(Candidate) error,
) error {
	index := s.PackageIndex
	return walkIndex(func(page kernel.Page) ([]artifactsapi.IndexPackage, string, error) {
		return index.Packages(ctx, repository, page)
	}, func(pkg artifactsapi.IndexPackage) error {
		if slices.Contains(rule.excludedPackages, pkg.Name) || !matchesOptional(rule.packages, pkg.Name) {
			return nil
		}
		return walkIndex(func(page kernel.Page) ([]artifactsapi.IndexVersion, string, error) {
			return index.Versions(ctx, pkg, rule.keep, page)
		}, func(version artifactsapi.IndexVersion) error {
			if (rule.protectNewest && version.Protected) || selection.Matches(rule.excludedVersions, version.Version) {
				return nil
			}
			if !matchesOptional(rule.versions, version.Version) {
				return nil
			}
			return s.walkVersionFiles(ctx, version, rule, emit)
		})
	})
}

func matchesOptional(patterns []*regexp.Regexp, value string) bool {
	return len(patterns) == 0 || selection.Matches(patterns, value)
}

type versionFiles struct {
	items          []CandidateItem
	bestLead       artifactsapi.IndexFile
	hasLead        bool
	leadMatches    bool
	unsafe         bool
	lastDownloaded time.Time
}

func (s Selector) walkVersionFiles(
	ctx context.Context, version artifactsapi.IndexVersion, rule packageRule, emit func(Candidate) error,
) error {
	props := make(map[string][]string)
	for _, values := range []map[string][]string{rule.includedProperties, rule.excludedProperties} {
		for key, accepted := range values {
			props[key] = append(props[key], accepted...)
		}
	}
	needsLead := len(props) != 0 || rule.folders.Active()
	files := versionFiles{items: []CandidateItem{}, leadMatches: true}
	err := walkIndex(func(page kernel.Page) ([]artifactsapi.IndexFile, string, error) {
		return s.PackageIndex.Files(ctx, version, props, page)
	}, func(file artifactsapi.IndexFile) error {
		if !sameArchiveVersion(version, file.Version) {
			return fmt.Errorf("archive version changed during file traversal: %w", kernel.ErrConflict)
		}
		files.items = append(files.items, CandidateItem{
			ID: file.ID, Repository: version.Package.Repository.Key, Path: file.Path, Size: file.Size,
			SHA256: file.Actual.SHA256, Updated: file.Updated,
		})
		files.unsafe = files.unsafe || file.Cached
		if file.LastDownloaded.After(files.lastDownloaded) {
			files.lastDownloaded = file.LastDownloaded
		}
		if needsLead {
			return files.checkLead(file, rule)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(files.items) == 0 || files.unsafe || (needsLead && (!files.hasLead || !files.leadMatches)) {
		return nil
	}
	current, err := s.PackageIndex.Version(ctx, version, rule.keep)
	if err != nil {
		return fmt.Errorf("verify archive version identity: %w", err)
	}
	if !sameArchiveVersion(version, current) || (rule.protectNewest && current.Protected) {
		return fmt.Errorf("archive version selection changed: %w", kernel.ErrConflict)
	}
	ageFacts := current
	if files.lastDownloaded.After(ageFacts.LastDownloaded) {
		ageFacts.LastDownloaded = files.lastDownloaded
	}
	if !rule.matchesAge(ageFacts) {
		return nil
	}
	return emit(Candidate{Version: &current, Items: files.items})
}

func sameArchiveVersion(want, got artifactsapi.IndexVersion) bool {
	return want.ID == got.ID && want.Package.ID == got.Package.ID &&
		want.Version == got.Version && want.MutationRevision == got.MutationRevision &&
		want.LeadRevision == got.LeadRevision && want.Created.Equal(got.Created) &&
		want.LastDownloaded.Equal(got.LastDownloaded)
}

func (f *versionFiles) checkLead(file artifactsapi.IndexFile, rule packageRule) error {
	lead := file.Lead
	if lead == nil || !lead.Found {
		return nil
	}
	if f.hasLead && f.bestLead.Lead.Single != lead.Single {
		return fmt.Errorf("mixed archive lead classifications: %w", kernel.ErrStore)
	}
	folder := selection.FolderOf(file.Path)
	matches := !matchesPropertyValue(rule.excludedProperties, file.Properties) &&
		(len(rule.includedProperties) == 0 || matchesPropertyValue(rule.includedProperties, file.Properties)) &&
		!rule.folders.Excluded(folder) && rule.folders.Included(folder)
	switch {
	case !f.hasLead:
		f.bestLead, f.leadMatches = file, matches
	case !lead.Single:
		// With multiple leads, each must qualify before the whole version moves.
		f.leadMatches = f.leadMatches && matches
	case lead.Rank > f.bestLead.Lead.Rank ||
		(lead.Rank == f.bestLead.Lead.Rank && lead.TieBreak > f.bestLead.Lead.TieBreak):
		f.bestLead, f.leadMatches = file, matches
	}
	f.hasLead = true
	return nil
}

func matchesPropertyValue(criterion, properties map[string][]string) bool {
	for key, accepted := range criterion {
		for _, value := range properties[key] {
			if slices.Contains(accepted, value) {
				return true
			}
		}
	}
	return false
}

// normalizeSmartCriteria applies on input what 7.x's retention DTO and mapper
// apply (7.161.26 [S]): folder paths trimmed and refused outside the documented
// rules [D], and two-year default ages when the policy names no age,
// keep-count or included-property condition. An explicit 0 counts as absent,
// matching the cleanup model [I]. Other fields keep their raw bytes.
func normalizeSmartCriteria(raw []byte) ([]byte, error) {
	var doc map[string]json.RawMessage
	// Selection reports a malformed document; normalizing never masks it.
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return raw, nil
	}
	changed, err := normalizeSmartFolders(doc)
	if err != nil {
		return nil, err
	}
	if smartWithoutConditions(doc) {
		days := json.RawMessage(strconv.Itoa(selection.DefaultAgeDays))
		doc["createdBeforeInDays"], doc["lastDownloadedBeforeInDays"], doc["keepLastNVersions"] = days, days, json.RawMessage("0")
		changed = true
	}
	if !changed {
		return raw, nil
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("encode smart archive criteria: %w", err)
	}
	return out, nil
}

func normalizeSmartFolders(doc map[string]json.RawMessage) (bool, error) {
	lists := make(map[string][]string, 2)
	for _, field := range []string{"includedFolderPaths", "excludedFolderPaths"} {
		value, ok := doc[field]
		if !ok {
			continue
		}
		var list []string
		if err := json.Unmarshal(value, &list); err != nil {
			return false, invalidSelection(field + " must be a list of strings")
		}
		lists[field] = selection.NormalizeFolders(list)
	}
	if len(lists) == 0 {
		return false, nil
	}
	if err := selection.ValidateFolders(lists["includedFolderPaths"], lists["excludedFolderPaths"]); err != nil {
		return false, invalidSelection(err.Error())
	}
	changed := false
	for field, list := range lists {
		value, err := json.Marshal(list)
		if err != nil {
			return false, fmt.Errorf("encode smart archive %s: %w", field, err)
		}
		var stored bytes.Buffer
		if json.Compact(&stored, doc[field]) != nil || !bytes.Equal(stored.Bytes(), value) {
			doc[field], changed = value, true
		}
	}
	return changed, nil
}

func smartWithoutConditions(doc map[string]json.RawMessage) bool {
	for _, field := range []string{"createdBeforeInDays", "createdBeforeInMonths", "lastDownloadedBeforeInDays", "lastDownloadedBeforeInMonths", "keepLastNVersions"} {
		var n *float64
		if value, ok := doc[field]; ok && (json.Unmarshal(value, &n) != nil || n != nil && *n != 0) {
			return false
		}
	}
	var included map[string]json.RawMessage
	value, ok := doc["includedProperties"]
	return !ok || json.Unmarshal(value, &included) == nil && len(included) == 0
}

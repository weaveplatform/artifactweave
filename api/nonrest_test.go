package api_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// nonRESTFile is the committed list of the contracts JFrog documents that
// are not OpenAPI operations, so the spec oracle cannot see them
// (docs/research/42-non-rest-contracts.md).
const nonRESTFile = "nonrest-contracts.json"

type nonRESTContracts struct {
	Checked   string            `json:"checked"`
	Contracts []nonRESTContract `json:"contracts"`
}

type nonRESTContract struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Group    string   `json:"group"`
	Name     string   `json:"name"`
	Source   string   `json:"source"`
	Evidence string   `json:"evidence"`
	Phases   []string `json:"phases"`
	Releases []string `json:"releases,omitempty"`
	Members  []string `json:"members,omitempty"`
	Beta     bool     `json:"beta,omitempty"`
}

// The six OneModel services, the ten plugin closures and the Catalog names
// are the complete sets the documentation gave when the file was built. A
// new one on the pages is added here and to the file together.
var (
	graphQLServices = []string{
		"apptrust", "catalog", "evidence", "platform-federation",
		"release-lifecycle-management", "stored-packages",
	}
	pluginClosures = []string{
		"build", "download", "executions", "jobs", "promotions", "realms",
		"replication", "staging", "storage", "upload",
	}
	// catalogNamespaces are written as the Catalog page's queries and
	// JFrog's source write them. The page's prose list says
	// customCatalogLabels, its own mutation and JFrog's Terraform provider
	// say customCatalogLabel, and no field is documented under the plural.
	catalogNamespaces = []string{
		"customCatalogLabel", "customLegalInfo", "publicLegalInfo",
		"publicPackages", "publicSecurityInfo",
	}
	catalogTypes = []string{
		"CustomAssignedLicense", "CustomCatalogLabel", "PublicLicense",
		"PublicPackage", "PublicPackageVersion", "PublicVulnerability",
	}
	nonRESTKinds = []string{
		"graphql-field", "graphql-service", "graphql-type", "mcp-tool",
		"mcp-toolset", "plugin-point", "plugin-variable",
	}
)

// The JFrog MCP Server has a tools page per release line. An MCP entry's
// releases name the lines whose page lists it, and its source is the page of
// the line artifactweave mirrors, the self-managed one, when that page lists
// it.
const (
	mcpReleaseV1   = "1.0"
	mcpReleaseSaaS = "saas"
	mcpSourceV1    = "https://docs.jfrog.com/installation/docs/mcp-server-tools-version-1-0"
	mcpSourceSaaS  = "https://docs.jfrog.com/integrations/docs/jfrog-mcp-server-tools"
)

// mcpToolsV1 and mcpToolsSaaS are the tool headings of the two pages as
// read on 2026-12-19, sorted. The file cannot show that a tool was left
// out, so the lists are held twice and compared: a tool that JFrog adds,
// removes or renames is changed here and in the file together, with the
// date.
var (
	mcpToolsV1 = []string{
		"access_groups_get", "access_groups_list", "access_oidc_create_configuration",
		"access_projects_create", "access_projects_create_role", "access_projects_get",
		"access_projects_get_repository", "access_projects_get_user",
		"access_projects_list", "access_projects_list_groups",
		"access_projects_move_repository_to_project",
		"access_projects_share_repository_with_all", "access_projects_update",
		"access_projects_update_role", "access_projects_upsert_group",
		"access_projects_upsert_user", "access_roles_create_global_role",
		"access_roles_update_global_role", "access_stages_list_global_stages",
		"access_tokens_create", "access_tokens_list", "access_users_get",
		"access_users_list", "aicatalog_agent_plugins_list", "aicatalog_mcps_allow",
		"aicatalog_mcps_list", "aicatalog_mcps_restrict", "aicatalog_skills_list",
		"apptrust_create_application", "apptrust_create_application_version",
		"apptrust_get_activity_logs", "apptrust_get_application_summary",
		"apptrust_get_application_version_status", "apptrust_get_lifecycle_overview",
		"apptrust_get_version_promotion_history", "apptrust_list_applications",
		"apptrust_list_versions", "apptrust_promote_version",
		"apptrust_release_version", "apptrust_rollback_version",
		"artifactory_artifacts_get_summary", "artifactory_builds_get_info",
		"artifactory_builds_list_build_runs", "artifactory_builds_list_builds",
		"artifactory_federation_get_conflicts", "artifactory_federation_get_status",
		"artifactory_federation_update_repo_config",
		"artifactory_packages_get_install_instructions",
		"artifactory_packages_get_version_repositories",
		"artifactory_packages_get_versions", "artifactory_repositories_create",
		"artifactory_repositories_get", "artifactory_repositories_list",
		"artifactory_repositories_update", "artifactory_search_knowledge_base",
		"artifactory_search_requests_inbound", "artifactory_search_requests_outbound",
		"artifactory_search_requests_trace", "artifactory_storage_artifact_info",
		"artifactory_system_diagnostic_templates", "artifactory_system_diagnostics",
		"catalog_packages_get", "catalog_packages_list_versions",
		"catalog_packages_versions_vulnerabilities", "catalog_vulnerabilities_get",
		"distribution_edges_list_for_bundle", "distribution_release_bundles_abort",
		"distribution_release_bundles_distribute",
		"distribution_release_bundles_get_path_mapping",
		"distribution_signing_keys_get_for_bundle",
		"distribution_signing_keys_get_public", "distribution_signing_keys_propagate",
		"distribution_trackers_get_by_id", "distribution_trackers_list",
		"evaluation_get_evaluation", "evaluation_list_application_evaluations",
		"evaluation_list_application_version_evaluations",
		"evaluation_list_evaluations", "event_domains_list",
		"event_subscriptions_create", "event_subscriptions_get",
		"event_subscriptions_list", "event_troubleshooting_count",
		"event_troubleshooting_list", "event_troubleshooting_status",
		"evidence_categories_get_predicate_types", "evidence_categories_list",
		"evidence_config_get", "evidence_config_get_categories",
		"evidence_records_create_by_subject", "evidence_records_get_by_id",
		"evidence_records_get_by_subject", "evidence_records_get_markdown_by_id",
		"evidence_records_prepare_statement", "evidence_records_search",
		"grid_jpds_list", "grid_monitoring_get_entity",
		"grid_monitoring_list_entities", "grid_monitoring_summarize_entities",
		"grid_topology_get", "grid_topology_list",
		"jfs_curation_check_remote_package_compliance",
		"jfs_curation_create_waiver_request", "jfs_curation_decide_waiver_request",
		"jfs_curation_get_audit_event_policies",
		"jfs_curation_get_cvs_audit_version_detail", "jfs_curation_query_audit_events",
		"jfs_curation_query_cvs_audit_events", "jfs_curation_query_waiver_requests",
		"onemodel_graphql_query_execute", "onemodel_graphql_query_introspect",
		"unifiedpolicy_pdp_get_effective_policies",
		"unifiedpolicy_policies_create_policy", "unifiedpolicy_policies_get_policy",
		"unifiedpolicy_policies_list_policies", "unifiedpolicy_policies_update_policy",
		"unifiedpolicy_rules_create_rule", "unifiedpolicy_rules_get_rule",
		"unifiedpolicy_rules_list_rules", "unifiedpolicy_rules_update_rule",
		"unifiedpolicy_templates_create_template",
		"unifiedpolicy_templates_get_template",
		"unifiedpolicy_templates_list_templates",
		"unifiedpolicy_templates_update_template",
		"unifiedpolicy_waivers_create_waiver", "unifiedpolicy_waivers_get_waiver",
		"unifiedpolicy_waivers_list_waivers", "unifiedpolicy_waivers_update_waiver",
		"worker_create", "worker_get_execution_history",
		"worker_get_instructions_for_code_generation", "worker_get_specific",
		"worker_list_actions", "worker_list_all", "xray_artifact_get_summary",
		"xray_artifact_get_violations", "xray_artifact_security_status",
		"xray_sbom_search_impacted_resources",
	}
	mcpToolsSaaS = []string{
		"access_groups_get", "access_groups_list", "access_oidc_create_configuration",
		"access_projects_create", "access_projects_create_role", "access_projects_get",
		"access_projects_get_repository", "access_projects_get_user",
		"access_projects_list", "access_projects_list_groups",
		"access_projects_move_repository_to_project",
		"access_projects_share_repository_with_all", "access_projects_update",
		"access_projects_update_role", "access_projects_upsert_group",
		"access_projects_upsert_user", "access_roles_create_global_role",
		"access_roles_update_global_role", "access_stages_list_global_stages",
		"access_tokens_create", "access_tokens_list", "access_users_get",
		"access_users_list", "aicatalog_agent_plugins_list", "aicatalog_mcps_allow",
		"aicatalog_mcps_list", "aicatalog_mcps_restrict", "aicatalog_skills_list",
		"apptrust_create_application", "apptrust_create_application_version",
		"apptrust_get_activity_logs", "apptrust_get_application_summary",
		"apptrust_get_application_version_status", "apptrust_get_lifecycle_overview",
		"apptrust_get_version_promotion_history", "apptrust_list_applications",
		"apptrust_list_versions", "apptrust_promote_version",
		"apptrust_release_version", "apptrust_rollback_version",
		"artifactory_builds_get_info", "artifactory_builds_list_build_runs",
		"artifactory_builds_list_builds", "artifactory_federation_get_conflicts",
		"artifactory_federation_get_status",
		"artifactory_federation_update_repo_config",
		"artifactory_packages_get_install_instructions",
		"artifactory_packages_get_version_repositories",
		"artifactory_packages_get_versions", "artifactory_repositories_create",
		"artifactory_repositories_get", "artifactory_repositories_list",
		"artifactory_repositories_update", "artifactory_storage_artifact_info",
		"catalog_packages_get", "catalog_packages_list_versions",
		"catalog_packages_versions_vulnerabilities", "catalog_vulnerabilities_get",
		"distribution_edges_list_for_bundle", "distribution_release_bundles_abort",
		"distribution_release_bundles_distribute",
		"distribution_release_bundles_get_path_mapping",
		"distribution_signing_keys_get_for_bundle",
		"distribution_signing_keys_get_public", "distribution_signing_keys_propagate",
		"distribution_trackers_get_by_id", "distribution_trackers_list",
		"event_domains_list", "event_subscriptions_create", "event_subscriptions_get",
		"event_subscriptions_list", "event_subscriptions_update",
		"event_troubleshooting_count", "event_troubleshooting_list",
		"event_troubleshooting_status", "evidence_categories_get_predicate_types",
		"evidence_categories_list", "evidence_config_get",
		"evidence_config_get_categories", "evidence_config_update_categories",
		"evidence_records_create_by_subject", "evidence_records_get_by_id",
		"evidence_records_get_by_subject", "evidence_records_get_markdown_by_id",
		"evidence_records_prepare_statement", "evidence_records_search",
		"grid_jpds_list", "grid_monitoring_get_entity",
		"grid_monitoring_list_entities", "grid_monitoring_summarize_entities",
		"grid_topology_get", "grid_topology_list",
		"jfs_curation_check_remote_package_compliance",
		"jfs_curation_create_waiver_request", "jfs_curation_decide_waiver_request",
		"jfs_curation_get_audit_event_policies",
		"jfs_curation_get_cvs_audit_version_detail", "jfs_curation_query_audit_events",
		"jfs_curation_query_cvs_audit_events", "jfs_curation_query_waiver_requests",
		"onemodel_graphql_query_execute", "onemodel_graphql_query_introspect",
		"worker_create", "worker_execute", "worker_get_execution_history",
		"worker_get_instructions_for_code_generation", "worker_get_specific",
		"worker_list_actions", "worker_list_all", "worker_update",
		"xray_artifact_get_summary", "xray_artifact_get_violations",
		"xray_artifact_security_status", "xray_sbom_search_impacted_resources",
	}
)

var (
	nonRESTPhase   = regexp.MustCompile(`^P[0-9]+[a-z]?$`)
	nonRESTSlugCut = regexp.MustCompile(`[^a-z0-9._]+`)
)

// nonRESTSlug is the id form of a group or name: lower case, each run of
// characters outside [a-z0-9._] one "-", and no "-" at either end.
func nonRESTSlug(v string) string {
	return strings.Trim(nonRESTSlugCut.ReplaceAllString(strings.ToLower(v), "-"), "-")
}

// TestUnitNonRESTContracts checks the form of api/nonrest-contracts.json.
// The file is written by hand from documentation pages, and INV-11 maps one
// gap to each field, tool and point in it, so a wrong id, a tool without its
// toolset or a pasted sentence must fail here rather than be mapped.
func TestUnitNonRESTContracts(t *testing.T) {
	path := filepath.Join(repopath.Root(t), "api", nonRESTFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read api/%s: %v", nonRESTFile, err)
	}
	var file nonRESTContracts
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		t.Fatalf("parse api/%s: %v", nonRESTFile, err)
	}
	if _, err := time.Parse(time.DateOnly, file.Checked); err != nil {
		t.Errorf("checked %q is not a YYYY-MM-DD date", file.Checked)
	}

	kinds := map[string]int{}
	services := map[string]bool{}
	toolsets := map[string]bool{}
	tools := map[string]int{}
	toolsetReleases := map[string][]string{}
	toolReleases := map[string]map[string]bool{}
	listed := map[string][]string{}
	points := map[string]int{}
	catalogFields := map[string]bool{}
	catalogNamed := map[string]bool{}
	for i, c := range file.Contracts {
		checkNonRESTForm(t, c)
		if i > 0 && c.ID <= file.Contracts[i-1].ID {
			t.Errorf("%s: not after %s; contracts are sorted by id and no id repeats",
				c.ID, file.Contracts[i-1].ID)
		}
		kinds[c.Kind]++
		switch c.Kind {
		case "graphql-service":
			services[c.Name] = true
		case "mcp-toolset":
			toolsets[c.Name] = true
			toolsetReleases[c.Name] = c.Releases
		case "mcp-tool":
			tools[c.Group]++
			if toolReleases[c.Group] == nil {
				toolReleases[c.Group] = map[string]bool{}
			}
			for _, release := range c.Releases {
				toolReleases[c.Group][release] = true
				listed[release] = append(listed[release], c.Name)
			}
		case "plugin-point":
			points[c.Group]++
		case "graphql-field":
			if c.Group == "catalog" {
				namespace, _, _ := strings.Cut(c.Name, ".")
				catalogFields[namespace] = true
			}
		case "graphql-type":
			if c.Group == "catalog" {
				catalogNamed[c.Name] = true
			}
		}
	}

	for _, kind := range nonRESTKinds {
		if kinds[kind] == 0 {
			t.Errorf("no %s entry", kind)
		}
	}
	if got := sortedNames(services); !slices.Equal(got, graphQLServices) {
		t.Errorf("graphql-service entries are %v, want exactly %v", got, graphQLServices)
	}
	for _, c := range file.Contracts {
		checkNonRESTGroup(t, c, services, toolsets)
	}
	for toolset := range toolsets {
		if tools[toolset] == 0 {
			t.Errorf("mcp-toolset %q has no mcp-tool", toolset)
		}
	}
	// A toolset is on a release line exactly when one of its tools is.
	for toolset, releases := range toolsetReleases {
		if got := sortedNames(toolReleases[toolset]); !slices.Equal(releases, got) {
			t.Errorf("mcp-toolset %q: releases %v, but its tools are listed by %v",
				toolset, releases, got)
		}
	}
	for _, page := range []struct {
		release string
		tools   []string
	}{{mcpReleaseV1, mcpToolsV1}, {mcpReleaseSaaS, mcpToolsSaaS}} {
		got := slices.Sorted(slices.Values(listed[page.release]))
		if !slices.Equal(got, page.tools) {
			t.Errorf("the mcp-tool entries of release %s differ from its page's headings:\n"+
				"in the file only: %v\non the page only: %v",
				page.release, without(got, page.tools), without(page.tools, got))
		}
	}
	for _, closure := range pluginClosures {
		if points[closure] == 0 {
			t.Errorf("closure %s has no plugin-point", closure)
		}
	}
	for _, namespace := range catalogNamespaces {
		if !catalogFields[namespace] {
			t.Errorf("catalog has no graphql-field under the namespace %s", namespace)
		}
	}
	for _, name := range catalogTypes {
		if !catalogNamed[name] {
			t.Errorf("catalog has no graphql-type %s", name)
		}
	}
}

// checkNonRESTForm checks what one entry shows by itself.
func checkNonRESTForm(t *testing.T, c nonRESTContract) {
	t.Helper()
	if !slices.Contains(nonRESTKinds, c.Kind) {
		t.Errorf("%s: kind %q is not one of %v", c.ID, c.Kind, nonRESTKinds)
	}
	if c.Group == "" || c.Name == "" {
		t.Errorf("%s: group %q and name %q must both be set", c.ID, c.Group, c.Name)
	}
	if want := c.Kind + "/" + nonRESTSlug(c.Group) + "/" + nonRESTSlug(c.Name); c.ID != want {
		t.Errorf("%s: id is not <kind>/<slug(group)>/<slug(name)>, want %s", c.ID, want)
	}
	if !strings.HasPrefix(c.Source, "https://docs.jfrog.com/") &&
		!strings.HasPrefix(c.Source, "https://github.com/jfrog/") {
		t.Errorf("%s: source %q is neither a docs.jfrog.com page nor a jfrog source file",
			c.ID, c.Source)
	}
	if c.Evidence != "D" && c.Evidence != "S" {
		t.Errorf("%s: evidence %q, want D or S", c.ID, c.Evidence)
	}
	if len(c.Phases) == 0 {
		t.Errorf("%s: no phase", c.ID)
	}
	for _, p := range c.Phases {
		if !nonRESTPhase.MatchString(p) {
			t.Errorf("%s: phase %q does not match %s", c.ID, p, nonRESTPhase)
		}
	}
	checkNonRESTReleases(t, c)
	// Names are identifiers. A value this long is a pasted description,
	// which decision 0001 keeps out of the repository.
	for _, v := range append([]string{c.ID, c.Group, c.Name, c.Source}, c.Members...) {
		if len(v) > 120 {
			t.Errorf("%s: a value is %d characters long, over 120: %.40s...", c.ID, len(v), v)
		}
	}
}

// checkNonRESTReleases checks that an MCP entry, and no other, names the
// release lines that list it, and that its source is the page it was read
// from: the self-managed page when that page lists it, because parameter
// names are taken from there where the two pages differ.
func checkNonRESTReleases(t *testing.T, c nonRESTContract) {
	t.Helper()
	if c.Kind != "mcp-tool" && c.Kind != "mcp-toolset" {
		if len(c.Releases) != 0 {
			t.Errorf("%s: releases is for MCP entries only, got %v", c.ID, c.Releases)
		}
		return
	}
	// Three values are allowed: either line alone, or both in byte order.
	// Anything else, a repeat or the reverse order, fails.
	want := mcpSourceV1
	switch {
	case slices.Equal(c.Releases, []string{mcpReleaseV1, mcpReleaseSaaS}),
		slices.Equal(c.Releases, []string{mcpReleaseV1}):
	case slices.Equal(c.Releases, []string{mcpReleaseSaaS}):
		want = mcpSourceSaaS
	default:
		t.Errorf("%s: releases %v, want [%s], [%s] or both in that order",
			c.ID, c.Releases, mcpReleaseV1, mcpReleaseSaaS)
		return
	}
	if c.Source != want {
		t.Errorf("%s: source %q, want the page of releases %v, %s",
			c.ID, c.Source, c.Releases, want)
	}
}

// checkNonRESTGroup checks the group rule of the entry's kind against the
// services and toolsets the file declares.
func checkNonRESTGroup(t *testing.T, c nonRESTContract, services, toolsets map[string]bool) {
	t.Helper()
	switch c.Kind {
	case "graphql-service", "mcp-toolset":
		if c.Group != c.Name {
			t.Errorf("%s: the group of a %s is its own name, got %q", c.ID, c.Kind, c.Group)
		}
	case "graphql-field":
		if !services[c.Group] {
			t.Errorf("%s: group %q is not a graphql-service", c.ID, c.Group)
		}
		if namespace, field, ok := strings.Cut(c.Name, "."); !ok || namespace == "" || field == "" {
			t.Errorf("%s: name %q is not <namespace>.<field>", c.ID, c.Name)
		}
	case "graphql-type":
		if !services[c.Group] {
			t.Errorf("%s: group %q is not a graphql-service", c.ID, c.Group)
		}
	case "mcp-tool":
		if !toolsets[c.Group] {
			t.Errorf("%s: group %q is not an mcp-toolset", c.ID, c.Group)
		}
	case "plugin-point":
		if !slices.Contains(pluginClosures, c.Group) {
			t.Errorf("%s: group %q is not one of the closures %v", c.ID, c.Group, pluginClosures)
		}
	case "plugin-variable":
		if c.Group != "global" {
			t.Errorf("%s: the group of a plugin-variable is global, got %q", c.ID, c.Group)
		}
	}
}

// without returns the values of a that b lacks.
func without(a, b []string) []string {
	var out []string
	for _, v := range a {
		if !slices.Contains(b, v) {
			out = append(out, v)
		}
	}
	return out
}

func sortedNames(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

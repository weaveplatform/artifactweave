package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/weaveplatform/artifactweave/internal/devtools/specoracle"
)

// Indexes are the llms.txt files of every API family in scope (research 01).
// Families that are stubbed or ignored are still fetched so the baseline
// records them as missing explicitly rather than by omission.
//
// JFrog renames a family now and then; the old llms.txt then answers 404.
// repositories-api and jfrog-artifactory-builds-api became
// jfrog-artifactory-repositories-api and jfrog-artifactory-build-api on
// 2026-11-12. The family's slug is the URL's directory, so a rename here also
// renames it in api/oracle-inventory.json and research 14: run make
// oracle-inventory after editing this list. Until a rename is noticed, fetch
// takes the family's pages from the parent index (#1308).
var Indexes = []string{
	"https://docs.jfrog.com/artifactory/reference/artifacts-storage-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/package-type-specific-apis/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/jfrog-artifactory-repositories-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/federated-repositories-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/repository-replication-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/searches-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/trash-cangarbage-collection-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/release-bundles-v1-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/retention-release-bundle-v1-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/jfrog-distribution-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-platform-rest-apis/llms.txt",
	// JFrog moved Replace or Create a Group (PUT /access/api/v2/groups/{name},
	// 7.177.2 SaaS) out of the index above into a family of its own on
	// 2026-11-13; the page URL stayed. Without this index a fetch loses the
	// operation, and the parity check stops comparing replaceGroup (#1434).
	// Its current llms.txt is absent: fetch follows the live Groups hierarchy
	// and endorsed full current definition (#1988). A historical URL is not
	// perpetual family membership; existing server PUT contracts stay intact.
	// By 2026-12-28 the operation's own page was gone too, and only that
	// definition still gave it (#2788).
	"https://docs.jfrog.com/administration/reference/jfrog-platform-groups-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/storage-and-archive/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-artifactory-security-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-artifactory-loggers-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-artifactory-import-export-api/llms.txt",
	// These three indexes are gone, not renamed: docs.jfrog.com/llms.txt no
	// longer lists them, and their pages sit under Artifactory System, AWS
	// IAM Role and Federation in the REST APIs index above. Each family is
	// its full definition, which fetch follows from a current page (#1988),
	// so the 404 is reported as a note, not a failure (#2270).
	"https://docs.jfrog.com/administration/reference/jfrog-platform-artifactory-system-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-platform-aws-iam-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-platform-access-federation-api/llms.txt",
	"https://docs.jfrog.com/projects/reference/jfrog-platform-projects-api/llms.txt",
	"https://docs.jfrog.com/integrations/reference/jfrog-platform-webhooks-api/llms.txt",
	"https://docs.jfrog.com/integrations/reference/jfrog-artifactory-live-logs-api/llms.txt",
	// The Builds API (build-info publish, promotion, retention, deletion).
	"https://docs.jfrog.com/integrations/reference/jfrog-artifactory-build-api/llms.txt",
	// The Security families (#2533). No bundled spec has a path under /xray
	// or /runtime, so each operation is a baseline entry until its phase
	// authors it. jfrog-security-apis is left out: it lists one prose page,
	// and CheckFamilies would fail on a family without a block; it is a
	// prose-only row of api/oracle-sources.json instead.
	// P26 (Xray) and P27 (the Advanced Security pages live in this family).
	"https://docs.jfrog.com/security/reference/xray-rest-apis/llms.txt",
	// P27: Curation.
	"https://docs.jfrog.com/security/reference/jfrog-curation-api/llms.txt",
	// P27: Zero-Touch Remediation.
	"https://docs.jfrog.com/security/reference/zero-touch-remediation-rest-apis/llms.txt",
	// P27: Runtime Security. Its blocks declare a development address;
	// specoracle's familyBases keys them under /runtime/api/v1.
	"https://docs.jfrog.com/security/reference/runtime-security-restful-api/llms.txt",
	// The Governance families (#2537), baseline entries until their phases
	// author them. governance-lifecycle-api-reference is left out: it lists
	// one prose page, so it is a prose-only row of the catalogue.
	// P23: Evidence.
	"https://docs.jfrog.com/governance/reference/jfrog-artifactory-evidence-api/llms.txt",
	// P24: release bundles v2 and their promotion and distribution.
	"https://docs.jfrog.com/governance/reference/release-lifecycle-management-api/llms.txt",
	// P24: lifecycle stages. Its blocks carry the whole /access/api/v2 path
	// under an empty server path, so the keys fall under the Access root.
	"https://docs.jfrog.com/governance/reference/jfrog-platform-lifecycle-and-stages-api/llms.txt",
	// P25: AppTrust.
	"https://docs.jfrog.com/governance/reference/apptrust-service-api/llms.txt",
	// P25: Unified Policy.
	"https://docs.jfrog.com/governance/reference/jfrog-unified-policy-service-apis/llms.txt",
	// P25: Evaluation.
	"https://docs.jfrog.com/governance/reference/evaluation-service-api/llms.txt",
	// P26: the OneModel GraphQL gateway's two REST operations (#2542). The
	// schema behind them is not an OpenAPI operation.
	"https://docs.jfrog.com/integrations/reference/jfrog-platform-onemodel-api/llms.txt",
	// P40: user plugins (execute, retrieve, reload, build staging and
	// promotion).
	"https://docs.jfrog.com/integrations/reference/jfrog-artifactory-plugins-api/llms.txt",
	// jfrog-platform-ldap-api, jfrog-platform-permissions-api and
	// jfrog-platform-system-configuration-api are left out: by 2026-12-28
	// JFrog had taken down their indexes and every page they listed, so they
	// are withdrawn rows of the catalogue (#2788). The parity test fails if
	// JFrog lists one again or documents one of their operations anywhere.
	// jfrog-platform-workers-api is left out too: its index went the same
	// day and its one inventoried operation, List Code Samples, moved to the
	// REST APIs index above, so it is a duplicate row. Fetching it would
	// take the whole REST APIs section from the parent index a second time.
	// jfrog-platform-mission-control-api is left out: on 2026-12-19 each of
	// its 19 pages repeated, under a slug ending -1, an operation the REST
	// APIs index above already gives. It is a duplicate row of the
	// catalogue; fetching it would only give every /mc key two families.
}

// BaselineFile is the committed list of accepted gaps, relative to -api.
const BaselineFile = "parity-baseline.json"

// InventoryFile is the committed fact inventory, relative to -api. fetch also
// reads it for the pages each family had, which pick the family's section of
// the parent index when the family's own index fails.
const InventoryFile = "oracle-inventory.json"

// SourcesFile is the committed source catalogue, relative to -api: every
// family in Indexes, every family left out of it with the reason, and every
// path prefix the inventory's operations use. TestUnitSourceCatalogue holds
// it to Indexes, the inventory and api/src.
const SourcesFile = "oracle-sources.json"

// SiteIndex is the llms.txt of the whole docs site. fetch records the
// family indexes it lists, and the parity test fails while it lists one the
// source catalogue has no row for.
const SiteIndex = "https://docs.jfrog.com/llms.txt"

// siteIndex is what fetch reads the docs site's family list from. A
// variable so a test can point the command at a model of the site.
var siteIndex = SiteIndex

// findings receives the lines the commands print about the docs site's
// family list. A variable so a test can capture them.
var findings io.Writer = os.Stderr

// checkListed compares the families the docs site listed at the last fetch
// into cache with the rows of the source catalogue in the api directory.
func checkListed(cache, api string) error {
	cat, err := specoracle.ReadSources(filepath.Join(api, SourcesFile))
	if err != nil {
		return err
	}
	return specoracle.CheckListed(cache, cat.Catalogued())
}

// listedProblems writes each problem checkListed found to findings and
// returns their number. An uncatalogued family is written with its remedy;
// the parity job's log is searched for lines that start this way.
func listedProblems(cache, api string) int {
	err := checkListed(cache, api)
	if err == nil {
		return 0
	}
	errs := []error{err}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		errs = joined.Unwrap()
	}
	for _, e := range errs {
		var u *specoracle.UncataloguedError
		if errors.As(e, &u) {
			fmt.Fprintf(findings, "uncatalogued family: %s; add a row to api/%s, or make its withdrawn row fetched\n",
				u.Index, SourcesFile)
			continue
		}
		fmt.Fprintf(findings, "%v\n", e)
	}
	return len(errs)
}

// withdrawnProblems writes to findings each operation the catalogue calls
// withdrawn that the cache holds, and returns their number. A catalogue or
// cache that cannot be read is left to listedProblems and compare, which
// report it.
func withdrawnProblems(cache, api string) int {
	cat, err := specoracle.ReadSources(filepath.Join(api, SourcesFile))
	if err != nil {
		return 0
	}
	theirs, err := specoracle.Load(cache)
	if err != nil {
		return 0
	}
	joined, ok := cat.CheckWithdrawn(theirs).(interface{ Unwrap() []error })
	if !ok {
		return 0
	}
	for _, e := range joined.Unwrap() {
		fmt.Fprintf(findings, "%v; correct its row in api/%s\n", e, SourcesFile)
	}
	return len(joined.Unwrap())
}

// serviceBases maps each service under srcDir (one directory per service,
// each with an info.yaml) to the prefix its servers[0].url declares, so adding
// a service is a new directory, not a code change; scaffolded path keys are
// relative to that prefix.
func serviceBases(srcDir string) (map[string]string, error) {
	infos, err := filepath.Glob(filepath.Join(srcDir, "*", "info.yaml"))
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	bases := make(map[string]string, len(infos))
	for _, info := range infos {
		raw, err := os.ReadFile(info)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", info, err)
		}
		var doc struct {
			Servers []struct {
				URL string `yaml:"url"`
			} `yaml:"servers"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("parse %s: %w", info, err)
		}
		if len(doc.Servers) == 0 || doc.Servers[0].URL == "" {
			return nil, fmt.Errorf("%w: %s", errNoServer, info)
		}
		bases[filepath.Base(filepath.Dir(info))] = doc.Servers[0].URL
	}
	return bases, nil
}

// specFiles lists the bundled specs in apiDir, sorted for stable reports.
func specFiles(apiDir string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(apiDir, "*.openapi.yaml"))
	if err != nil {
		return nil, fmt.Errorf("list specs: %w", err)
	}
	sort.Strings(files)
	return files, nil
}

var (
	errUsage = errors.New(
		"usage: specoracle fetch|report|baseline|inventory|scaffold [flags]",
	)
	errUnknownService  = errors.New("scaffold: -service must name a directory under -src")
	errNoServer        = errors.New("info.yaml declares no servers[0].url")
	errScaffoldOut     = errors.New("scaffold: -out is required")
	errBaselineUpdate  = errors.New("baseline: pass -update to rewrite")
	errIncompleteCache = errors.New(
		"the oracle cache lacks an API family; run make oracle-fetch again",
	)
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "specoracle:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	cache := fs.String("cache", ".specoracle", "cache directory (gitignored)")
	api := fs.String("api", "api", "directory holding the authored specs and the baseline")
	src := fs.String("src", "api/src", "directory holding one sub-directory per service (scaffold)")
	update := fs.Bool("update", false, "baseline: rewrite the file from the current report")
	family := fs.String("family", "", "scaffold: cache family (index slug) to scaffold")
	service := fs.String("service", "", "scaffold: artifactory, access or event")
	out := fs.String("out", "", "scaffold: output fragment path; inventory: markdown path")
	skip := fs.String(
		"skip-schemas",
		"ErrorResponse",
		"scaffold: comma-separated schema names the service already defines",
	)
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	switch args[0] {
	case "inventory":
		// The inventory is committed and fetch reads it for the pages each
		// family had, so one written without a family would also take that
		// family's fallback away.
		if err := specoracle.CheckFamilies(*cache); err != nil {
			return fmt.Errorf("%w\n%w", errIncompleteCache, err)
		}
		inv, err := specoracle.BuildInventory(*cache)
		if err != nil {
			return err
		}
		jsonPath := filepath.Join(*api, InventoryFile)
		if err := inv.WriteJSON(jsonPath); err != nil {
			return err
		}
		md := *out
		if md == "" {
			md = filepath.Join("docs", "research", "14-data-model-inventory.md")
		}
		if err := inv.WriteMarkdown(md); err != nil {
			return err
		}
		fmt.Printf("inventory: %d pages, %d operations, %d schemas -> %s, %s\n",
			inv.Pages, len(inv.Operations), len(inv.Schemas), jsonPath, md)
		return nil
	case "scaffold":
		bases, err := serviceBases(*src)
		if err != nil {
			return err
		}
		base, ok := bases[*service]
		if !ok {
			return fmt.Errorf("%w: %q", errUnknownService, *service)
		}
		if *out == "" {
			return errScaffoldOut
		}
		res, err := specoracle.Scaffold(specoracle.ScaffoldOptions{
			CacheDir:    *cache,
			Family:      *family,
			ServiceBase: base,
			SkipSchemas: strings.Split(*skip, ","),
		})
		if err != nil {
			return err
		}
		if err := os.WriteFile(*out, res.YAML, 0o600); err != nil {
			return fmt.Errorf("write %s: %w", *out, err)
		}
		fmt.Printf("scaffold: %d operations, %d schemas -> %s\n", res.Operations, res.Schemas, *out)
		for from, to := range res.Renamed {
			fmt.Printf("  renamed %s -> %s (shape differs elsewhere)\n", from, to)
		}
		for _, s := range res.Skipped {
			fmt.Printf("  skipped (outside %s): %s\n", base, s)
		}
		return nil
	case "fetch":
		known, err := specoracle.KnownPages(filepath.Join(*api, InventoryFile))
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		m, err := specoracle.Fetch(ctx, specoracle.FetchOptions{
			Indexes:   Indexes,
			CacheDir:  *cache,
			Known:     known,
			SiteIndex: siteIndex,
		})
		if err != nil {
			return err
		}
		failed := fetchProblems(os.Stderr, m) + listedProblems(*cache, *api) +
			withdrawnProblems(*cache, *api)
		fmt.Printf(
			"fetched %d pages, %d OpenAPI blocks, %d failures, cache %s\n",
			len(m.Entries),
			m.Blocks(),
			failed,
			*cache,
		)
		// The cache is kept so it can be looked at, and the parity test
		// fails on it, naming the same families.
		if err := specoracle.CheckFamilies(*cache); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
		}
		return nil
	case "report", "baseline":
		families := specoracle.CheckFamilies(*cache)
		report, err := compare(*cache, *api)
		if err != nil {
			return err
		}
		if args[0] == "report" {
			if families != nil {
				fmt.Fprintf(os.Stderr, "%v\n%v\n", errIncompleteCache, families)
			}
			listedProblems(*cache, *api)
			withdrawnProblems(*cache, *api)
			fmt.Print(report.String())
			return nil
		}
		path := filepath.Join(*api, BaselineFile)
		if !*update {
			return fmt.Errorf("%w: %s", errBaselineUpdate, path)
		}
		// Rewriting the baseline from such a cache would delete every gap
		// it records for the missing family.
		if families != nil {
			return fmt.Errorf("%w\n%w", errIncompleteCache, families)
		}
		if err := report.WriteBaseline(path); err != nil {
			return err
		}
		fmt.Printf(
			"wrote %s: %d missing, %d divergent\n",
			path,
			len(report.Missing),
			len(report.Divergent),
		)
		return nil
	default:
		return fmt.Errorf("%w: %q", errUsage, args[0])
	}
}

// fetchProblems writes each family and page problem of m to w and returns
// the number of failures among them. A family whose full definition was
// verified (Discovery) is that family's current publication, so its retired
// index is written as a note and is not a failure. A parent-index section
// stands in on page overlap alone and still counts: it asks for the rename
// to be followed in Indexes.
func fetchProblems(w io.Writer, m specoracle.Manifest) int {
	failed := 0
	for _, fam := range m.Families {
		switch {
		case fam.Error == "":
		case fam.Discovery != "" && fam.Source != "":
			fmt.Fprintf(w, "  note: %s: %s; its full definition %q in %s stands in\n",
				fam.Family, fam.Error, fam.Section, fam.Source)
		case fam.Source != "":
			failed++
			fmt.Fprintf(w, "  %s: %s; took its pages from %q in %s\n",
				fam.Family, fam.Error, fam.Section, fam.Source)
		default:
			failed++
			fmt.Fprintf(w, "  %s: %s\n", fam.Family, fam.Error)
		}
	}
	for _, e := range m.Entries {
		if e.Error != "" {
			failed++
			fmt.Fprintf(w, "  %s: %s\n", e.URL, e.Error)
		}
	}
	return failed
}

func compare(cache, api string) (specoracle.Report, error) {
	theirs, err := specoracle.Load(cache)
	if err != nil {
		return specoracle.Report{}, fmt.Errorf(
			"load cache %s (run specoracle fetch first): %w",
			cache,
			err,
		)
	}
	paths, err := specFiles(api)
	if err != nil {
		return specoracle.Report{}, err
	}
	ours, err := specoracle.LoadOurs(paths...)
	if err != nil {
		return specoracle.Report{}, err
	}
	return specoracle.Compare(theirs, ours), nil
}

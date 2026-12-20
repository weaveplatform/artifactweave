package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/weaveplatform/artifactweave/internal/devtools/openapi31"
	"github.com/weaveplatform/artifactweave/internal/devtools/specoracle"
)

const (
	modulePath  = "github.com/weaveplatform/artifactweave/"
	kinModule   = "github.com/getkin/kin-openapi"
	sharedKey   = "components-shared"
	specSource  = "api/src"
	genPaths    = "internal/platform/gen"
	clientPaths = "pkg/client"
	opTable     = "internal/platform/gen/operations/operations.gen.go"
	// h5App is the ticket's list of internal/app tests that read the bundled
	// specs or drive a generated client. A name is never dropped because it
	// fails: a failure is the trial's finding.
	h5App = "^(TestAccOpenAPIFieldDescriptions|TestAccOpenAPIDescriptionsDescribeContract|" +
		"TestAccHandwrittenRoutesNotGenerated|TestAccHandwrittenRoutesServed|TestAccStubsAndEnvelopes|" +
		"TestAccUnimplementedOperationsAnswer501|TestAccStatusTable|TestAccStatusTableCoversImplemented|" +
		"TestAccAPIReliabilityLedger|TestUnitDomainConvertersMatchBundledSchemas|" +
		"TestAccAccessPermissionPayloadMatchesBundledSchema|TestAccRouterLoggerLifecycle|" +
		"TestAccRuntimeLoggerControls)$"
)

// h5Packages are the packages whose every test runs.
var h5Packages = []string{
	"./api/...", "./internal/devtools/...", "./tools/...", "./internal/federation/adapters/peer/...",
}

var (
	errUsage      = errors.New("usage: openapi31trial convert|run|check [flags]")
	errRefused    = errors.New("fragments were refused")
	errNoPin      = errors.New("the Makefile has no OAPI_CODEGEN pin")
	errNoVersion  = errors.New("no tagged release listed")
	errNoKin      = errors.New("go.mod does not require kin-openapi")
	errNoServices = errors.New("no service under api/src")
	errDiffers    = errors.New("the committed results do not reproduce")
	errInvalid    = errors.New("a bundled document is not valid")

	pinForm  = regexp.MustCompile(`(?m)^OAPI_CODEGEN\s*:=\s*(\S+)\s*$`)
	kinForm  = regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(kinModule) + `\s+(v\S+)`)
	goFile   = regexp.MustCompile(`(?m)^(?:vet: )?((?:\.\.?/)?[A-Za-z0-9_./-]+\.go):([0-9]+)`)
	generate = regexp.MustCompile(`(?m)^generate (\S+)$`)
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := dispatch(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "openapi31trial:", err)
		os.Exit(1)
	}
}

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func dispatch(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	fl := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "convert":
		src := fl.String("src", specSource, "directory of spec fragments to convert")
		unwrap := fl.Bool("unwrap", false, "also unwrap allOf wrappers of one bare $ref (W1)")
		write := fl.Bool("w", false, "write the converted fragments in place")
		if err := fl.Parse(args[1:]); err != nil {
			return fmt.Errorf("convert: %w", err)
		}
		return convertCommand(*src, *unwrap, *write)
	case "run", "check":
		out := fl.String("out", "", "the results file")
		var generators stringList
		kin := ""
		if args[0] == "run" {
			fl.Var(&generators, "generator", "generator module@version to try; repeat for several")
			fl.StringVar(&kin, "kin-openapi", "", "kin-openapi version for the H2 retry")
		}
		if err := fl.Parse(args[1:]); err != nil {
			return fmt.Errorf("%s: %w", args[0], err)
		}
		if *out == "" {
			return errUsage
		}
		if args[0] == "check" {
			return check(ctx, *out)
		}
		return trial(ctx, *out, generators, kin)
	case "validate":
		// Not for people: the H2 retry runs it inside the worktree, where it
		// is built against the kin-openapi version that go get put there.
		dir := fl.String("api", "api", "directory holding the bundled specs")
		if err := fl.Parse(args[1:]); err != nil {
			return fmt.Errorf("validate: %w", err)
		}
		services, err := servicesOf(".")
		if err != nil {
			return err
		}
		if failure := validate(*dir, services); failure != "" {
			fmt.Println("H2 fail " + failure)
			return errInvalid
		}
		fmt.Println("H2 pass")
		return nil
	}
	return errUsage
}

// convertTree converts every YAML fragment under src and returns the edits
// per service and the refusals as "<file>:<line> <key>", in file order. With
// write unset nothing is written.
func convertTree(src, shown string, unwrap, write bool) (map[string]openapi31.Edits, []string, error) {
	edits := map[string]openapi31.Edits{}
	var refused []string
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".yaml" {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return fmt.Errorf("convert: %w", err)
		}
		rel = filepath.ToSlash(rel)
		service, _, nested := strings.Cut(rel, "/")
		if !nested {
			service = strings.TrimSuffix(rel, ".yaml")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("convert: %w", err)
		}
		out, n, err := openapi31.Convert(data, openapi31.Options{Unwrap: unwrap})
		total := edits[service]
		total.Add(n)
		edits[service] = total
		var refusal *openapi31.RefusalError
		switch {
		case errors.As(err, &refusal):
			refused = append(refused, fmt.Sprintf("%s/%s:%d %s", shown, rel, refusal.Line, refusal.Key))
		case err != nil:
			refused = append(refused, fmt.Sprintf("%s/%s:0 parse", shown, rel))
		case write && !bytes.Equal(out, data):
			if err := os.WriteFile(path, out, 0o600); err != nil {
				return fmt.Errorf("convert: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("convert: %w", err)
	}
	return edits, refused, nil
}

func convertCommand(src string, unwrap, write bool) error {
	edits, refused, err := convertTree(src, filepath.ToSlash(filepath.Clean(src)), unwrap, write)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(edits))
	for name := range edits {
		names = append(names, name)
	}
	sort.Strings(names)
	var total openapi31.Edits
	for _, name := range names {
		e := edits[name]
		total.Add(e)
		fmt.Printf("%-20s N1=%d N2=%d N3=%d N4=%d W1=%d\n", name, e.N1, e.N2, e.N3, e.N4, e.W1)
	}
	fmt.Printf("%-20s N1=%d N2=%d N3=%d N4=%d W1=%d\n", "total", total.N1, total.N2, total.N3, total.N4, total.W1)
	for _, r := range refused {
		fmt.Println("refused:", r)
	}
	if len(refused) > 0 {
		return errRefused
	}
	return nil
}

// command runs a child with GOWORK=off and returns what it printed. Standard
// output and standard error are kept apart: go test -json is read from the
// first alone.
func command(ctx context.Context, dir, name string, args ...string) (stdout, all []byte, err error) {
	//nolint:gosec // G204: the tool runs git, go and make with arguments it builds itself.
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	var out, both bytes.Buffer
	cmd.Stdout = io.MultiWriter(&out, &both)
	cmd.Stderr = &both
	err = cmd.Run()
	return out.Bytes(), both.Bytes(), err
}

func servicesOf(root string) ([]string, error) {
	infos, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(specSource), "*", "info.yaml"))
	if err != nil {
		return nil, fmt.Errorf("services: %w", err)
	}
	if len(infos) == 0 {
		return nil, errNoServices
	}
	services := make([]string, 0, len(infos))
	for _, p := range infos {
		services = append(services, filepath.Base(filepath.Dir(p)))
	}
	sort.Strings(services)
	return services, nil
}

// newest is the highest tagged release of a module. It is asked for once, at
// the start of a run without version flags, and recorded: the check never
// asks, so a later release cannot fail it.
func newest(ctx context.Context, root, module string) (string, error) {
	out, all, err := command(ctx, root, "go", "list", "-m", "-versions", module)
	if err != nil {
		return "", fmt.Errorf("go list -m -versions %s: %w: %s", module, err, firstLine(all))
	}
	fields := strings.Fields(string(out))
	for i := len(fields) - 1; i > 0; i-- {
		if !strings.Contains(fields[i], "-") {
			return fields[i], nil
		}
	}
	return "", fmt.Errorf("%s: %w", module, errNoVersion)
}

func firstLine(b []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	return strings.TrimSpace(line)
}

func trial(ctx context.Context, out string, generators []string, kin string) error {
	rootOut, all, err := command(ctx, ".", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("git rev-parse: %w: %s", err, firstLine(all))
	}
	root := strings.TrimSpace(string(rootOut))
	res := openapi31.Results{Runs: []openapi31.Run{}}
	if res.Services, err = servicesOf(root); err != nil {
		return err
	}
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return fmt.Errorf("go.mod: %w", err)
	}
	m := kinForm.FindSubmatch(mod)
	if m == nil {
		return errNoKin
	}
	res.GeneratedWith.KinOpenAPI = string(m[1])
	version, all, err := command(ctx, root, "go", "env", "GOVERSION")
	if err != nil {
		return fmt.Errorf("go env: %w: %s", err, firstLine(all))
	}
	res.GeneratedWith.Go = strings.TrimSpace(string(version))

	if len(generators) == 0 {
		makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
		if err != nil {
			return fmt.Errorf("makefile: %w", err)
		}
		pin := pinForm.FindSubmatch(makefile)
		if pin == nil {
			return errNoPin
		}
		pinned := string(pin[1])
		pkg, _, _ := strings.Cut(pinned, "@")
		module, _, _ := strings.Cut(pkg, "/cmd/")
		latest, err := newest(ctx, root, module)
		if err != nil {
			return err
		}
		generators = []string{pinned}
		if next := pkg + "@" + latest; next != pinned {
			generators = append(generators, next)
		}
	}
	if kin == "" {
		if kin, err = newest(ctx, root, kinModule); err != nil {
			return err
		}
	}
	res.Generators, res.KinOpenAPINewest = generators, kin

	for _, generator := range generators {
		for _, variant := range openapi31.Variants() {
			fmt.Fprintf(os.Stderr, "openapi31trial: %s %s\n", generator, variant)
			run, err := runOne(ctx, root, res.Services, generator, variant, kin)
			if err != nil {
				return fmt.Errorf("%s %s: %w", generator, variant, err)
			}
			res.Runs = append(res.Runs, run)
		}
	}
	var buf bytes.Buffer
	if err := res.WriteJSON(&buf); err != nil {
		return fmt.Errorf("results: %w", err)
	}
	if err := os.WriteFile(out, buf.Bytes(), 0o600); err != nil {
		return fmt.Errorf("results: %w", err)
	}
	return nil
}

// trialTree is the discarded worktree of one run beside the repository it
// was taken from.
type trialTree struct {
	root, wt  string
	services  []string
	generator string
}

// runOne converts, generates, builds and tests one worktree. It returns an
// error only when the trial itself cannot run; a failed criterion is a
// result.
func runOne(ctx context.Context, root string, services []string, generator, variant, kin string) (openapi31.Run, error) {
	run := openapi31.Run{Generator: generator, Variant: variant, Criteria: map[string]openapi31.Criterion{}}
	// Outside the repository, or go build ./... there would see the copy. The
	// path is the same for every run: the go build cache keys a compiled
	// package by its directory, so a fresh directory per run would compile
	// the whole module again for each generator and variant. One trial at a
	// time per machine follows from it.
	tmp := filepath.Join(os.TempDir(), "openapi31trial")
	wt := filepath.Join(tmp, "wt")
	// The worktree goes even when the run is cancelled, so the removal does
	// not take the run's context. It runs first as well, for the worktree a
	// killed run left behind.
	remove := func() {
		quiet := context.WithoutCancel(ctx)
		_, _, _ = command(quiet, root, "git", "worktree", "remove", "--force", wt)
		_ = os.RemoveAll(tmp)
	}
	remove()
	defer remove()
	if err := os.MkdirAll(tmp, 0o750); err != nil {
		return run, fmt.Errorf("temporary directory: %w", err)
	}
	// --force takes a path git still lists for a directory that is gone; no
	// other worktree's record is touched, as a prune would.
	if _, all, err := command(ctx, root, "git", "worktree", "add", "--force", "--detach", wt, "HEAD"); err != nil {
		return run, fmt.Errorf("git worktree add: %w: %s", err, firstLine(all))
	}
	t := trialTree{root: root, wt: wt, services: services, generator: generator}

	edits, refused, err := convertTree(
		filepath.Join(wt, filepath.FromSlash(specSource)), specSource, variant == openapi31.VariantUnwrapped, true,
	)
	if err != nil {
		return run, err
	}
	run.Edits = edits
	run.Criteria["H1"] = criterion(refused)

	run.Criteria["H3"] = t.generate(ctx)
	run.Criteria["H2"] = criterion(nonEmpty(validate(filepath.Join(wt, "api"), services)))
	if !run.Criteria["H2"].Pass {
		retry := t.validateWithNewest(ctx, kin)
		run.H2WithNewestKinOpenAPI = &retry
	}
	var changes []openapi31.Change
	run.Criteria["H4"], changes = t.build(ctx)
	run.ChangesRequired = append(run.ChangesRequired, changes...)
	run.Criteria["H5"], changes = t.test(ctx)
	run.ChangesRequired = append(run.ChangesRequired, changes...)
	run.Criteria["H6"] = t.parity()
	if run.Criteria["H7"], err = t.stubs(); err != nil {
		return run, err
	}
	numstat, all, err := command(ctx, wt, "git", "diff", "--numstat", "--", genPaths, clientPaths)
	if err != nil {
		return run, fmt.Errorf("git diff: %w: %s", err, firstLine(all))
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(numstat)), "\n") {
		if f := strings.Split(line, "\t"); len(f) == 3 {
			// A binary file has "-" for both counts; the generated code has none.
			added, _ := strconv.Atoi(f[0])
			removed, _ := strconv.Atoi(f[1])
			run.GeneratedDiff = append(run.GeneratedDiff, openapi31.FileDiff{Path: f[2], Added: added, Removed: removed})
		}
	}
	run.Finish()
	return run, ctx.Err()
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

func criterion(failures []string) openapi31.Criterion {
	if len(failures) == 0 {
		return openapi31.Passed()
	}
	return openapi31.Failed(failures[0])
}

// generate is H3: make generate with the generator under trial. A failure is
// named by service and configuration, and as a download or a generation: the
// generator is fetched and built first, so a proxy fault is not read as the
// generator refusing 3.1.
func (t trialTree) generate(ctx context.Context) openapi31.Criterion {
	first := t.services[0]
	downloaded := false
	for range 3 {
		if _, _, err := command(ctx, t.wt, "go", "run", t.generator, "-version"); err == nil {
			downloaded = true
			break
		}
	}
	if !downloaded {
		return openapi31.Failed(fmt.Sprintf("%s api/oapi-server-%s.yaml download", first, first))
	}
	_, all, err := command(ctx, t.wt, "make", "generate", "OAPI_CODEGEN="+t.generator)
	if err == nil {
		return openapi31.Passed()
	}
	// make generate echoes "generate <service>" before each service and stops
	// at the first failure; the step that failed is found by running the
	// service's steps again, one at a time.
	echoes := generate.FindAllSubmatch(all, -1)
	if len(echoes) == 0 {
		return openapi31.Failed("tools/openapi-bundle generate")
	}
	s := string(echoes[len(echoes)-1][1])
	for _, kind := range []string{"server", "client"} {
		config := fmt.Sprintf("api/oapi-%s-%s.yaml", kind, s)
		if _, _, err := command(ctx, t.wt, "go", "run", t.generator, "-config", config, "api/"+s+".openapi.yaml"); err != nil {
			return openapi31.Failed(fmt.Sprintf("%s %s generate", s, config))
		}
	}
	server := genPaths + "/" + s + "/server.gen.go"
	if _, _, err := command(ctx, t.wt, "go", "run", "./tools/stubgen", server); err != nil {
		return openapi31.Failed(s + " tools/stubgen generate")
	}
	return openapi31.Failed("tools/optable generate")
}

// validate is H2: each bundled document loads and validates in kin-openapi,
// as the server's loadEmbeddedSpec does at start-up. It returns "" or the
// first failure as "<service> <first line of the error>".
func validate(dir string, services []string) string {
	for _, s := range services {
		raw, err := os.ReadFile(filepath.Join(dir, s+".openapi.yaml"))
		if err != nil {
			return s + " no bundled document"
		}
		doc, err := openapi3.NewLoader().LoadFromData(raw)
		if err == nil {
			err = doc.Validate(context.Background())
		}
		if err != nil {
			line, _, _ := strings.Cut(err.Error(), "\n")
			return s + " " + strings.TrimSpace(line)
		}
	}
	return ""
}

// validateWithNewest repeats H2 with the recorded newest kin-openapi. go.mod
// and go.sum are put back so H4 and H5 build what the repository pins.
func (t trialTree) validateWithNewest(ctx context.Context, kin string) openapi31.Criterion {
	defer func() { _, _, _ = command(ctx, t.wt, "git", "checkout", "--", "go.mod", "go.sum") }()
	if _, _, err := command(ctx, t.wt, "go", "get", kinModule+"@"+kin); err != nil {
		return openapi31.Failed("go get " + kinModule + "@" + kin)
	}
	out, _, _ := command(ctx, t.wt, "go", "run", "./tools/openapi31trial", "validate", "-api", "api")
	last := firstLine(out)
	switch {
	case last == "H2 pass":
		return openapi31.Passed()
	case strings.HasPrefix(last, "H2 fail "):
		return openapi31.Failed(strings.TrimPrefix(last, "H2 fail "))
	}
	return openapi31.Failed("go run ./tools/openapi31trial")
}

// build is H4: go build and go vet over the module. The failure is the first
// "<file>:<line>" either prints; every file named is a path that would need
// a hand edit.
func (t trialTree) build(ctx context.Context) (openapi31.Criterion, []openapi31.Change) {
	for _, step := range []string{"build", "vet"} {
		_, all, err := command(ctx, t.wt, "go", step, "./...")
		if err == nil {
			continue
		}
		var changes []openapi31.Change
		seen := map[string]bool{}
		for _, m := range goFile.FindAllSubmatch(all, -1) {
			file := filepath.ToSlash(filepath.Clean(string(m[1])))
			if seen[file] || strings.HasPrefix(file, "..") {
				continue
			}
			seen[file] = true
			changes = append(changes, openapi31.Change{Path: file, Criterion: "H4", Reason: file + ":" + string(m[2])})
		}
		if len(changes) == 0 {
			return openapi31.Failed("go " + step), nil
		}
		return openapi31.Failed(changes[0].Reason), changes
	}
	return openapi31.Passed(), nil
}

// testEvent is the part of a go test -json line the trial reads.
type testEvent struct {
	Action      string `json:"Action"`
	Package     string `json:"Package"`
	Test        string `json:"Test"`
	FailedBuild string `json:"FailedBuild"`
}

// test is H5: the tests that read the specs or use the generated clients. A
// failure is "<package> <TestName>", the first in package then name order.
func (t trialTree) test(ctx context.Context) (openapi31.Criterion, []openapi31.Change) {
	type failure struct{ pkg, test string }
	var failures []failure
	ran := true
	for _, args := range [][]string{h5Packages, {"./internal/app/", "-run", h5App}} {
		out, _, err := command(ctx, t.wt, "go", append([]string{"test", "-json", "-count=1"}, args...)...)
		failed := map[string]bool{}
		var packages []testEvent
		sc := bufio.NewScanner(bytes.NewReader(out))
		sc.Buffer(nil, 16<<20)
		for sc.Scan() {
			var ev testEvent
			if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Action != "fail" {
				continue
			}
			pkg := strings.TrimPrefix(ev.Package, modulePath)
			switch {
			case ev.Test == "":
				ev.Package = pkg
				packages = append(packages, ev)
			case !strings.Contains(ev.Test, "/"):
				failed[pkg] = true
				failures = append(failures, failure{pkg, ev.Test})
			}
		}
		// A package that fails with no failing test did not build, or ended
		// before a test reported.
		for _, ev := range packages {
			switch {
			case failed[ev.Package]:
			case ev.FailedBuild != "":
				failures = append(failures, failure{ev.Package, "[build]"})
			default:
				failures = append(failures, failure{ev.Package, "[package]"})
			}
		}
		if err != nil && len(packages) == 0 {
			ran = false
		}
	}
	if len(failures) == 0 {
		if !ran {
			return openapi31.Failed("go test"), nil
		}
		return openapi31.Passed(), nil
	}
	sort.Slice(failures, func(a, b int) bool {
		if failures[a].pkg != failures[b].pkg {
			return failures[a].pkg < failures[b].pkg
		}
		return failures[a].test < failures[b].test
	})
	changes := make([]openapi31.Change, 0, len(failures))
	for _, f := range failures {
		changes = append(changes, openapi31.Change{
			Path: t.testFile(f.pkg, f.test), Criterion: "H5", Reason: f.pkg + " " + f.test,
		})
	}
	return openapi31.Failed(changes[0].Reason), changes
}

// testFile is the file that declares a test, or its package's directory.
func (t trialTree) testFile(pkg, test string) string {
	files, _ := filepath.Glob(filepath.Join(t.wt, filepath.FromSlash(pkg), "*_test.go"))
	sort.Strings(files)
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err == nil && bytes.Contains(data, []byte("\nfunc "+test+"(")) {
			return pkg + "/" + filepath.Base(file)
		}
	}
	return pkg
}

func (t trialTree) bundles(root string) []string {
	paths := make([]string, 0, len(t.services))
	for _, s := range t.services {
		paths = append(paths, filepath.Join(root, "api", s+".openapi.yaml"))
	}
	return paths
}

// parity is H6: the parity oracle loads the same operations from the
// converted bundles as from the repository's, and the operation table is
// byte-identical. The failure is the first differing operation key.
func (t trialTree) parity() openapi31.Criterion {
	ours, err := specoracle.LoadOurs(t.bundles(t.root)...)
	if err != nil {
		return openapi31.Failed("specoracle.LoadOurs repository")
	}
	theirs, err := specoracle.LoadOurs(t.bundles(t.wt)...)
	if err != nil {
		return openapi31.Failed("specoracle.LoadOurs")
	}
	keys := make([]string, 0, len(ours.Ops))
	for key := range ours.Ops {
		keys = append(keys, key)
	}
	for key := range theirs.Ops {
		if _, ok := ours.Ops[key]; !ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		a, inA := ours.Ops[key]
		b, inB := theirs.Ops[key]
		if !inA || !inB || !reflect.DeepEqual(a, b) {
			return openapi31.Failed(key)
		}
	}
	before, errA := os.ReadFile(filepath.Join(t.root, filepath.FromSlash(opTable)))
	after, errB := os.ReadFile(filepath.Join(t.wt, filepath.FromSlash(opTable)))
	if errA != nil || errB != nil || !bytes.Equal(before, after) {
		return openapi31.Failed("operations.gen.go")
	}
	return openapi31.Passed()
}

// stubs is H7: each service's unimplemented.gen.go declares the same methods
// in both trees. The failure is "<service> <method>" of the first method in
// one set only.
func (t trialTree) stubs() (openapi31.Criterion, error) {
	for _, s := range t.services {
		rel := filepath.Join(filepath.FromSlash(genPaths), s, "unimplemented.gen.go")
		before, err := methods(filepath.Join(t.root, rel))
		if err != nil {
			return openapi31.Criterion{}, fmt.Errorf("%s: %w", filepath.ToSlash(rel), err)
		}
		// A file the converted tree could not generate, or one that does not
		// parse, has no methods: every method is then in one set only.
		after, _ := methods(filepath.Join(t.wt, rel))
		names := make([]string, 0, len(before)+len(after))
		for name := range before {
			names = append(names, name)
		}
		for name := range after {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if before[name] != after[name] {
				return openapi31.Failed(s + " " + name), nil
			}
		}
	}
	return openapi31.Passed(), nil
}

func methods(path string) (map[string]bool, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	names := map[string]bool{}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv != nil {
			names[fn.Name.Name] = true
		}
	}
	return names, nil
}

// check reruns the trial with the versions the committed results record and
// fails when the results differ.
func check(ctx context.Context, out string) error {
	want, err := os.ReadFile(out)
	if err != nil {
		return fmt.Errorf("check: %w", err)
	}
	res, err := openapi31.ReadResults(bytes.NewReader(want))
	if err != nil {
		return fmt.Errorf("check: %w", err)
	}
	tmp, err := os.MkdirTemp("", "openapi31trial-check-")
	if err != nil {
		return fmt.Errorf("check: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	again := filepath.Join(tmp, filepath.Base(out))
	if err := trial(ctx, again, res.Generators, res.KinOpenAPINewest); err != nil {
		return err
	}
	got, err := os.ReadFile(again)
	if err != nil {
		return fmt.Errorf("check: %w", err)
	}
	if bytes.Equal(want, got) {
		fmt.Printf("openapi31trial: %s reproduces\n", out)
		return nil
	}
	diff, _, _ := command(ctx, ".", "git", "diff", "--no-index", "--no-color", "--", out, again)
	_, _ = os.Stdout.Write(diff)
	return errDiffers
}

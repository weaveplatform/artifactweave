package main

import (
	"archive/tar"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityguard"
	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
)

func main() {
	check := flag.Bool("check", false, "verify the committed inventory, the guards and the Markdown without writing them")
	dir := flag.String("dir", "docs/implementation/capability-inventory", "inventory directory")
	output := flag.String("output", "docs/implementation/capability-gaps.md", "generated Markdown")
	root := flag.String("root", ".", "repository root that paths in the inventory are resolved against")
	next := flag.String("next", "", "print the next free gap ID of this `AREA` and exit")
	sync := flag.String("sync", "", "create and refresh the rows of this `KIND` from its source (formats, operations or parity) and exit")
	base := flag.String("base", "", "with -check: the `commit` to compare the inventory and the unmapped lists with; empty skips the comparisons")
	writeUnmapped := flag.String("write-unmapped", "", "rewrite the unmapped `LIST` (gaps or clients) from the items with no mapped row and exit")
	providerSchema := flag.String(
		"provider-schema",
		"",
		"reduce this `FILE`, the output of terraform providers schema -json, to the name list under -root; with -check only compare",
	)
	providerVersions := flag.String("provider-versions", "", "with -provider-schema: the pinned `VERSIONS`, artifactory=<v>,platform=<v>,project=<v>")
	jfCommands := flag.String(
		"jf-commands",
		"",
		"walk the command tree of the jf binary at this `PATH` and write "+capabilityinventory.JFCommandsFile+" under -dir; with -check only compare",
	)
	flag.Parse()
	baseGiven := false
	flag.Visit(func(f *flag.Flag) { baseGiven = baseGiven || f.Name == "base" })

	var problems []capabilityinventory.Problem
	switch {
	case *sync != "":
		if err := capabilityinventory.Sync(*dir, *root, *sync); err != nil {
			fail(err)
		}
		return
	case *next != "":
		inv, found := capabilityinventory.Load(*dir)
		id, err := capabilityinventory.NextID(inv, *next)
		if err != nil {
			// An unreadable register is the likelier cause of an unknown
			// area than a mistyped one, so its problems are printed first.
			report(found)
			fail(err)
		}
		fmt.Println(id)
		return
	case *providerSchema != "":
		// A mode of its own: the Terraform job has the providers, and holds
		// the committed name list to them. It runs no inventory rule and no
		// guard, so it neither needs nor takes -base.
		if baseGiven {
			fail(errBaseWithSchema)
		}
		problems = providerNames(*providerSchema, *providerVersions, *root, *check)
	case *jfCommands != "":
		// Like -provider-schema: the acceptance job has the pinned binary and
		// holds the committed list to it, and nothing else is checked.
		if baseGiven {
			fail(errBaseWithJF)
		}
		problems = jfCommandList(*jfCommands, *dir, *check)
	case *writeUnmapped != "":
		// A list written from a partial read would drop the rows that were
		// not read and list their items as unmapped.
		inv, found := capabilityinventory.Load(*dir)
		if len(found) != 0 {
			report(found)
			os.Exit(1)
		}
		items, err := guardItems(*writeUnmapped, *root)
		if err != nil {
			fail(err)
		}
		if err := capabilityguard.WriteList(*dir, *writeUnmapped, capabilityguard.Unmapped(inv, items)); err != nil {
			fail(err)
		}
		return
	case *check:
		problems = checkAll(*dir, *output, *root, baseGiven, *base)
	default:
		// The rewrite reports what -check would of the inventory's own
		// rules, so a row a guard's list excuses is not a problem here either.
		lists, err := capabilityguard.ReadLists(*dir)
		if err != nil {
			fail(err)
		}
		if problems, err = capabilityinventory.Generate(*dir, *output, *root, capabilityguard.Listed(lists)); err != nil {
			fail(err)
		}
	}
	if len(problems) != 0 {
		report(problems)
		os.Exit(1)
	}
}

// checkAll is -check: the inventory's own rules with the guards' lists as
// the predicate, then each guard, the form of the change log, and the
// comparisons with the base (changes that need a record, list growth) when
// -base names a commit.
func checkAll(dir, output, root string, baseGiven bool, base string) []capabilityinventory.Problem {
	lists, err := capabilityguard.ReadLists(dir)
	if err != nil {
		fail(err)
	}
	problems := capabilityinventory.Check(dir, output, root, capabilityguard.Listed(lists))
	inv, _ := capabilityinventory.Load(dir)
	items, err := capabilityguard.GapItems(root)
	if err != nil {
		fail(err)
	}
	problems = append(problems, capabilityguard.Check(inv, items, lists)...)
	clients, err := capabilityguard.ReadClientSources(root)
	if err != nil {
		fail(err)
	}
	problems = append(problems, capabilityguard.CheckClients(inv, clients, lists)...)

	compare, notice, err := capabilityguard.BaseMode(baseGiven, base)
	if err != nil {
		fail(err)
	}
	if notice != "" {
		fmt.Fprintln(os.Stderr, notice)
	}
	var baseInv capabilityinventory.Inventory
	var baseLog []capabilityguard.Change
	if compare {
		baseInv, baseLog = inventoryAtBase(dir, base)
	}
	problems = append(problems, capabilityguard.CheckChanges(
		compare, root, filepath.Join(dir, capabilityguard.ChangesFile), baseInv, inv, baseLog,
	)...)
	if compare {
		before := map[string][]string{}
		for _, name := range capabilityguard.ListNames {
			data, present, err := showAtBase(dir, base, capabilityguard.ListFile(name))
			if err != nil {
				fail(err)
			}
			if !present {
				continue
			}
			keys, err := capabilityguard.ParseList(name, data)
			if err != nil {
				fail(fmt.Errorf("at %s: %w", base, err))
			}
			before[name] = keys
		}
		problems = append(problems, capabilityguard.Growth(before, lists, derivedAtBase(root, base, baseInv))...)
	}
	return problems
}

// inventoryAtBase loads the inventory directory and the change log as the
// commit base has them. A directory or a log the commit lacks is empty: the
// pull request that adds either has a base without it.
func inventoryAtBase(dir, base string) (capabilityinventory.Inventory, []capabilityguard.Change) {
	// #nosec G204 -- as in showAtBase: the developer's own checkout and -base.
	list := exec.Command("git", "-C", dir, "ls-tree", "-r", "--name-only", base, "--", ".")
	list.Stderr = os.Stderr
	names, err := list.Output()
	if err != nil {
		fail(fmt.Errorf("git ls-tree %s: %w", base, err))
	}
	tmp, err := os.MkdirTemp("", "capabilityinventory-base-")
	if err != nil {
		fail(err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	var baseLog []capabilityguard.Change
	for _, name := range strings.Split(strings.TrimSpace(string(names)), "\n") {
		if name == "" {
			continue
		}
		data, _, err := showAtBase(dir, base, name)
		if err != nil {
			fail(err)
		}
		if name == capabilityguard.ChangesFile {
			// Its form was checked in the pull request that wrote it.
			baseLog, _ = capabilityguard.ParseChanges(data)
		}
		target := filepath.Join(tmp, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			fail(err)
		}
		if err := os.WriteFile(target, data, 0o600); err != nil {
			fail(err)
		}
	}
	if len(names) == 0 {
		return capabilityinventory.Inventory{}, baseLog
	}
	inv, found := capabilityinventory.Load(tmp)
	if len(found) != 0 {
		// The head is not failed for the base's formatting: what loaded is
		// compared, and one line says the base was not clean.
		fmt.Fprintf(os.Stderr, "capabilityinventory: the inventory at %s has %d problems of its own; comparing what loaded\n", base, len(found))
	}
	return inv, baseLog
}

// derivedAtBase returns, by list name, the keys the commit base derives
// unmapped from its own sources and inventory. A guard whose sources the
// base cannot be read for derives nothing, which keeps Growth strict.
func derivedAtBase(root, base string, inv capabilityinventory.Inventory) map[string][]string {
	tmp, err := os.MkdirTemp("", "capabilityinventory-sources-")
	if err != nil {
		fail(err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := extractAtBase(root, base, tmp); err != nil {
		fail(err)
	}
	derived := map[string][]string{}
	for _, name := range capabilityguard.ListNames {
		items, err := guardItems(name, tmp)
		if err != nil {
			fmt.Fprintf(os.Stderr, "capabilityinventory: the %s guard's sources at %s do not read (%v); no key of its list counts as derived there\n", name, base, err)
			continue
		}
		derived[name] = capabilityguard.Unmapped(inv, items)
	}
	return derived
}

// extractAtBase writes the guards' sources as the commit base has them into
// dir. git runs in the repository, never in dir; a source path the commit
// lacks is left out, because git archive refuses a path it does not have.
func extractAtBase(root, base, dir string) error {
	// #nosec G204 -- as in showAtBase: the developer's own checkout and -base.
	list := exec.Command("git", append([]string{"-C", root, "ls-tree", "--name-only", base, "--"}, capabilityguard.SourcePaths...)...)
	list.Stderr = os.Stderr
	names, err := list.Output()
	if err != nil {
		return fmt.Errorf("git ls-tree %s: %w", base, err)
	}
	paths := strings.Fields(string(names))
	if len(paths) == 0 {
		return nil
	}
	// #nosec G204 -- as above.
	archive := exec.Command("git", append([]string{"-C", root, "archive", "--format=tar", base, "--"}, paths...)...)
	archive.Stderr = os.Stderr
	out, err := archive.StdoutPipe()
	if err != nil {
		return err
	}
	if err := archive.Start(); err != nil {
		return fmt.Errorf("git archive %s: %w", base, err)
	}
	readErr := untar(out, dir)
	// The rest of the stream is drained so that git is not left blocked on
	// a full pipe when untar stops early.
	_, _ = io.Copy(io.Discard, out)
	if err := archive.Wait(); err != nil {
		return fmt.Errorf("git archive %s: %w", base, err)
	}
	return readErr
}

// untar writes the regular files of the tar stream r under dir.
func untar(r io.Reader, dir string) error {
	tr := tar.NewReader(r)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read git archive: %w", err)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		if !filepath.IsLocal(header.Name) {
			return fmt.Errorf("git archive: %w: %q", errArchivePath, header.Name)
		}
		target := filepath.Join(dir, filepath.FromSlash(header.Name))
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return err
		}
		file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		// #nosec G110 -- the archive is git's own output of the repository.
		_, copyErr := io.Copy(file, tr)
		if err := errors.Join(copyErr, file.Close()); err != nil {
			return err
		}
	}
}

// guardItems returns the live set of the guard that owns the named list.
func guardItems(list, root string) ([]capabilityguard.Item, error) {
	switch list {
	case capabilityguard.ListGaps:
		return capabilityguard.GapItems(root)
	case capabilityguard.ListClients:
		return capabilityguard.ClientItems(root)
	}
	return nil, fmt.Errorf("%w: %q", errNoGuard, list)
}

// providerNames is -provider-schema: it reduces the schema the pinned
// Terraform printed to the name list and writes it under root, or with check
// compares it with the committed list and returns the drift.
func providerNames(schema, pinned, root string, check bool) []capabilityinventory.Problem {
	versions, err := capabilityguard.ParseProviderVersions(pinned)
	if err != nil {
		fail(fmt.Errorf("-provider-versions: %w", err))
	}
	// #nosec G304 -- the file is the caller's own -provider-schema.
	printed, err := os.Open(schema)
	if err != nil {
		fail(err)
	}
	defer func() { _ = printed.Close() }()
	reduced, err := capabilityguard.ReduceProviderSchema(printed, versions)
	if err != nil {
		fail(err)
	}
	committed := filepath.Join(root, filepath.FromSlash(capabilityguard.ProviderSchemaPath))
	if !check {
		if err := capabilityguard.WriteProviderSchema(committed, reduced); err != nil {
			fail(err)
		}
		return nil
	}
	list, err := capabilityguard.ReadProviderSchema(committed)
	if err != nil {
		fail(err)
	}
	return capabilityguard.ProviderSchemaDrift(list, reduced)
}

// jfCommandList is -jf-commands: it walks the binary and writes the command
// list into the inventory directory, or with check compares the walk with the
// committed list and returns the drift.
func jfCommandList(bin, dir string, check bool) []capabilityinventory.Problem {
	walked, err := capabilityinventory.WalkJF(bin)
	if err != nil {
		fail(err)
	}
	file := filepath.Join(dir, filepath.FromSlash(capabilityinventory.JFCommandsFile))
	if !check {
		if err := capabilityinventory.WriteJFCommands(file, walked); err != nil {
			fail(err)
		}
		return nil
	}
	committed, err := capabilityinventory.ReadJFCommands(file)
	if err != nil {
		fail(err)
	}
	return capabilityinventory.JFCommandsDrift(walked, committed)
}

var (
	errBaseWithJF     = errors.New("-jf-commands compares the command list only and takes no -base")
	errNoGuard        = errors.New("no guard owns the unmapped list")
	errBaseWithSchema = errors.New("-provider-schema compares the name list only and takes no -base")
	errNoBase         = errors.New("is not a commit of this repository")
	errArchivePath    = errors.New("a path outside the archive")
)

// showAtBase returns the content of the file name of the inventory directory
// at the commit base, and whether the commit has it: a path the commit lacks
// is an absent base, not an error. It needs history; in a shallow clone git's
// own error says so, which is the right outcome.
func showAtBase(dir, base, name string) (data []byte, present bool, err error) {
	git := func(args ...string) *exec.Cmd {
		// #nosec G204 -- a developer tool run on the developer's or CI's own
		// checkout; base is the caller's -base and is passed as one argument.
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Stderr = os.Stderr
		return cmd
	}
	// The commit is resolved apart, so that a mistyped or unfetched base
	// fails and is not read as "every list is new".
	if err := git("rev-parse", "--verify", "--quiet", base+"^{commit}").Run(); err != nil {
		return nil, false, fmt.Errorf("-base %q %w", base, errNoBase)
	}
	// "./" makes the path relative to dir and not to the repository root.
	object := base + ":./" + name
	exists := git("cat-file", "-e", object)
	exists.Stderr = nil
	if exists.Run() != nil {
		return nil, false, nil
	}
	data, err = git("show", object).Output()
	if err != nil {
		return nil, false, fmt.Errorf("git show %s: %w", object, err)
	}
	return data, true, nil
}

// fail prints an error that stops the command and exits 1.
func fail(err error) {
	fmt.Fprintln(os.Stderr, "capabilityinventory:", err)
	os.Exit(1)
}

// report prints one problem per line to standard error.
func report(problems []capabilityinventory.Problem) {
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, p)
	}
}

package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityguard"
	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
)

func main() {
	check := flag.Bool("check", false, "verify the committed inventory, the guards and the Markdown without writing them")
	dir := flag.String("dir", "docs/implementation/capability-inventory", "inventory directory")
	output := flag.String("output", "docs/implementation/capability-gaps.md", "generated Markdown")
	root := flag.String("root", ".", "repository root that paths in the inventory are resolved against")
	next := flag.String("next", "", "print the next free gap ID of this `AREA` and exit")
	sync := flag.String("sync", "", "create and refresh the rows of this `KIND` from its source (formats) and exit")
	base := flag.String("base", "", "with -check: the `commit` to compare the unmapped lists with; empty skips the comparisons")
	writeUnmapped := flag.String("write-unmapped", "", "rewrite the unmapped `LIST` (gaps) from the items with no mapped row and exit")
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
		var err error
		if problems, err = capabilityinventory.Generate(*dir, *output, *root); err != nil {
			fail(err)
		}
	}
	if len(problems) != 0 {
		report(problems)
		os.Exit(1)
	}
}

// checkAll is -check: the inventory's own rules with the guards' lists as
// the predicate, then each guard, then the comparisons with the base when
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

	compare, notice, err := capabilityguard.BaseMode(baseGiven, base)
	if err != nil {
		fail(err)
	}
	if notice != "" {
		fmt.Fprintln(os.Stderr, notice)
	}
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
		problems = append(problems, capabilityguard.Growth(before, lists)...)
	}
	return problems
}

// guardItems returns the live set of the guard that owns the named list.
func guardItems(list, root string) ([]capabilityguard.Item, error) {
	switch list {
	case capabilityguard.ListGaps:
		return capabilityguard.GapItems(root)
	}
	return nil, fmt.Errorf("%w: %q", errNoGuard, list)
}

var (
	errNoGuard = errors.New("no guard owns the unmapped list")
	errNoBase  = errors.New("is not a commit of this repository")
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

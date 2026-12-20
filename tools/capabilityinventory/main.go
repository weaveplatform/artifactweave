package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
)

func main() {
	check := flag.Bool("check", false, "verify the committed inventory and Markdown without writing them")
	dir := flag.String("dir", "docs/implementation/capability-inventory", "inventory directory")
	output := flag.String("output", "docs/implementation/capability-gaps.md", "generated Markdown")
	root := flag.String("root", ".", "repository root that paths in the inventory are resolved against")
	next := flag.String("next", "", "print the next free gap ID of this `AREA` and exit")
	sync := flag.String("sync", "", "create and refresh the rows of this `KIND` from its source (formats) and exit")
	flag.Parse()

	var problems []capabilityinventory.Problem
	switch {
	case *sync != "":
		if err := capabilityinventory.Sync(*dir, *root, *sync); err != nil {
			fmt.Fprintln(os.Stderr, "capabilityinventory:", err)
			os.Exit(1)
		}
		return
	case *next != "":
		inv, found := capabilityinventory.Load(*dir)
		id, err := capabilityinventory.NextID(inv, *next)
		if err != nil {
			// An unreadable register is the likelier cause of an unknown
			// area than a mistyped one, so its problems are printed first.
			report(found)
			fmt.Fprintln(os.Stderr, "capabilityinventory:", err)
			os.Exit(1)
		}
		fmt.Println(id)
		return
	case *check:
		problems = capabilityinventory.Check(*dir, *output, *root)
	default:
		var err error
		if problems, err = capabilityinventory.Generate(*dir, *output, *root); err != nil {
			fmt.Fprintln(os.Stderr, "capabilityinventory:", err)
			os.Exit(1)
		}
	}
	if len(problems) != 0 {
		report(problems)
		os.Exit(1)
	}
}

// report prints one problem per line to standard error.
func report(problems []capabilityinventory.Problem) {
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, p)
	}
}

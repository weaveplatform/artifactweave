package main

import (
	"context"
	"fmt"
	"os"

	"github.com/weaveplatform/artifactweave/internal/devtools/lifecycleproof"
)

const usage = `usage: lifecycleproof <revision-1|revision-2|revision-3|destroyed> <fixture-json> <state-json>
       lifecycleproof import-plan <fixture-json> <plan-json>
       lifecycleproof inventory <repository-root>`

func main() {
	var err error
	switch args := os.Args[1:]; {
	case len(args) == 2 && args[0] == "inventory":
		err = lifecycleproof.Inventory(args[1])
	case len(args) == 3 && args[0] == "import-plan":
		err = lifecycleproof.ImportPlan(args[1], args[2])
	case len(args) == 3 && args[0] != "inventory":
		err = lifecycleproof.Run(context.Background(), args[0], args[1], args[2],
			os.Getenv("TF_VAR_url"), os.Getenv("TF_VAR_access_token"))
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "lifecycleproof: %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
	fmt.Printf("lifecycleproof: %s ok\n", os.Args[1])
}

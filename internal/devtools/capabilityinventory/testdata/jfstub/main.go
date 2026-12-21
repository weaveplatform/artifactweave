// Command jfstub stands in for the jf binary in TestUnitJFCommandTreeWalks.
// It prints the page that pages.json, beside the executable, holds for its
// arguments joined by spaces, and exits with that page's code. Arguments it
// has no page for are what jf answers to an unknown command: a message and
// exit 1. It exits 3 when the environment is not the walker's offline one,
// so a walk that would report usage or check for a new version fails.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type page struct {
	Out  string `json:"out"`
	Exit int    `json:"exit"`
}

func main() {
	for name, want := range map[string]string{
		"CI":                                  "true",
		"JFROG_CLI_REPORT_USAGE":              "false",
		"JFROG_CLI_AVOID_NEW_VERSION_WARNING": "true",
	} {
		if os.Getenv(name) != want {
			fmt.Fprintf(os.Stderr, "jfstub: %s is %q, want %q\n", name, os.Getenv(name), want)
			os.Exit(3)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(4)
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(exe), "pages.json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(4)
	}
	var pages map[string]page
	if err := json.Unmarshal(data, &pages); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(4)
	}
	key := strings.Join(os.Args[1:], " ")
	p, ok := pages[key]
	if !ok {
		fmt.Fprintf(os.Stderr, "'jf %s' is not a jf command. See --help\n", key)
		os.Exit(1)
	}
	fmt.Print(p.Out)
	os.Exit(p.Exit)
}

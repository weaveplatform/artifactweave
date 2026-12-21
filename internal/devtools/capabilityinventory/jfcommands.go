package capabilityinventory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// JFCommandsFile is the command list of the pinned JFrog CLI, inside the
// inventory directory. WalkJF writes it from the binary; nothing edits it by
// hand.
const JFCommandsFile = "sources/jf-commands.json"

// jfSubjectPrefix starts the subject of a client-workflow row that is a jf
// command: "jf/" and the command path with slashes, such as jf/rt/upload.
const jfSubjectPrefix = "jf/"

// jfRegenerate is how a stale command list is refreshed.
const jfRegenerate = JFCommandsFile + " is stale; run go run ./tools/capabilityinventory -jf-commands <jf>"

// JFCommands is the command list of one jf binary: every leaf command path,
// sorted, with its aliases.
type JFCommands struct {
	Client   string      `json:"client"`
	Version  string      `json:"version"`
	Commands []JFCommand `json:"commands"`
}

// JFCommand is one leaf command: its path of space-separated names from the
// root, such as "rt upload", and the aliases of its last name. Aliases is
// [] for none, never null, so the file reads the same for every entry.
type JFCommand struct {
	Path    string   `json:"path"`
	Aliases []string `json:"aliases"`
}

// LocalOnly is a jf command that makes no server call (completion,
// configuration, plugin management, help) and so has no row: the command
// path and the reason in one line.
type LocalOnly struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// The two facts of jf 2.131.0's help that the walker depends on, taken from
// "jf --help", "jf rt --help" and "jf rt upload --help" of the pinned Linux
// binary, and the group headings from the whole walk. A namespace's page has
// the first, "COMMANDS:", in column 0, and a leaf's page has none; inside it
// the commands are grouped under indented headings, which are listed so that
// a heading a new release adds stops the walk instead of being read as a
// command.
var jfCommandHeadings = []string{
	"COMMANDS:",
	"application:",
	"distribution:",
	"package:",
	"system:",
	"version:",
	"Build Info:",
	"IDE Integration:",
	"Command Namespaces:",
	"Files Management:",
	"Lifecycle:",
	"Other:",
	"Package Managers:",
	"Permission Targets:",
	"Platform Services:",
	"Replication:",
	"Repository Management:",
	"Security:",
	"Transfer Between Artifactory Instances:",
	"User Management:",
}

// jfOptionsHeading opens a namespace's own options. A namespace whose
// options hold more than --help acts on its own as well (jf api <path>
// invokes the API, beside jf api docs), so it is a command of the list too.
const jfOptionsHeading = "OPTIONS:"

// jfAliasSeparator separates a command's name from its aliases, and each
// alias from the next, in an entry line.
const jfAliasSeparator = ", "

// jfName is one command name or alias. Some are mixed case
// (Install-PSResource).
const jfName = `[A-Za-z0-9][A-Za-z0-9_.-]*`

// jfEntry is an entry line under a commands heading: the name, its aliases,
// then at least two spaces and the description. urfave/cli pads the names
// to one column, so the description is never one space away.
var jfEntry = regexp.MustCompile(`^ +(` + jfName + `(?:` + regexp.QuoteMeta(jfAliasSeparator) + jfName + `)*)(?: {2,}(\S.*))?$`)

// jfMaxDepth bounds the walk: jf 2.131.0 nests three deep (jf agent plugins
// <command>). A deeper path means a page that lists its own parent, which
// would otherwise loop.
const jfMaxDepth = 6

// jfTimeout bounds one help run. A help page prints at once; a run that
// takes longer is a command that started instead of printing its help.
const jfTimeout = time.Minute

var (
	errJFHelp    = errors.New("help page cannot be read")
	errJFVersion = errors.New("jf --version printed no version")
)

// WalkJF walks the command tree of the jf binary at bin from "jf --help"
// down and returns every leaf with its aliases, and the version
// "jf --version" prints. It runs the binary offline: an empty home
// directory, CI mode and usage reporting and the update check off, in an
// environment of its own so a variable of the caller's cannot change the
// help format. A page it cannot read is an error naming the path, never an
// empty list.
func WalkJF(bin string) (JFCommands, error) {
	home, err := os.MkdirTemp("", "jf-home-")
	if err != nil {
		return JFCommands{}, fmt.Errorf("create the jf home: %w", err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	run := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), jfTimeout)
		defer cancel()
		// #nosec G204 -- the developer's or CI's own pinned jf binary.
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = home
		cmd.Env = []string{
			"HOME=" + home,
			"JFROG_CLI_HOME_DIR=" + filepath.Join(home, ".jfrog"),
			"CI=true",
			"JFROG_CLI_REPORT_USAGE=false",
			"JFROG_CLI_AVOID_NEW_VERSION_WARNING=true",
			"JFROG_CLI_AI_HELP=false",
			// No native client can start: see helpPage.
			"PATH=" + filepath.Join(home, "bin"),
		}
		// A Windows program may need SYSTEMROOT; the unit jobs run the
		// walker on Windows against the stub.
		if root := os.Getenv("SYSTEMROOT"); root != "" {
			cmd.Env = append(cmd.Env, "SYSTEMROOT="+root)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("%w: %w: %s", errJFHelp, err, strings.TrimSpace(stderr.String()))
		}
		return out, nil
	}
	version, err := run("--version")
	if err != nil {
		return JFCommands{}, fmt.Errorf("jf --version: %w", err)
	}
	fields := strings.Fields(string(version))
	if len(fields) == 0 {
		return JFCommands{}, errJFVersion
	}
	list := JFCommands{Client: "jf", Version: fields[len(fields)-1], Commands: []JFCommand{}}
	var walk func(path []string, aliases []string) error
	walk = func(path []string, aliases []string) error {
		name := strings.Join(path, " ")
		if len(path) > jfMaxDepth {
			return fmt.Errorf("jf %s: %w: deeper than %d names", name, errJFHelp, jfMaxDepth)
		}
		page, err := helpPage(run, path)
		if err != nil {
			return err
		}
		entries, namespace, acts, err := parseJFHelp(page)
		if err != nil {
			return fmt.Errorf("jf %s --help: %w", name, err)
		}
		if !namespace || acts && len(path) != 0 {
			list.Commands = append(list.Commands, JFCommand{Path: name, Aliases: aliases})
		}
		if !namespace {
			return nil
		}
		for _, e := range entries {
			if err := walk(append(slices.Clone(path), e.Path), e.Aliases); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(nil, []string{}); err != nil {
		return JFCommands{}, err
	}
	slices.SortFunc(list.Commands, func(a, b JFCommand) int { return strings.Compare(a.Path, b.Path) })
	return list, nil
}

// helpPage returns the help page of the command path: "jf <path> --help",
// or, when that fails, "jf <parent> help <name>". A command that wraps a
// native client (jf agent apm install) passes --help on to the client, which
// the empty PATH keeps from starting, so the run fails; its parent's help
// command prints the page. That form serves a leaf only: it prints a
// namespace without its commands heading, which is why it is not the first
// form, and at the root it prints no page at all, so a fallback page must
// carry the "Name:" heading and the command's own name.
func helpPage(run func(args ...string) ([]byte, error), path []string) ([]byte, error) {
	name := strings.Join(path, " ")
	page, err := run(append(slices.Clone(path), "--help")...)
	if err == nil {
		return page, nil
	}
	if len(path) < 2 {
		return nil, fmt.Errorf("jf %s --help: %w", name, err)
	}
	fallback, fallbackErr := run(append(slices.Clone(path[:len(path)-1]), "help", path[len(path)-1])...)
	if fallbackErr != nil || !namesLeaf(fallback, name) {
		return nil, fmt.Errorf("jf %s --help: %w", name, err)
	}
	return fallback, nil
}

// namesLeaf reports whether page is the leaf help page of the command path
// name: a "Name:" heading followed by a line that starts "jf <name> ".
func namesLeaf(page []byte, name string) bool {
	heading := false
	for line := range strings.SplitSeq(string(page), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "Name:":
			heading = true
		case heading && trimmed != "":
			return strings.HasPrefix(trimmed, "jf "+name+" ")
		}
	}
	return false
}

// parseJFHelp reads one help page: the entries under its commands headings,
// each a name in Path with its aliases, whether the page has a commands
// heading at all, and whether its own options hold more than --help. An
// entry line not in the form is an error.
func parseJFHelp(page []byte) (entries []JFCommand, namespace, acts bool, err error) {
	in, options := false, false
	// continuation is the column the last entry's description starts in: a
	// description too long for one line goes on below it in that column.
	// Zero after a blank line or a heading.
	continuation := 0
	for line := range strings.SplitSeq(string(page), "\n") {
		line = strings.TrimRight(line, " \t\r")
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		switch {
		case line == jfCommandHeadings[0]:
			in, namespace, continuation = true, true, 0
		case line == jfOptionsHeading:
			in, options = false, true
		case trimmed == "":
			continuation = 0
		case indent == 0:
			// Another heading in column 0 ends the section.
			in, options = false, false
		case options:
			acts = acts || !strings.HasPrefix(trimmed, "--help")
		case !in:
		case slices.Contains(jfCommandHeadings[1:], trimmed):
			continuation = 0
		case continuation != 0 && indent >= continuation:
		default:
			m := jfEntry.FindStringSubmatchIndex(line)
			if m == nil {
				return nil, false, false, fmt.Errorf("%w: entry %q is not <name>[, <alias>...]  <description>", errJFHelp, trimmed)
			}
			names := strings.Split(line[m[2]:m[3]], jfAliasSeparator)
			entries = append(entries, JFCommand{Path: names[0], Aliases: append([]string{}, names[1:]...)})
			continuation = 0
			if m[4] >= 0 {
				continuation = m[4]
			}
		}
	}
	return entries, namespace, acts, nil
}

// ReadJFCommands reads the committed command list.
func ReadJFCommands(file string) (JFCommands, error) {
	// #nosec G304 -- the committed list inside the inventory directory.
	data, err := os.ReadFile(file)
	if err != nil {
		return JFCommands{}, fmt.Errorf("read %s: %w", JFCommandsFile, err)
	}
	var list JFCommands
	if err := decode(data, &list, true); err != nil {
		return JFCommands{}, fmt.Errorf("%s: %w", JFCommandsFile, err)
	}
	return list, nil
}

// WriteJFCommands writes the command list to file, sorted by path, with two-
// space indent and one trailing newline, creating its directory.
func WriteJFCommands(file string, list JFCommands) error {
	list.Commands = slices.Clone(list.Commands)
	slices.SortFunc(list.Commands, func(a, b JFCommand) int { return strings.Compare(a.Path, b.Path) })
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(list); err != nil {
		return fmt.Errorf("encode %s: %w", JFCommandsFile, err)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return fmt.Errorf("create the directory of %s: %w", JFCommandsFile, err)
	}
	if err := os.WriteFile(file, out.Bytes(), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", JFCommandsFile, err)
	}
	return nil
}

// JFCommandsDrift compares the list walked from the binary with the
// committed one and returns one problem per path that is new, gone or has
// other aliases, and one for another version, each ending with how to
// regenerate. Equal lists have none.
func JFCommandsDrift(walked, committed JFCommands) []Problem {
	var problems []Problem
	report := func(subject, format string, args ...any) {
		problems = append(problems, Problem{File: JFCommandsFile, Subject: subject, Message: fmt.Sprintf(format, args...) + "; " + jfRegenerate})
	}
	if walked.Client != committed.Client || walked.Version != committed.Version {
		report("", "the binary is %s %s and the list is of %s %s", walked.Client, walked.Version, committed.Client, committed.Version)
	}
	have := map[string][]string{}
	for _, c := range committed.Commands {
		have[c.Path] = c.Aliases
	}
	seen := map[string]bool{}
	for _, c := range walked.Commands {
		seen[c.Path] = true
		aliases, ok := have[c.Path]
		switch {
		case !ok:
			report(c.Path, "the binary has this command and the list does not")
		case !slices.Equal(aliases, c.Aliases):
			report(c.Path, "the binary gives aliases %v and the list %v", c.Aliases, aliases)
		}
	}
	for _, c := range committed.Commands {
		if !seen[c.Path] {
			report(c.Path, "the list has this command and the binary does not")
		}
	}
	sortProblems(problems)
	return problems
}

// jfStep is one form of acceptance step that runs jf: the pattern that
// opens the step and captures its quoted command line, and the fixed path
// of a form that runs one command whatever its arguments.
type jfStep struct {
	pattern *regexp.Regexp
	path    string
}

// jfSteps are the step forms of test/acceptance/client_steps_test.go and its
// siblings that run jf.
var jfSteps = []jfStep{
	{pattern: regexp.MustCompile(`\bI run jf "([^"]*)"`)},
	{pattern: regexp.MustCompile(`\bI run jf Python "([^"]*)"`)},
	{pattern: regexp.MustCompile(`\bI run jf dotnet client "([^"]*)"`)},
	{pattern: regexp.MustCompile(`\bwithin [0-9]+ seconds jf "([^"]*)"`)},
	// It runs "jf setup" with the quoted arguments.
	{pattern: regexp.MustCompile(`\bI run jf setup apt "([^"]*)"`), path: "setup"},
}

// JFRowProblems holds the jf rows of the client-workflow file to the
// command list: each path has exactly one row with subject jf/<path with
// slashes> or one local_only entry, nothing names a path the list lacks, a
// delivered row's scenario has a step that runs the command (by the name or
// an alias of its last segment), and every jf row's jf_version is the list's
// version. features maps a repository path to the text of the feature file.
func JFRowProblems(list JFCommands, file KindFile, features map[string]string) []Problem {
	name := fileOf(clientKind)
	var problems []Problem
	report := func(subject, format string, args ...any) {
		problems = append(problems, Problem{File: name, Subject: subject, Message: fmt.Sprintf(format, args...)})
	}
	commands := map[string]JFCommand{}
	for _, c := range list.Commands {
		commands[c.Path] = c
	}
	covered := map[string]int{}
	for _, r := range file.Rows {
		rest, ok := strings.CutPrefix(r.Subject, jfSubjectPrefix)
		if !ok {
			continue
		}
		path := strings.ReplaceAll(rest, "/", " ")
		covered[path]++
		c, known := commands[path]
		if !known {
			report(r.Subject, "no command %q in %s", path, JFCommandsFile)
		}
		if got := r.Attrs["jf_version"]; got != list.Version {
			report(r.Subject, "attribute jf_version is %q; the list is of jf %s", got, list.Version)
		}
		if known && r.Runtime == RuntimeDelivered {
			for _, e := range r.Evidence {
				if !scenarioRuns(features[e.Path], e.Anchor, c) {
					report(r.Subject, "scenario %q of %s has no step that runs jf %s", e.Anchor, e.Path, path)
				}
			}
		}
	}
	for _, e := range file.LocalOnly {
		covered[e.Path]++
		if _, known := commands[e.Path]; !known {
			report(jfSubjectPrefix+strings.ReplaceAll(e.Path, " ", "/"), "local_only names no command of %s", JFCommandsFile)
		}
	}
	for _, c := range list.Commands {
		subject := jfSubjectPrefix + strings.ReplaceAll(c.Path, " ", "/")
		switch n := covered[c.Path]; {
		case n == 0:
			report(subject, "command has neither a row nor a local_only entry")
		case n > 1:
			report(subject, "command has %d rows and local_only entries; it has one", n)
		}
	}
	sortProblems(problems)
	return problems
}

// scenarioRuns reports whether the scenario or scenario outline titled
// title in the feature text has a step that runs the command.
func scenarioRuns(feature, title string, c JFCommand) bool {
	in := false
	for line := range strings.SplitSeq(feature, "\n") {
		trimmed := strings.TrimSpace(line)
		if heading, ok := scenarioTitle(trimmed); ok {
			in = heading == title
			continue
		}
		if in && stepRuns(trimmed, c) {
			return true
		}
	}
	return false
}

func scenarioTitle(line string) (string, bool) {
	for _, prefix := range []string{"Scenario: ", "Scenario Outline: ", "Feature: ", "Background:", "Rule: "} {
		if title, ok := strings.CutPrefix(line, prefix); ok {
			return title, true
		}
	}
	return "", false
}

// stepRuns reports whether the step line runs the command in one of the
// jfSteps forms.
func stepRuns(line string, c JFCommand) bool {
	segments := strings.Fields(c.Path)
	parent := segments[:len(segments)-1]
	names := append([]string{segments[len(segments)-1]}, c.Aliases...)
	for _, form := range jfSteps {
		m := form.pattern.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if form.path != "" {
			if form.path == c.Path {
				return true
			}
			continue
		}
		words := strings.Fields(m[1])
		if len(words) < len(segments) || !slices.Equal(words[:len(parent)], parent) {
			continue
		}
		if slices.Contains(names, words[len(parent)]) {
			return true
		}
	}
	return false
}

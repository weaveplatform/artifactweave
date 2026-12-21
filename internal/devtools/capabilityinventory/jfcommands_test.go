package capabilityinventory

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// stubPage is one page of the jf stub: what it prints for one argument list
// and its exit code.
type stubPage struct {
	Out  string `json:"out"`
	Exit int    `json:"exit"`
}

// stubPages is a command tree in the help format of the pinned jf 2.131.0:
// a root with a top-level command and grouped namespaces, a namespace that
// only its parent's help names (as an embedded plugin's is), nested
// namespaces, a namespace with options of its own, entries with aliases and
// a description on two lines, an options section to be ignored, and a leaf
// that wraps a native client, whose --help fails and whose parent's help
// command prints the page.
func stubPages() map[string]stubPage {
	leaf := func(path, description string) stubPage {
		return stubPage{Out: "\nName:\n  jf " + path + " - " + description + "\n\nUsage:\n  jf " + path +
			" [command options]\n  \nOptions:\n  --server-id    [Optional] Server ID configured using the 'jf config' command.\n  \n"}
	}
	return map[string]stubPage{
		"--version": {Out: "jf version 9.9.9\n"},
		"--help": {Out: `NAME:
   jf - For full documentation, visit https://docs.jfrog.com/

USAGE:
   jf [global options] command [command options] [arguments...]

COMMANDS:
     setup    An interactive command to configure your local package manager.
     help, h  Shows a list of commands or help for one command

   Command Namespaces:
     agent      Agent commands.
     api        Invoke a JFrog Platform HTTP API.
     config, c  Server configuration commands
     rt         Artifactory commands

   Package Managers:
     npm  Run npm command.

GLOBAL OPTIONS:
   --help, -h     show help
   --version, -v  print the version

`},
		"setup --help": leaf("setup", "An interactive command."),
		"help --help":  {Out: "\nEnvironment Variables:\n[command]\n"},
		"npm --help":   leaf("npm", "Run npm command."),
		"agent --help": {Out: `NAME:
   jf agent - Agent commands.

USAGE:
   jf agent command [command options] [arguments...]

COMMANDS:
   plugins  Agent plugin commands.
   apm      Agent Package Manager (APM) commands.

OPTIONS:
   --help, -h  show help

`},
		"agent plugins --help": {Out: `NAME:
   jf agent plugins - Agent plugin commands.

COMMANDS:
   install, i  Install a plugin.
   list        List plugins.

OPTIONS:
   --help, -h  show help
`},
		"agent plugins install --help": leaf("agent plugins install", "Install a plugin."),
		"agent plugins list --help":    leaf("agent plugins list", "List plugins."),
		"agent apm --help": {Out: `NAME:
   jf agent apm - APM commands.

COMMANDS:
   install  Install APM packages.

OPTIONS:
   --help, -h  show help
`},
		// The wrapped client is not on the walker's PATH.
		"agent apm install --help": {Out: "[Error] apm install failed: exec: \"apm\": executable file not found in $PATH\n", Exit: 1},
		"agent apm help install":   leaf("agent apm install", "Install APM packages."),
		"api --help": {Out: `NAME:
   jf api - Invoke a JFrog Platform HTTP API.

COMMANDS:
   docs  Discover JFrog Platform REST API operations.

OPTIONS:
   --method  , -X  [Default: GET] HTTP method for the request.
`},
		"api docs --help": {Out: `NAME:
   jf api docs - Discover operations.

COMMANDS:
   search  Search the embedded spec.

OPTIONS:
   --help, -h  show help
`},
		"api docs search --help": leaf("api docs search", "Search the embedded spec."),
		"config --help": {Out: `NAME:
   jf config - Server configuration commands

COMMANDS:
   add      Add a server configuration.
   show, s  Show the stored configuration.
            You can show a specific server configuration by sending the server ID as an argument.

OPTIONS:
   --help, -h  show help
`},
		"config add --help":  leaf("config add", "Add a server configuration."),
		"config show --help": leaf("config show", "Show the stored configuration."),
		"rt --help": {Out: `NAME:
   jf rt - Artifactory commands

COMMANDS:
   ping, p  Send applicative ping to Artifactory.

   Files Management:
     upload, u     Upload files.
     download, dl  Download files.

OPTIONS:

`},
		"rt ping --help":     leaf("rt ping", "Send applicative ping to Artifactory."),
		"rt upload --help":   leaf("rt upload", "Upload files."),
		"rt download --help": leaf("rt download", "Download files."),
	}
}

// buildJFStub builds the stub once per test and returns a function that puts
// a copy of it with the given pages into a new directory and returns the
// copy's path.
func buildJFStub(t *testing.T) func(pages map[string]stubPage) string {
	t.Helper()
	name := "jf"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	built := filepath.Join(t.TempDir(), name)
	build := exec.Command("go", "build", "-o", built, "./internal/devtools/capabilityinventory/testdata/jfstub")
	build.Dir = repopath.Root(t)
	build.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the jf stub: %v\n%s", err, out)
	}
	binary, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	return func(pages map[string]stubPage) string {
		dir := t.TempDir()
		bin := filepath.Join(dir, name)
		if err := os.WriteFile(bin, binary, 0o700); err != nil { //nolint:gosec // an executable the test runs
			t.Fatal(err)
		}
		data, err := json.Marshal(pages)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pages.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		return bin
	}
}

func TestUnitJFCommandTreeWalks(t *testing.T) {
	stub := buildJFStub(t)
	got, err := WalkJF(stub(stubPages()))
	if err != nil {
		t.Fatalf("WalkJF: %v", err)
	}
	want := JFCommands{Client: "jf", Version: "9.9.9", Commands: []JFCommand{
		{Path: "agent apm install", Aliases: []string{}},
		{Path: "agent plugins install", Aliases: []string{"i"}},
		{Path: "agent plugins list", Aliases: []string{}},
		{Path: "api", Aliases: []string{}},
		{Path: "api docs search", Aliases: []string{}},
		{Path: "config add", Aliases: []string{}},
		{Path: "config show", Aliases: []string{"s"}},
		{Path: "help", Aliases: []string{"h"}},
		{Path: "npm", Aliases: []string{}},
		{Path: "rt download", Aliases: []string{"dl"}},
		{Path: "rt ping", Aliases: []string{"p"}},
		{Path: "rt upload", Aliases: []string{"u"}},
		{Path: "setup", Aliases: []string{}},
	}}
	if drift := JFCommandsDrift(got, want); len(drift) != 0 || got.Client != want.Client {
		t.Errorf("walked %+v\nwant %+v\ndrift %v", got, want, drift)
	}

	for _, tc := range []struct {
		name   string
		mutate func(pages map[string]stubPage)
		want   string
	}{
		{
			name:   "a help page that exits non-zero",
			mutate: func(pages map[string]stubPage) { pages["npm --help"] = stubPage{Out: "boom\n", Exit: 2} },
			want:   "jf npm --help",
		},
		{
			name: "a wrapped client whose parent's help names another command",
			mutate: func(pages map[string]stubPage) {
				pages["agent apm help install"] = stubPages()["agent plugins list --help"]
			},
			want: "jf agent apm install --help",
		},
		{
			name: "an entry line that does not match the form",
			mutate: func(pages map[string]stubPage) {
				pages["rt --help"] = stubPage{Out: "COMMANDS:\n   ping, p  Ping.\n\n   Brand New Group:\n     thing  A thing.\n"}
			},
			want: `jf rt --help: help page cannot be read: entry "Brand New Group:"`,
		},
		{
			name:   "no version",
			mutate: func(pages map[string]stubPage) { pages["--version"] = stubPage{Out: "\n"} },
			want:   "jf --version printed no version",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pages := stubPages()
			tc.mutate(pages)
			list, err := WalkJF(stub(pages))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("WalkJF = %+v, %v; want an error containing %q", list, err, tc.want)
			}
		})
	}
}

func TestUnitJFCommandsCheckReportsDrift(t *testing.T) {
	committed := JFCommands{Client: "jf", Version: "9.9.9", Commands: []JFCommand{
		{Path: "rt download", Aliases: []string{"dl"}},
		{Path: "rt upload", Aliases: []string{"u"}},
	}}
	if got := JFCommandsDrift(committed, committed); len(got) != 0 {
		t.Errorf("equal lists: %v", got)
	}
	for _, tc := range []struct {
		name   string
		mutate func(walked *JFCommands)
		want   string
	}{
		{
			name: "a command the list lacks",
			mutate: func(w *JFCommands) {
				w.Commands = append(w.Commands, JFCommand{Path: "rt logs", Aliases: []string{}})
			},
			want: "sources/jf-commands.json: rt logs: the binary has this command and the list does not",
		},
		{
			name:   "a command the binary lacks",
			mutate: func(w *JFCommands) { w.Commands = w.Commands[1:] },
			want:   "sources/jf-commands.json: rt download: the list has this command and the binary does not",
		},
		{
			name:   "another alias",
			mutate: func(w *JFCommands) { w.Commands[1].Aliases = []string{"up"} },
			want:   "sources/jf-commands.json: rt upload: the binary gives aliases [up] and the list [u]",
		},
		{
			name:   "another version",
			mutate: func(w *JFCommands) { w.Version = "9.9.10" },
			want:   "the binary is jf 9.9.10 and the list is of jf 9.9.9",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			walked := committed
			walked.Commands = slices.Clone(committed.Commands)
			for i := range walked.Commands {
				walked.Commands[i].Aliases = slices.Clone(walked.Commands[i].Aliases)
			}
			tc.mutate(&walked)
			got := problemText(JFCommandsDrift(walked, committed))
			if !containing(got, tc.want) || !containing(got, jfRegenerate) {
				t.Errorf("drift %q; want one containing %q and the regenerate hint", got, tc.want)
			}
		})
	}
}

func problemText(problems []Problem) []string {
	text := make([]string, len(problems))
	for i, p := range problems {
		text[i] = p.String()
	}
	return text
}

// readFeatures returns the text of every feature file under the repository's
// test/acceptance/features, keyed by repository path.
func readFeatures(t *testing.T) map[string]string {
	t.Helper()
	root := repopath.Root(t)
	features := map[string]string{}
	err := filepath.WalkDir(filepath.Join(root, "test", "acceptance", "features"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".feature") {
			return err
		}
		data, err := os.ReadFile(p) //nolint:gosec // a feature file of the repository
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		// A Windows checkout gives feature files CRLF line ends.
		features[filepath.ToSlash(rel)] = strings.ReplaceAll(string(data), "\r\n", "\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return features
}

func TestUnitEveryJFCommandHasARow(t *testing.T) {
	list, err := ReadJFCommands(repopath.Path(t, inventoryDir+"/"+JFCommandsFile))
	if err != nil {
		t.Fatal(err)
	}
	inv, loaded := Load(repopath.Path(t, inventoryDir))
	if len(loaded) != 0 {
		t.Fatalf("Load: %v", loaded)
	}
	if got := JFRowProblems(list, inv.Files[clientKind], readFeatures(t)); len(got) != 0 {
		t.Errorf("the committed jf rows: %q", problemText(got))
	}
	t.Logf("commands=%d", len(list.Commands))

	const feature = "test/acceptance/features/files.feature"
	synthetic := JFCommands{Client: "jf", Version: "9.9.9", Commands: []JFCommand{
		{Path: "rt upload", Aliases: []string{"u"}},
		{Path: "pip", Aliases: []string{}},
		{Path: "setup", Aliases: []string{}},
		{Path: "config add", Aliases: []string{}},
	}}
	features := map[string]string{feature: `Feature: Files

  Scenario: upload a file
    When I run jf "rt u a.txt generic-local/"

  Scenario: install a package
    When I run jf Python "pip install requests"

  Scenario Outline: install the signing key
    When I run jf setup apt "<args>" and then apt-get "update"

    Examples:
      | args |
      | --import-key |

  Scenario: nothing runs
    When I run jf "rt dl a.txt"
`}
	jfRow := func(path, runtime, anchor string) Row {
		r := Row{
			Subject: "jf/" + strings.ReplaceAll(path, " ", "/"),
			Schema:  SchemaNotApplicable,
			Runtime: runtime,
			Attrs:   map[string]string{"jf_version": "9.9.9"},
		}
		if anchor != "" {
			r.Evidence = []Evidence{{Path: feature, Anchor: anchor}}
		} else {
			r.Gap = gapOpen
		}
		return r
	}
	valid := func() KindFile {
		return KindFile{
			Schema: 1,
			Kind:   clientKind,
			Rows: []Row{
				jfRow("rt upload", RuntimeDelivered, "upload a file"),
				jfRow("pip", RuntimeDelivered, "install a package"),
				jfRow("setup", RuntimeDelivered, "install the signing key"),
				// A row of another form is no business of this check.
				{Subject: "npm/L/publish", Schema: SchemaNotApplicable, Runtime: RuntimePartial, Gap: gapOpen},
			},
			LocalOnly: []LocalOnly{{Path: "config add", Reason: "writes the local configuration"}},
		}
	}
	if got := JFRowProblems(synthetic, valid(), features); len(got) != 0 {
		t.Errorf("a valid synthetic file: %q", problemText(got))
	}
	for _, tc := range []struct {
		name   string
		mutate func(f *KindFile)
		want   string
	}{
		{
			name:   "a path with neither row nor entry",
			mutate: func(f *KindFile) { f.LocalOnly = nil },
			want:   "jf/config/add: command has neither a row nor a local_only entry",
		},
		{
			name:   "a row for a path the list lacks",
			mutate: func(f *KindFile) { f.Rows = append(f.Rows, jfRow("rt logs", RuntimeAbsent, "")) },
			want:   `jf/rt/logs: no command "rt logs" in sources/jf-commands.json`,
		},
		{
			name:   "a delivered row whose scenario runs no such command",
			mutate: func(f *KindFile) { f.Rows[0].Evidence[0].Anchor = "nothing runs" },
			want:   `jf/rt/upload: scenario "nothing runs" of ` + feature + " has no step that runs jf rt upload",
		},
		{
			name:   "a row with another jf_version",
			mutate: func(f *KindFile) { f.Rows[1].Attrs["jf_version"] = "9.9.8" },
			want:   `jf/pip: attribute jf_version is "9.9.8"; the list is of jf 9.9.9`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := valid()
			tc.mutate(&f)
			if got := problemText(JFRowProblems(synthetic, f, features)); !containing(got, tc.want) {
				t.Errorf("problems %q; want one containing %q", got, tc.want)
			}
		})
	}
}

package main

import (
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/buildinfo"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox/host"
)

// flagKeys maps flags to the dotted config keys they override.
// Secrets have no flags on purpose: they would end up in shell history.
var flagKeys = map[string]string{
	"listen":                        "listen",
	"base-url":                      "base_url",
	"data-dir":                      "data_dir",
	"log-level":                     "log.level",
	"log-format":                    "log.format",
	"bootstrap":                     "bootstrap.descriptor",
	"outbound_tls.crl_files":        "outbound_tls.crl_files",
	"outbound_tls.crl_issuer_files": "outbound_tls.crl_issuer_files",
	"http_sso.trusted_proxies":      "http_sso.trusted_proxies",
	"evidence.trusted_root_file":    "evidence.trusted_root_file",
	"evidence.trusted_signers":      "evidence.trusted_signers",
}

func main() {
	if err := newRoot().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func newRoot() *cobra.Command {
	var configPath string
	root := &cobra.Command{
		Use:           "artifactweave",
		Short:         "Artifactory-compatible artifact registry",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	pf := root.PersistentFlags()
	pf.StringVar(&configPath, "config", "", "path to artifactweave.yaml")
	pf.String("listen", "", "listen address (default "+config.DefaultListen+")")
	pf.String("base-url", "", "public base URL used in embedded links")
	pf.String("data-dir", "", "data directory (default "+config.DefaultDataDir+")")
	pf.String("log-level", "", "debug, info, warn or error")
	pf.String("log-format", "", "json or text")
	pf.String("outbound_tls.crl_files", "", "comma-separated paths to outbound TLS revocation lists")
	pf.String("outbound_tls.crl_issuer_files", "", "comma-separated paths to the CA certificates that sign the revocation lists")

	pf.String("http_sso.trusted_proxies", "", "comma-separated CIDR prefixes of reverse proxies trusted to assert the HTTP SSO user")
	pf.String("evidence.trusted_root_file", "", "path to the file of Sigstore trusted roots that evidence bundles are verified against")
	pf.String("evidence.trusted_signers", "", "JSON array of the signer rules whose evidence bundles count as verified: name, issuer, and subject or subject_regexp")

	load := func(cmd *cobra.Command, file string) (config.Config, error) {
		if file == "" {
			file = configPath
		}
		flags := map[string]string{}
		for name, key := range flagKeys {
			if f := cmd.Flags().Lookup(name); f != nil && f.Changed {
				flags[key] = f.Value.String()
			}
		}
		return config.Load(config.LoadOptions{File: file, Env: config.OSEnv, Flags: flags})
	}

	root.AddCommand(
		serveCmd(load),
		migrateCmd(load),
		configCmd(load),
		mailCmd(load),
		keysCmd(load),
		instanceCmd(load),
		versionCmd(),
		workerHostCmd(),
	)
	return root
}

func serveCmd(load func(*cobra.Command, string) (config.Config, error)) *cobra.Command {
	c := &cobra.Command{
		Use:   "serve",
		Short: "Run the registry",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := load(cmd, "")
			if err != nil {
				return err
			}
			if err := cfg.RequireMasterKey(); err != nil {
				return err
			}
			log := newLogger(cfg.Log)
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if err := app.Run(ctx, cfg, log); err != nil {
				return fmt.Errorf("serve: %w", err)
			}
			return nil
		},
	}
	c.Flags().String("bootstrap", "", "descriptor YAML applied once, on the first start")
	return c
}

func migrateCmd(load func(*cobra.Command, string) (config.Config, error)) *cobra.Command {
	c := &cobra.Command{Use: "migrate", Short: "Manage the database schema"}
	var module string
	c.PersistentFlags().StringVar(&module, "module", "",
		"limit the command to one module's migrations, such as artifacts")
	run := func(action string, to *int) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, _ []string) error {
			cfg, err := load(cmd, "")
			if err != nil {
				return err
			}
			target := -1
			if to != nil {
				target = *to
			}
			return app.Migrate(
				cmd.Context(),
				cfg,
				action,
				target,
				module,
				cmd.OutOrStdout(),
			) //nolint:wrapcheck // names the action
		}
	}
	var to int
	down := &cobra.Command{
		Use:   "down",
		Short: "Revert migrations newer than --to (default: the latest one)",
		RunE:  run("down", &to),
	}
	down.Flags().IntVar(&to, "to", -1,
		"version of the --module stream to revert to; 0 reverts everything")
	c.AddCommand(
		&cobra.Command{Use: "up", Short: "Apply every pending migration", RunE: run("up", nil)},
		down,
		&cobra.Command{
			Use:   "version",
			Short: "Print each module's applied and latest schema versions",
			RunE:  run("version", nil),
		},
	)
	return c
}

func configCmd(load func(*cobra.Command, string) (config.Config, error)) *cobra.Command {
	c := &cobra.Command{Use: "config", Short: "Validate or apply configuration"}
	c.AddCommand(&cobra.Command{
		Use:   "validate [file]",
		Short: "Load and validate the application configuration, printing a redacted summary",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			file := ""
			if len(args) == 1 {
				file = args[0]
			}
			cfg, err := load(cmd, file)
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), cfg.String())
			return nil
		},
	})
	var dryRun bool
	apply := &cobra.Command{
		Use:   "apply <file>",
		Short: "Apply an Artifactory YAML descriptor to the store, printing what changed",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := load(cmd, "")
			if err != nil {
				return err
			}
			return app.ApplyDescriptor( //nolint:wrapcheck // names the command
				cmd.Context(), cfg, args[0], dryRun, cmd.OutOrStdout(),
			)
		},
	}
	apply.Flags().
		BoolVar(&dryRun, "dry-run", false, "check the descriptor and print what would change, writing nothing")
	c.AddCommand(apply)
	return c
}

func mailCmd(load func(*cobra.Command, string) (config.Config, error)) *cobra.Command {
	c := &cobra.Command{Use: "mail", Short: "Check the mail server settings"}
	c.AddCommand(&cobra.Command{
		Use:   "test <recipient>",
		Short: "Send a test message through the stored mail server settings",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := load(cmd, "")
			if err != nil {
				return err
			}
			return app.TestMail( //nolint:wrapcheck // names the command
				cmd.Context(), cfg, args[0], nil, cmd.OutOrStdout(),
			)
		},
	})
	return c
}

func keysCmd(load func(*cobra.Command, string) (config.Config, error)) *cobra.Command {
	c := &cobra.Command{Use: "keys", Short: "Manage the master key"}
	c.AddCommand(&cobra.Command{
		Use:   "rotate",
		Short: "Re-seal every secret under master_key (keeping master_key_previous until done)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := load(cmd, "")
			if err != nil {
				return err
			}
			return app.RotateKeys(
				cmd.Context(),
				cfg,
				cmd.OutOrStdout(),
			) //nolint:wrapcheck // names the command
		},
	})
	return c
}

func instanceCmd(load func(*cobra.Command, string) (config.Config, error)) *cobra.Command {
	c := &cobra.Command{Use: "instance", Short: "Manage this instance's identity"}
	var opts app.CloneOptions
	clone := &cobra.Command{
		Use:   "clone",
		Short: "Prepare a restored copy, before its first start, as an independent clone of --from",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := load(cmd, "")
			if err != nil {
				return err
			}
			// The persistent --base-url sets the configuration's base_url
			// too; the clone writes it as the stored urlBase only when it
			// is given here, so a base_url from the restored file or the
			// environment never passes for the clone's own address.
			if f := cmd.Flags().Lookup("base-url"); f != nil && f.Changed {
				opts.BaseURL = f.Value.String()
			}
			return app.CloneInstance( //nolint:wrapcheck // names the command
				cmd.Context(), cfg, opts, cmd.OutOrStdout(),
			)
		},
	}
	clone.Flags().StringVar(&opts.From, "from", "", "the instance id (jfrt@...) the backup was taken from")
	clone.Flags().BoolVar(&opts.DryRun, "dry-run", false, "print what would change, writing nothing")
	c.AddCommand(clone)
	return c
}

func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the build version",
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "artifactweave %s", buildinfo.Version())
			if c := buildinfo.Commit(); c != "" {
				fmt.Fprintf(cmd.OutOrStdout(), " (%s", c)
				if d := buildinfo.BuildDate(); d != "" {
					fmt.Fprintf(cmd.OutOrStdout(), ", %s", d)
				}
				fmt.Fprint(cmd.OutOrStdout(), ")")
			}
			fmt.Fprintln(cmd.OutOrStdout())
		},
	}
}

// workerHostCmd is the helper process the workers pool starts: it runs
// worker programs over its standard input and output and reads no
// configuration, so a helper holds no secrets (decision 0026, Execution
// hosts). Hidden because only the server starts it.
func workerHostCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "worker-host",
		Short:  "Run worker programs for the server (started by the server)",
		Hidden: true,
		Args:   cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			if code := host.Main(cmd.Context(), os.Stdin, os.Stdout); code != 0 {
				os.Exit(code)
			}
		},
	}
}

func newLogger(c config.Log) *slog.Logger {
	var level slog.Level
	switch c.Level {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}
	if c.Format == "text" {
		return slog.New(slog.NewTextHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stderr, opts))
}

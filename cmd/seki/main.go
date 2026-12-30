// Command seki is the unified TermProto access-control & time-attendance
// daemon, embedded web administration UI, and management CLI.
// When invoked via a symlink or hardlink named sekid, sekiweb, or sekictl,
// it automatically dispatches into the matching mode.
package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
	_ "time/tzdata" // embed IANA timezone database so Europe/Berlin works on Windows without ZONEINFO

	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/logging"
)

// version is the semantic release version (override via -ldflags "-X main.version=...").
var version = "0.6.1"

const (
	groupDaemon = "daemon"
	groupDB     = "db"
	groupConfig = "config"
	groupTools  = "tools"
	groupMeta   = "meta"

	// Shared subcommand names, format identifiers, and table labels.
	cmdList   = "list"
	cmdSet    = "set"
	cmdAdd    = "add"
	cmdMod    = "mod"
	cmdEdit   = "edit"
	cmdRemove = "remove"
	cmdDebug  = "debug"
	cmdServe  = "serve"
	cmdWeb    = "web"
	cmdStatus = "status"

	formatJSON = "json"
	formatYAML = "yaml"
	formatText = "text"
	levelError = "error"

	labelTerminalAddress = "TermProto Address"
	labelDisabled        = "Disabled"
	labelConfigured      = "Configured"
	labelStatus          = "Status"
	labelError           = "Error"

	simStartupDelay = 150 * time.Millisecond
	isoDateTimeFmt  = "2006-01-02 15:04:05"
)

type rootOpts struct {
	socket               string
	configPath           string
	timeaccessConfigPath string
	offlineMode          bool
	offlineFallbackNoted bool
	offlineCache         *offlineReader
	logLevel             string
	logFormat            string
	logger               *slog.Logger
}

func (o *rootOpts) client() *control.Client {
	return control.NewClient(o.socket)
}

func (o *rootOpts) close() {
	if o.offlineCache != nil {
		o.offlineCache.Close()
		o.offlineCache = nil
	}
}

func main() {
	os.Exit(run())
}

func rewriteMulticallArgs(argv0 string, args []string) []string {
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(argv0), ".exe"))
	first := ""
	if len(args) > 0 {
		first = args[0]
	}
	isHelp := first == "help" || first == "-h" || first == "--help"
	switch base {
	case "sekid":
		if !isHelp && first != cmdServe && first != groupDaemon && first != "run" {
			return append([]string{cmdServe}, args...)
		}
	case "sekiweb":
		if !isHelp && first != cmdWeb {
			return append([]string{cmdWeb}, args...)
		}
	}
	return args
}

func run() int {
	opts := &rootOpts{}
	defer opts.close()
	root := newRootCmd(opts)
	if len(os.Args) > 0 {
		root.SetArgs(rewriteMulticallArgs(os.Args[0], os.Args[1:]))
	}
	if err := root.Execute(); err != nil {
		logger := opts.logger
		if logger == nil {
			logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
		}
		logger.Error("command failed", "err", err)
		return 1
	}
	return 0
}

func isServiceCommand(cmd *cobra.Command) bool {
	for cur := cmd; cur != nil; cur = cur.Parent() {
		if cur.Name() == cmdServe || cur.Name() == cmdWeb {
			return true
		}
	}
	return false
}

func newRootCmd(opts *rootOpts) *cobra.Command {
	root := &cobra.Command{
		Use:           "seki",
		Short:         "Unified TermProto daemon, embedded web UI, and management CLI",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if isServiceCommand(cmd) {
				return nil
			}
			l, _, err := logging.Setup(config.LoggingConfig{
				Level:  opts.logLevel,
				Format: opts.logFormat,
			}, cmd.ErrOrStderr())
			if err != nil {
				return fmt.Errorf("setup logging: %w", err)
			}
			opts.logger = l
			return nil
		},
		PersistentPostRun: func(_ *cobra.Command, _ []string) {
			opts.close()
		},
	}

	root.PersistentFlags().StringVarP(&opts.socket, "socket", "s", control.DefaultEndpoint(), "sekid control socket / Windows named pipe (env: SEKI_CONTROL_SOCKET)")
	root.PersistentFlags().StringVarP(&opts.configPath, "config", "c", "", "Path to seki.yaml / seki.json (env: SEKI_CONFIG; auto-discovered when sekid is unreachable)")
	root.PersistentFlags().StringVar(&opts.timeaccessConfigPath, "bridge-config", "", "Path to bridge.yaml / timeaccess.json (env: SEKI_BRIDGE_CONFIG; auto-discovered when sekid is unreachable)")
	root.PersistentFlags().BoolVar(&opts.offlineMode, "offline", false, "Inspect local files/config/DB directly without contacting sekid")
	root.PersistentFlags().StringVar(&opts.logLevel, "log-level", "warn", "Log level: debug, info, warn, error")
	root.PersistentFlags().StringVar(&opts.logFormat, "log-format", formatText, "Log format: json, text")
	_ = root.RegisterFlagCompletionFunc("log-level", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{cmdDebug, "info", "warn", levelError}, cobra.ShellCompDirectiveNoFileComp
	})
	_ = root.RegisterFlagCompletionFunc("log-format", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{formatJSON, formatText}, cobra.ShellCompDirectiveNoFileComp
	})

	root.AddGroup(
		&cobra.Group{ID: groupDaemon, Title: "Daemon Commands:"},
		&cobra.Group{ID: groupDB, Title: "TimeAccess Database Commands:"},
		&cobra.Group{ID: groupConfig, Title: "Configuration Commands:"},
		&cobra.Group{ID: groupTools, Title: "Checks & Debugging Commands:"},
		&cobra.Group{ID: groupMeta, Title: "Utility Commands:"},
	)
	root.SetHelpCommandGroupID(groupMeta)
	root.SetCompletionCommandGroupID(groupMeta)

	root.AddCommand(
		newServeCmd(),
		newWebCmd(),
		newMonitorCmd(opts),
		newModeCmd(opts),
		newPendingCmd(opts),
		newAuditCmd(opts),
		newJobsCmd(opts),
		newBadgesCmd(opts),
		newGroupsCmd(opts),
		newTerminalsCmd(opts),
		newDoorsCmd(opts),
		newOrdersCmd(opts),
		newDBCmd(opts),
		newConfigCmd(opts),
		newCheckCmd(opts),
		newDebugCmd(opts),
		newVersionCmd(),
	)
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "version",
		Short:   "Print seki version",
		GroupID: groupMeta,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "seki %s\n", version); err != nil {
				return fmt.Errorf("write version: %w", err)
			}
			return nil
		},
	}
}

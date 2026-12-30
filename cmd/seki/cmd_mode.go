package main

import (
	"fmt"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
)

func newModeCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "mode",
		Short:   "Inspect or switch sekid's outbound terminal operating mode (active, manual-confirm, read-only)",
		GroupID: groupDaemon,
	}
	parent.AddCommand(
		newModeGetCmd(opts),
		newModeSetCmd(opts),
	)
	return parent
}

func renderModeResponse(cmd *cobra.Command, resp control.TerminalModeResponse, tf tableFlags) error {
	model := tblx.Table{
		Title:   "Terminal Operating Mode",
		Columns: []tblx.Column{tblx.LeftColumn("Setting"), tblx.LeftColumn("Value")},
		Rows: []tblx.Row{
			{"Terminal Mode", resp.TerminalMode},
			{"Read-Only", resp.ReadOnly},
			{"Pending Changes", resp.PendingChanges},
		},
	}
	return renderAndExport(cmd, model, tf)
}

func newModeGetCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:     "get",
		Aliases: []string{cmdStatus, "show"},
		Short:   "Show the current outbound terminal operating mode",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cl := opts.client()
			defer cl.Close()
			resp, err := cl.TerminalMode(cmd.Context())
			if err != nil {
				return fmt.Errorf("get terminal mode: %w", err)
			}
			return renderModeResponse(cmd, resp, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-mode")
	return cmd
}

func newModeSetCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:   "set <active|manual-confirm|read-only>",
		Short: "Switch outbound terminal operating mode at runtime without restarting sekid",
		Args:  cobra.ExactArgs(1),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return []string{
				config.TerminalModeActive,
				config.TerminalModeManualConfirm,
				config.TerminalModeReadOnly,
			}, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			cl := opts.client()
			defer cl.Close()
			resp, err := cl.SetTerminalMode(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("set terminal mode: %w", err)
			}
			return renderModeResponse(cmd, resp, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-mode")
	return cmd
}

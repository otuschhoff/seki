package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/control"
)

func newPendingCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "pending",
		Aliases: []string{"changes", "queue"},
		Short:   "Inspect, verify raw records, approve, or reject staged manual-confirm terminal changes",
		GroupID: groupDaemon,
	}
	parent.AddCommand(
		newPendingListCmd(opts),
		newPendingShowCmd(opts),
		newPendingApproveCmd(opts),
		newPendingBaselineCmd(opts),
		newPendingRejectCmd(opts),
	)
	return parent
}

func newPendingListCmd(opts *rootOpts) *cobra.Command {
	var (
		status string
		tf     tableFlags
	)
	cmd := &cobra.Command{
		Use:     cmdList,
		Aliases: []string{"ls"},
		Short:   "List staged terminal changes (newest first)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cl := opts.client()
			defer cl.Close()
			changes, err := cl.ListPendingChanges(cmd.Context(), status)
			if err != nil {
				return fmt.Errorf("list pending changes: %w", err)
			}
			rows := make([]tblx.Row, 0, len(changes))
			for _, ch := range changes {
				rows = append(rows, tblx.Row{
					ch.ID,
					string(ch.Status),
					ch.CreatedAt.UTC().Format(auditTimestampFmt),
					ch.Source,
					ch.Kind,
					len(ch.Batches),
					ch.RecordCount,
					ch.Summary,
					ch.DecidedBy,
				})
			}
			model := tblx.Table{
				Title: fmt.Sprintf("Pending Terminal Changes (%d)", len(changes)),
				Columns: []tblx.Column{
					tblx.LeftColumn("ID"),
					tblx.LeftColumn("Status"),
					tblx.LeftColumn("CreatedUTC"),
					tblx.LeftColumn("Source"),
					tblx.LeftColumn("Kind"),
					tblx.RightColumn("Targets"),
					tblx.RightColumn("Records"),
					tblx.LeftColumn("Summary"),
					tblx.LeftColumn("DecidedBy"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "Filter by status: pending, applied, rejected, failed (empty for all)")
	addTableFlags(cmd, &tf, "sekid-pending")
	return cmd
}

func newPendingShowCmd(opts *rootOpts) *cobra.Command {
	var (
		rawOnly bool
		tf      tableFlags
	)
	cmd := &cobra.Command{
		Use:     "show <change-id>",
		Aliases: []string{"get", "inspect"},
		Short:   "Inspect a staged change including all exact raw TermProto wire records",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cl := opts.client()
			defer cl.Close()
			ch, err := cl.GetPendingChange(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get pending change %q: %w", args[0], err)
			}
			if rawOnly {
				return writePendingRaw(cmd, ch)
			}
			return renderPendingDetail(cmd, ch, tf)
		},
	}
	cmd.Flags().BoolVar(&rawOnly, "raw", false, "Print raw TermProto wire records grouped by target address")
	addTableFlags(cmd, &tf, "sekid-pending-detail")
	return cmd
}

func writePendingRaw(cmd *cobra.Command, ch seki.PendingChange) error {
	out := cmd.OutOrStdout()
	if _, err := fmt.Fprintf(out, "# %s [%s] %s (%s) — %s\n",
		ch.ID, ch.Status, ch.CreatedAt.UTC().Format(auditTimestampFmt), ch.Source, ch.Summary); err != nil {
		return fmt.Errorf("write header: %w", err)
	}
	for _, b := range ch.Batches {
		label := b.Address
		if b.TerminalName != "" {
			label = fmt.Sprintf("%s (%s / %s)", b.Address, b.TerminalID, b.TerminalName)
		}
		if _, err := fmt.Fprintf(out, "\n## Target %s (%d records)\n", label, len(b.Records)); err != nil {
			return fmt.Errorf("write batch header: %w", err)
		}
		for _, rec := range b.Records {
			if _, err := fmt.Fprintln(out, rec); err != nil {
				return fmt.Errorf("write record: %w", err)
			}
		}
	}
	return nil
}

func renderPendingDetail(cmd *cobra.Command, ch seki.PendingChange, tf tableFlags) error {
	rows := make([]tblx.Row, 0, ch.RecordCount)
	for _, b := range ch.Batches {
		target := b.Address
		if b.TerminalName != "" {
			target = b.Address + " " + b.TerminalName
		}
		for idx, rec := range b.Records {
			rows = append(rows, tblx.Row{
				idx + 1,
				target,
				b.TerminalID,
				rec,
			})
		}
	}
	title := fmt.Sprintf("Change %s [%s] (%s) — %s", ch.ID, ch.Status, ch.Source, ch.Summary)
	if ch.DecidedAt != nil {
		title += fmt.Sprintf(" | decided %s by %s", ch.DecidedAt.UTC().Format(auditTimestampFmt), ch.DecidedBy)
	}
	if strings.TrimSpace(ch.Error) != "" {
		title += " | error: " + ch.Error
	}
	model := tblx.Table{
		Title: title,
		Columns: []tblx.Column{
			tblx.RightColumn("#"),
			tblx.LeftColumn("Target"),
			tblx.LeftColumn("TerminalID"),
			tblx.LeftColumn("Raw TermProto Record"),
		},
		Rows: rows,
	}
	return renderAndExport(cmd, model, tf)
}

type pendingDecisionSpec struct {
	use      string
	aliases  []string
	short    string
	verb     string
	noteHelp string
	execute  func(*control.Client, context.Context, string, string) (seki.PendingChange, error)
}

func newPendingDecisionCmd(opts *rootOpts, spec pendingDecisionSpec) *cobra.Command {
	var (
		note string
		tf   tableFlags
	)
	cmd := &cobra.Command{
		Use:     spec.use,
		Aliases: spec.aliases,
		Short:   spec.short,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cl := opts.client()
			defer cl.Close()
			ch, err := spec.execute(cl, cmd.Context(), args[0], note)
			if err != nil {
				return fmt.Errorf("%s pending change %q: %w", spec.verb, args[0], err)
			}
			return renderPendingDecision(cmd, ch, tf)
		},
	}
	cmd.Flags().StringVar(&note, "note", "", spec.noteHelp)
	addTableFlags(cmd, &tf, "sekid-pending-decision")
	return cmd
}

func newPendingApproveCmd(opts *rootOpts) *cobra.Command {
	return newPendingDecisionCmd(opts, pendingDecisionSpec{
		use:      "approve <change-id>",
		aliases:  []string{"confirm", "apply"},
		short:    "Approve a staged manual-confirm change and transmit its exact records to terminals",
		verb:     "approve",
		noteHelp: "Optional operator verification note stored in the audit trail",
		execute:  (*control.Client).ApprovePendingChange,
	})
}

func newPendingBaselineCmd(opts *rootOpts) *cobra.Command {
	return newPendingDecisionCmd(opts, pendingDecisionSpec{
		use:      "baseline <change-id>",
		aliases:  []string{"seed", "synced"},
		short:    "Accept a staged change as the persistent terminal baseline without transmitting anything",
		verb:     "baseline",
		noteHelp: "Optional note recorded in the audit trail (e.g. hardware already synced)",
		execute:  (*control.Client).AcceptPendingBaseline,
	})
}

func newPendingRejectCmd(opts *rootOpts) *cobra.Command {
	return newPendingDecisionCmd(opts, pendingDecisionSpec{
		use:      "reject <change-id>",
		aliases:  []string{"discard", "cancel"},
		short:    "Reject and discard a staged manual-confirm change without transmitting anything",
		verb:     "reject",
		noteHelp: "Optional reason recorded in the audit trail",
		execute:  (*control.Client).RejectPendingChange,
	})
}

func renderPendingDecision(cmd *cobra.Command, ch seki.PendingChange, tf tableFlags) error {
	decided := ""
	if ch.DecidedAt != nil {
		decided = ch.DecidedAt.UTC().Format(auditTimestampFmt)
	}
	model := tblx.Table{
		Title:   "Pending Change Decision",
		Columns: []tblx.Column{tblx.LeftColumn("Field"), tblx.LeftColumn("Value")},
		Rows: []tblx.Row{
			{"ID", ch.ID},
			{labelStatus, string(ch.Status)},
			{"Source", ch.Source},
			{"Kind", ch.Kind},
			{"Records", ch.RecordCount},
			{"Summary", ch.Summary},
			{"DecidedUTC", decided},
			{"DecidedBy", ch.DecidedBy},
			{"Note", ch.DecisionNote},
			{labelError, ch.Error},
		},
	}
	return renderAndExport(cmd, model, tf)
}

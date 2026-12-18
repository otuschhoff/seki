package main

import (
	"fmt"
	"time"

	"github.com/otuschhoff/tblx"
	tblxcli "github.com/otuschhoff/tblx/cli"
	"github.com/otuschhoff/tblx/cobraflags"
	"github.com/otuschhoff/tblx/export"
	"github.com/spf13/cobra"
)

type tableFlags struct {
	view   tblx.ViewOptions
	export export.Options
}

func addTableFlags(cmd *cobra.Command, tf *tableFlags, baseName string) {
	tf.export.BaseName = baseName
	tf.export.NeutralizeCSVFormulas = true
	cobraflags.AddViewFlags(cmd, &tf.view)
	cobraflags.AddExportFlags(cmd, &tf.export)
}

func renderAndExport(cmd *cobra.Command, model tblx.Table, tf tableFlags) error {
	filtered, err := model.ApplyView(tf.view)
	if err != nil {
		return fmt.Errorf("apply table view: %w", err)
	}
	if err := tblxcli.RenderToChecked(cmd.OutOrStdout(), filtered, tblxcli.Options{}); err != nil {
		return fmt.Errorf("render table: %w", err)
	}
	if len(tf.export.Requested()) > 0 {
		if err := export.WriteWithAnnouncements(filtered, tf.export, cmd.ErrOrStderr()); err != nil {
			return fmt.Errorf("export table: %w", err)
		}
	}
	return nil
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format(isoDateTimeFmt)
}

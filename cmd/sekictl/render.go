package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/otuschhoff/tblx"
	tblxcli "github.com/otuschhoff/tblx/cli"
	"github.com/otuschhoff/tblx/cobraflags"
	"github.com/otuschhoff/tblx/export"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/control"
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

func shouldColor(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" || strings.EqualFold(os.Getenv("TERM"), "dumb") {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info != nil && info.Mode()&os.ModeCharDevice != 0
}

func renderAndExport(cmd *cobra.Command, model tblx.Table, tf tableFlags) error {
	filtered, err := model.ApplyView(tf.view)
	if err != nil {
		return fmt.Errorf("apply table view: %w", err)
	}
	out := cmd.OutOrStdout()
	cliOpts := tblxcli.Options{
		Color:    shouldColor(out),
		Sanitize: true,
	}
	if err := tblxcli.RenderToChecked(out, filtered, cliOpts); err != nil {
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

func toneRow(row tblx.Row, tone tblx.Tone) {
	for i, cell := range row {
		if c, ok := cell.(tblx.Cell); ok {
			c.Tone = tone
			row[i] = c
		} else {
			row[i] = tblx.Cell{Value: cell, Text: fmt.Sprint(cell), Tone: tone}
		}
	}
}

func muteRow(row tblx.Row) {
	toneRow(row, tblx.ToneMuted)
}

func accessGroupStateCell(state string) tblx.Cell {
	tone := tblx.ToneMuted
	switch state {
	case control.AccessGroupStateActive:
		tone = tblx.ToneSuccess
	case control.AccessGroupStateDeleted:
		tone = tblx.ToneCritical
	}
	return tblx.Cell{Value: state, Text: state, Tone: tone}
}

func companyLabel(id int, name string) string {
	if s := strings.TrimSpace(name); s != "" {
		return s
	}
	return strconv.Itoa(id)
}

func hasAssignedBadge(badgeID string) bool {
	s := strings.TrimSpace(badgeID)
	return s != "" && strings.TrimLeft(s, "0") != ""
}

func displayBadgeID(badgeID string) string {
	if !hasAssignedBadge(badgeID) {
		return "-"
	}
	return strings.TrimSpace(badgeID)
}

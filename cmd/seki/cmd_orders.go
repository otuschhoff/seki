package main

import (
	"fmt"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/control"
)

func newOrdersCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:     "orders",
		Short:   "List retained Seki orders",
		GroupID: groupDaemon,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			resp, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) (control.OrdersResponse, error) {
				return r.ListOrders(cmd.Context())
			})
			if err != nil {
				return err
			}
			rows := make([]tblx.Row, 0, len(resp.Orders))
			for _, o := range resp.Orders {
				rows = append(rows, tblx.Row{
					o.ID,
					o.OrderType,
					o.State,
					o.File,
					fmt.Sprintf("%d/%d", o.RecordsSent, o.RecordsTotal),
					formatTime(o.CreatedAt),
					formatTime(o.FinishedAt),
					o.ErrorMessage,
				})
			}
			model := tblx.Table{
				Title: fmt.Sprintf("Seki Orders (%d)", len(resp.Orders)),
				Columns: []tblx.Column{
					tblx.LeftColumn("OrderID"),
					tblx.LeftColumn("Type"),
					tblx.LeftColumn("State"),
					tblx.LeftColumn("File"),
					tblx.RightColumn("Sent/Total"),
					tblx.LeftColumn("CreatedAt"),
					tblx.LeftColumn("FinishedAt"),
					tblx.LeftColumn("Error"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-orders")
	return cmd
}

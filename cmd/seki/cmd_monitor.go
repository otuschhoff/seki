package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/control"
)

const (
	defaultMonitorHistory = 20
	monitorLevelWidth     = 5
)

func newMonitorCmd(opts *rootOpts) *cobra.Command {
	var (
		history   int
		level     string
		component string
		jsonOut   bool
	)
	cmd := &cobra.Command{
		Use:     "monitor",
		Aliases: []string{"mon", "events"},
		Short:   "Stream live events and actions from sekid in real time",
		GroupID: groupTools,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			cl := opts.client()
			defer cl.Close()

			out := cmd.OutOrStdout()
			if !jsonOut {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "monitoring sekid at %s (level=%s, history=%d) — press Ctrl-C to stop\n",
					cl.Endpoint(), level, history)
			}

			var keysBuf []string
			err := cl.StreamEvents(ctx, control.EventStreamOptions{
				History:   history,
				MinLevel:  level,
				Component: component,
			}, func(ev control.Event) error {
				if jsonOut {
					raw, merr := json.Marshal(ev)
					if merr != nil {
						return fmt.Errorf("marshal monitor event: %w", merr)
					}
					if _, werr := fmt.Fprintln(out, string(raw)); werr != nil {
						return fmt.Errorf("write json event: %w", werr)
					}
					return nil
				}
				if _, werr := fmt.Fprintln(out, formatMonitorEvent(ev, &keysBuf)); werr != nil {
					return fmt.Errorf("write monitor event: %w", werr)
				}
				return nil
			})
			if errors.Is(err, context.Canceled) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("stream events: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&history, "history", defaultMonitorHistory, "Number of recent buffered events to replay on connect")
	cmd.Flags().StringVar(&level, "level", "info", "Minimum event level: debug, info, warn, error")
	cmd.Flags().StringVar(&component, "component", "", "Filter by component substring (e.g. termproto, timeaccess-bridge, control-ipc)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Emit raw NDJSON event lines")
	_ = cmd.RegisterFlagCompletionFunc("level", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{cmdDebug, "info", "warn", levelError}, cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

func formatMonitorEvent(ev control.Event, keysBuf *[]string) string {
	var b strings.Builder
	b.WriteString(formatTime(ev.Timestamp))
	b.WriteString(" [")
	lvl := strings.ToUpper(ev.Level)
	b.WriteString(lvl)
	for i := len(lvl); i < monitorLevelWidth; i++ {
		b.WriteByte(' ')
	}
	b.WriteByte(']')
	if ev.Component != "" {
		b.WriteString(" [")
		b.WriteString(ev.Component)
		b.WriteByte(']')
	}
	b.WriteByte(' ')
	b.WriteString(ev.Message)
	if len(ev.Attrs) > 0 {
		keys := (*keysBuf)[:0]
		for k := range ev.Attrs {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		*keysBuf = keys
		for _, k := range keys {
			b.WriteByte(' ')
			b.WriteString(k)
			b.WriteByte('=')
			fmt.Fprint(&b, ev.Attrs[k])
		}
	}
	return b.String()
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/internal/bundle"
	"github.com/otuschhoff/seki/internal/fsutil"
)

const (
	defaultBundleAuditLimit = 200
	bundleFilePerm          = bundle.FilePerm
	redactedPlaceholder     = bundle.RedactedPlaceholder
)

type bundleMeta struct {
	GeneratedAt time.Time         `json:"generated_at"`
	Version     string            `json:"sekictl_version"`
	OS          string            `json:"os"`
	Arch        string            `json:"arch"`
	OfflineMode bool              `json:"offline_mode"`
	RedactPII   bool              `json:"redact_pii"`
	AuditLimit  int               `json:"audit_limit"`
	Errors      map[string]string `json:"errors,omitempty"`
}

func newDebugBundleCmd(opts *rootOpts) *cobra.Command {
	var (
		outPath   string
		limit     int
		redactPII bool
	)
	cmd := &cobra.Command{
		Use:     "bundle",
		Aliases: []string{"support-bundle"},
		Short:   "Collect a redacted diagnostic .tar.gz support bundle (live IPC or --offline)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			now := time.Now().UTC()
			target := strings.TrimSpace(outPath)
			if target == "" {
				target = fmt.Sprintf("seki-bundle-%s.tar.gz", now.Format(bundle.TimestampLayout))
			}
			if limit < 0 {
				limit = 0
			}
			var (
				files   []bundle.File
				meta    bundleMeta
				offline bool
			)
			_, offline, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) (struct{}, error) {
				files, meta = collectDiagnosticBundle(cmd.Context(), r, now, limit, redactPII)
				return struct{}{}, nil
			})
			if err != nil {
				return err
			}
			meta.OfflineMode = offline
			metaJSON, err := json.MarshalIndent(meta, "", "  ")
			if err != nil {
				return fmt.Errorf("marshal bundle metadata: %w", err)
			}
			allFiles := make([]bundle.File, 0, len(files)+1)
			allFiles = append(allFiles, bundle.File{Name: "meta.json", Data: metaJSON})
			allFiles = append(allFiles, files...)

			archive, err := bundle.BuildTarGz(allFiles, now)
			if err != nil {
				return fmt.Errorf("build bundle archive: %w", err)
			}
			if err := fsutil.AtomicWriteFile(target, archive, bundleFilePerm); err != nil {
				return fmt.Errorf("write diagnostic bundle %q: %w", target, err)
			}

			rows := make([]tblx.Row, 0, len(allFiles))
			for _, f := range allFiles {
				rows = append(rows, tblx.Row{f.Name, len(f.Data)})
			}
			model := tblx.Table{
				Title:   fmt.Sprintf("Diagnostic Bundle Written: %s (%d bytes, %d section errors)", target, len(archive), len(meta.Errors)),
				Columns: []tblx.Column{tblx.LeftColumn("File"), tblx.RightColumn("Bytes")},
				Rows:    rows,
			}
			return renderAndExport(cmd, model, tableFlags{})
		},
	}
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "Output .tar.gz file path (default seki-bundle-YYYYMMDD-HHMMSSZ.tar.gz)")
	cmd.Flags().IntVar(&limit, "limit", defaultBundleAuditLimit, "Maximum recent audit entries included per stream (0 = skip)")
	cmd.Flags().BoolVar(&redactPII, "redact-pii", true, "Redact badge numbers and raw swipe payloads in audit excerpts")
	return cmd
}

func collectDiagnosticBundle(ctx context.Context, r stateReader, now time.Time, limit int, redactPII bool) ([]bundle.File, bundleMeta) {
	errs := make(map[string]string)
	var files []bundle.File

	if cl, ok := r.(*control.Client); ok {
		ping, err := cl.Ping(ctx)
		bundle.AppendJSON(&files, errs, "ping.json", ping, err)
	}
	terms, err := r.ListTerminals(ctx)
	bundle.AppendJSON(&files, errs, "terminals.json", terms, err)

	ords, err := r.ListOrders(ctx)
	bundle.AppendJSON(&files, errs, "orders.json", ords, err)

	dbCfg, err := r.DBConfig(ctx)
	bundle.AppendJSON(&files, errs, "db_config.json", dbCfg, err)

	dbHealth, err := r.DBHealth(ctx)
	bundle.AppendJSON(&files, errs, "db_health.json", dbHealth, err)

	recStatus, err := r.RecordingStatus(ctx)
	bundle.AppendJSON(&files, errs, "recording_status.json", recStatus, err)

	audStatus, err := r.AuditStatus(ctx)
	bundle.AppendJSON(&files, errs, "audit_status.json", audStatus, err)

	if limit > 0 {
		cfgEntries, cerr := r.AuditConfigEntries(ctx, "", limit, "", "", "")
		if cerr == nil && redactPII {
			cfgEntries = bundle.RedactConfigAuditEntries(cfgEntries)
		}
		bundle.AppendJSON(&files, errs, "audit_changes.json", cfgEntries, cerr)

		termEntries, terr := r.AuditTerminalEntries(ctx, "", limit, "", "", "")
		if terr == nil && redactPII {
			termEntries = bundle.RedactTerminalAuditEntries(termEntries)
		}
		bundle.AppendJSON(&files, errs, "audit_bookings.json", termEntries, terr)
	}

	meta := bundleMeta{
		GeneratedAt: now,
		Version:     version,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		RedactPII:   redactPII,
		AuditLimit:  limit,
	}
	if len(errs) > 0 {
		meta.Errors = errs
	}
	return files, meta
}

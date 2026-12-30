package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/otuschhoff/seki/internal/fsutil"
)

const exportFilePerm = 0o600

// BadgeExportComponent periodically exports active badge records as CSV
// (<badge>,0,0,<field17>\r\n) to a configured local or UNC output path.
type BadgeExportComponent struct {
	sql SQLProvider
	cfg BadgeExportConfig
}

// NewBadgeExportComponent constructs a BadgeExportComponent.
func NewBadgeExportComponent(sqlStore SQLProvider, cfg BadgeExportConfig) *BadgeExportComponent {
	return &BadgeExportComponent{sql: sqlStore, cfg: cfg}
}

// ID returns the unique component identifier.
func (c *BadgeExportComponent) ID() string { return ComponentBadgeExport }

// Name returns the human-readable component name.
func (c *BadgeExportComponent) Name() string { return "External CSV Badge Export" }

// Description explains what BadgeExportComponent maintains.
func (c *BadgeExportComponent) Description() string {
	return "Writes active badge CSV records (<badge>,0,0,<ext>) atomically to the configured output path"
}

// Run queries active badges and writes the CSV file atomically (or logs count in dry-run).
func (c *BadgeExportComponent) Run(ctx context.Context, dryRun bool, logger *slog.Logger) (RunResult, error) {
	outPath := strings.TrimSpace(c.cfg.OutputPath)
	if outPath == "" {
		return RunResult{}, errors.New("badge_export.output_path is not configured")
	}

	lines, err := c.loadExportLines(ctx)
	if err != nil {
		return RunResult{}, err
	}
	if dryRun {
		logger.InfoContext(ctx, "badge_export dry-run prepared CSV", "rows", len(lines), "target", outPath)
		return RunResult{
			Items:   len(lines),
			Summary: fmt.Sprintf("dry-run prepared %d badge CSV row(s) for %s", len(lines), outPath),
		}, nil
	}

	var b strings.Builder
	for _, line := range lines {
		b.WriteString(line)
		b.WriteString("\r\n")
	}
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, fsutil.DirPerm); err != nil {
		return RunResult{}, fmt.Errorf("ensure export dir %q: %w", dir, err)
	}
	tmpPath := outPath + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(b.String()), exportFilePerm); err != nil {
		return RunResult{}, fmt.Errorf("write temp export %q: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return RunResult{}, fmt.Errorf("rename export %q: %w", outPath, err)
	}
	return RunResult{
		Items:   len(lines),
		Summary: fmt.Sprintf("exported %d badge row(s) to %s", len(lines), outPath),
	}, nil
}

func (c *BadgeExportComponent) loadExportLines(ctx context.Context) ([]string, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT COALESCE(CONVERT(varchar(32), CAST(P1.PEAUSWEIS AS bigint)), ''),
		COALESCE(CONVERT(varchar(128), I.PIZFELD17), '')
		FROM dbo.PERSONAL P1
		LEFT JOIN dbo.PERSONALINFO I ON I.PIPEID = P1.PEID
		WHERE P1.PEGUELTIG_AB = (
			SELECT MAX(P2.PEGUELTIG_AB) FROM dbo.PERSONAL P2
			WHERE P2.PEFINR = P1.PEFINR AND P2.PENR = P1.PENR AND P2.PEGUELTIG_AB <= GETDATE()
		)
		AND COALESCE(P1.PEAUSWEIS, 0) <> 0
		ORDER BY P1.PEFINR, P1.PENR`
	rows, err := db.QueryContext(qCtx, q)
	if err != nil {
		c.sql.TraceSQL("BadgeExport.Load", q, started, 0, err)
		return nil, fmt.Errorf("query PERSONAL/PERSONALINFO for export: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []string
	for rows.Next() {
		var badge, ext string
		if err := rows.Scan(&badge, &ext); err != nil {
			return nil, fmt.Errorf("scan badge export row: %w", err)
		}
		out = append(out, fmt.Sprintf("%s,0,0,%s", strings.TrimSpace(badge), strings.TrimSpace(ext)))
	}
	rerr := rows.Err()
	c.sql.TraceSQL("BadgeExport.Load", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate badge export rows: %w", rerr)
	}
	return out, nil
}

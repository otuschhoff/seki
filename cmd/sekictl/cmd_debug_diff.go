package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/pcapverify"
)

const (
	diffStatusMatch    = "MATCH"
	diffStatusMismatch = "MISMATCH"
	diffStatusWarn     = "WARN"
	diffStatusPass     = "PASS"
	diffStatusFail     = "FAIL"

	TermProtoHeaderLine      = "000-00"
	zutrittFilePrefix      = "ZUTRITT."
	spoolPrefixLen         = 20
	maxStagingDiffBytes    = 64 << 20 // 64 MiB safety cap for staging files
	bookingScannerMaxBytes = 256 * 1024
	defaultDiffSampleLimit = 20
)

type lineDiffReport struct {
	LegacyCount int
	SekiCount   int
	Matched     int
	LegacyOnly  []string
	SekiOnly    []string
}

type bookingReplayReport struct {
	Files       int
	TotalLines  int
	TimeCount   int
	AccessCount int
	StatusCount int
	ErrorLines  []string
}

type pcapParityReport struct {
	Verify           pcapverify.Report
	DataElevenTotal  int
	MatchedMaster    int
	MatchedRule      int
	ControlCommands  int // Y9, >9, U1, U7, T0/T1/T2/T8, etc.
	UnmatchedRecords []string
}

type diffSampleRow struct {
	Check  string
	Source string
	Record string
}

func newDebugDiffSyncCmd(opts *rootOpts) *cobra.Command {
	var (
		sendRecPath  string
		zutrittDir   string
		bookingPaths []string
		pcapPath     string
		pcapPort     uint16
		sampleLimit  int
		tf           tableFlags
	)
	cmd := &cobra.Command{
		Use:   "diff-sync",
		Short: "Read-only parity check comparing reference staging/booking/PCAP artifacts (SEND.REC, ZUTRITT.*, bookings, PCAP) against seki",
		Long: strings.TrimSpace(`
Perform read-only parity verification comparing reference staging files, booking logs, and packet captures against seki.
Never sends packets to terminals and never writes to SQL Server.

Supported artifacts (combine any or all):
  --send-rec <file>       Diff legacy SEND.REC against live SQL BuildSendRec output
  --zutritt-dir <dir>     Diff legacy ZUTRITT.<TEINDEX> files against live SQL BuildZutrittFiles output
  --bookings <file>       Replay historical bookings_*.dat / stream01.booking lines through ParseBooking (repeatable)
  --pcap <file>           Verify UDP :30464 round-trip and compare legacy DataEleven records against live SQL output
`),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if sendRecPath == "" && zutrittDir == "" && len(bookingPaths) == 0 && pcapPath == "" {
				return errors.New("specify at least one artifact flag: --send-rec, --zutritt-dir, --bookings, or --pcap")
			}

			ctx := cmd.Context()
			needSQL := sendRecPath != "" || zutrittDir != "" || pcapPath != ""

			var (
				accCfg    TimeAccess.Config
				terminals []TimeAccess.Terminal
				employees []TimeAccess.Employee
				rules     []TimeAccess.AccessRule
			)
			cfgPath := resolveConfigPath(opts.configPath)
			accPath := resolveTimeAccessConfigPath(opts.TimeAccessConfigPath, cfgPath)
			if accPath != "" {
				var err error
				accCfg, err = TimeAccess.LoadConfig(accPath)
				if err != nil {
					if needSQL {
						return fmt.Errorf("load TimeAccess config %q: %w", accPath, err)
					}
					accCfg = TimeAccess.DefaultConfig(TimeAccess.ModeInMemory)
				}
			} else {
				if needSQL {
					return errors.New("TimeAccess config required for SQL parity checks (pass --bridge-config or set SEKI_BRIDGE_CONFIG)")
				}
				accCfg = TimeAccess.DefaultConfig(TimeAccess.ModeInMemory)
			}

			if needSQL {
				store, err := TimeAccess.OpenMSSQLStore(ctx, accCfg.SQLDSN)
				if err != nil {
					return fmt.Errorf("connect TimeAccess SQL: %w", err)
				}
				defer func() { _ = store.Close() }()

				terminals, err = store.LoadActiveTerminals(ctx)
				if err != nil {
					return fmt.Errorf("load active terminals from SQL: %w", err)
				}
				if sendRecPath != "" || pcapPath != "" {
					employees, err = store.LoadActiveEmployees(ctx, nil)
					if err != nil {
						return fmt.Errorf("load active employees from SQL: %w", err)
					}
				}
				if zutrittDir != "" || pcapPath != "" {
					rules, err = store.LoadAccessRules(ctx)
					if err != nil {
						return fmt.Errorf("load access rules from SQL: %w", err)
					}
				}
			}

			var (
				summaryRows []tblx.Row
				samples     []diffSampleRow
				hasFailures bool
			)

			// 1. SEND.REC parity diff
			if sendRecPath != "" {
				rep, err := compareSendRec(sendRecPath, employees, terminals)
				if err != nil {
					return err
				}
				status := tblx.Cell{Value: diffStatusMatch, Text: diffStatusMatch, Tone: tblx.ToneSuccess}
				if len(rep.LegacyOnly) > 0 || len(rep.SekiOnly) > 0 {
					status = tblx.Cell{Value: diffStatusMismatch, Text: diffStatusMismatch, Tone: tblx.ToneWarning}
					hasFailures = true
				}
				summaryRows = append(summaryRows, tblx.Row{
					"SEND.REC",
					status,
					fmt.Sprintf("legacy=%d seki=%d matched=%d legacy_only=%d seki_only=%d",
						rep.LegacyCount, rep.SekiCount, rep.Matched, len(rep.LegacyOnly), len(rep.SekiOnly)),
				})
				samples = appendDiffSamples(samples, "SEND.REC", "legacy-only", rep.LegacyOnly, sampleLimit)
				samples = appendDiffSamples(samples, "SEND.REC", "seki-only", rep.SekiOnly, sampleLimit)
			}

			// 2. ZUTRITT.* directory parity diff
			if zutrittDir != "" {
				perFile, err := compareZutrittDir(zutrittDir, rules, terminals)
				if err != nil {
					return err
				}
				names := make([]string, 0, len(perFile))
				for name := range perFile {
					names = append(names, name)
				}
				sort.Strings(names)
				for _, name := range names {
					rep := perFile[name]
					status := tblx.Cell{Value: diffStatusMatch, Text: diffStatusMatch, Tone: tblx.ToneSuccess}
					if len(rep.LegacyOnly) > 0 || len(rep.SekiOnly) > 0 {
						status = tblx.Cell{Value: diffStatusMismatch, Text: diffStatusMismatch, Tone: tblx.ToneWarning}
						hasFailures = true
					}
					summaryRows = append(summaryRows, tblx.Row{
						name,
						status,
						fmt.Sprintf("legacy=%d seki=%d matched=%d legacy_only=%d seki_only=%d",
							rep.LegacyCount, rep.SekiCount, rep.Matched, len(rep.LegacyOnly), len(rep.SekiOnly)),
					})
					samples = appendDiffSamples(samples, name, "legacy-only", rep.LegacyOnly, sampleLimit)
					samples = appendDiffSamples(samples, name, "seki-only", rep.SekiOnly, sampleLimit)
				}
			}

			// 3. Historical booking replay
			if len(bookingPaths) > 0 {
				rep, err := replayBookingFiles(bookingPaths, accCfg.Layout, accCfg.Location())
				if err != nil {
					return err
				}
				status := tblx.Cell{Value: diffStatusPass, Text: diffStatusPass, Tone: tblx.ToneSuccess}
				if len(rep.ErrorLines) > 0 {
					status = tblx.Cell{Value: diffStatusFail, Text: diffStatusFail, Tone: tblx.ToneCritical}
					hasFailures = true
				}
				summaryRows = append(summaryRows, tblx.Row{
					"Bookings Replay",
					status,
					fmt.Sprintf("files=%d lines=%d time=%d access=%d status=%d errors=%d",
						rep.Files, rep.TotalLines, rep.TimeCount, rep.AccessCount, rep.StatusCount, len(rep.ErrorLines)),
				})
				samples = appendDiffSamples(samples, "Bookings", "parse-error", rep.ErrorLines, sampleLimit)
			}

			// 4. PCAP round-trip + DataEleven wire parity
			if pcapPath != "" {
				rep, err := comparePCAPSync(ctx, pcapPath, pcapPort, employees, rules, terminals)
				if err != nil {
					return err
				}
				rtStatus := tblx.Cell{Value: diffStatusPass, Text: diffStatusPass, Tone: tblx.ToneSuccess}
				if len(rep.Verify.DecodeErrors) > 0 || len(rep.Verify.Mismatches) > 0 {
					rtStatus = tblx.Cell{Value: diffStatusFail, Text: diffStatusFail, Tone: tblx.ToneCritical}
					hasFailures = true
				}
				summaryRows = append(summaryRows, tblx.Row{
					"PCAP Round-Trip",
					rtStatus,
					fmt.Sprintf("udp=%d decoded=%d exact=%d decode_err=%d mismatch=%d",
						rep.Verify.UDPMatched, rep.Verify.DecodedOK, rep.Verify.RoundTripExact,
						len(rep.Verify.DecodeErrors), len(rep.Verify.Mismatches)),
				})
				samples = appendDiffSamples(samples, "PCAP Round-Trip", "decode-err", rep.Verify.DecodeErrors, sampleLimit)
				samples = appendDiffSamples(samples, "PCAP Round-Trip", "mismatch", rep.Verify.Mismatches, sampleLimit)

				wireStatus := tblx.Cell{Value: diffStatusMatch, Text: diffStatusMatch, Tone: tblx.ToneSuccess}
				if len(rep.UnmatchedRecords) > 0 {
					wireStatus = tblx.Cell{Value: diffStatusWarn, Text: diffStatusWarn, Tone: tblx.ToneWarning}
				}
				summaryRows = append(summaryRows, tblx.Row{
					"PCAP DataEleven",
					wireStatus,
					fmt.Sprintf("total=%d master_match=%d rule_match=%d control=%d unmatched=%d",
						rep.DataElevenTotal, rep.MatchedMaster, rep.MatchedRule, rep.ControlCommands, len(rep.UnmatchedRecords)),
				})
				samples = appendDiffSamples(samples, "PCAP DataEleven", "unmatched", rep.UnmatchedRecords, sampleLimit)
			}

			summaryModel := tblx.Table{
				Title: "Reference Artifact vs seki Parity Verification (Read-Only)",
				Columns: []tblx.Column{
					tblx.LeftColumn("Check"),
					tblx.LeftColumn("Status"),
					tblx.LeftColumn("Details"),
				},
				Rows: summaryRows,
			}
			if err := renderAndExport(cmd, summaryModel, tf); err != nil {
				return err
			}

			if len(samples) > 0 {
				diffRows := make([]tblx.Row, 0, len(samples))
				for _, s := range samples {
					diffRows = append(diffRows, tblx.Row{s.Check, s.Source, s.Record})
				}
				diffModel := tblx.Table{
					Title: fmt.Sprintf("Sample Differences / Errors (%d shown)", len(diffRows)),
					Columns: []tblx.Column{
						tblx.LeftColumn("Check"),
						tblx.LeftColumn("Category"),
						tblx.LeftColumn("Record / Detail"),
					},
					Rows: diffRows,
				}
				_, _ = fmt.Fprintln(cmd.OutOrStdout())
				if err := renderAndExport(cmd, diffModel, tableFlags{}); err != nil {
					return err
				}
			}

			if hasFailures {
				return errors.New("parity verification detected differences or parse errors")
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&sendRecPath, "send-rec", "", "Path to legacy SEND.REC file to compare against live SQL BuildSendRec")
	cmd.Flags().StringVar(&zutrittDir, "zutritt-dir", "", "Directory containing legacy ZUTRITT.<TEINDEX> files to compare against live SQL")
	cmd.Flags().StringSliceVar(&bookingPaths, "bookings", nil, "Path(s) to bookings_YYYYMMDD.dat or stream01.booking files to replay through ParseBooking")
	cmd.Flags().StringVar(&pcapPath, "pcap", "", "Path to .pcap/.pcapng capture (UDP :30464) for round-trip and DataEleven wire parity")
	cmd.Flags().Uint16VarP(&pcapPort, "port", "p", config.DefaultUDPPort, "TermProto UDP port to filter when --pcap is set")
	cmd.Flags().IntVarP(&sampleLimit, "limit", "n", defaultDiffSampleLimit, "Maximum sample diff/error lines per category (0 = all)")
	addTableFlags(cmd, &tf, "sekid-diff-sync")
	return cmd
}

func appendDiffSamples(dst []diffSampleRow, check, source string, items []string, limit int) []diffSampleRow {
	n := len(items)
	if limit > 0 && n > limit {
		n = limit
	}
	for i := 0; i < n; i++ {
		dst = append(dst, diffSampleRow{Check: check, Source: source, Record: items[i]})
	}
	return dst
}

func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("file %q size %d bytes exceeds limit %d bytes", path, info.Size(), maxBytes)
	}
	return os.ReadFile(path)
}

// decodeTextAuto decodes UTF-16LE (BOM), UTF-16BE (BOM), UTF-8 (BOM), or ISO-8859-1 bytes.
func decodeTextAuto(raw []byte) string {
	switch {
	case len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE:
		return charset.DecodeUTF16LE(raw)
	case len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF:
		return charset.DecodeUTF16BE(raw[2:])
	case len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF:
		return string(raw[3:])
	default:
		return charset.Decode(raw, charset.ISO88591)
	}
}

func normalizeRecordLines(text string) []string {
	rawLines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		s := strings.TrimRight(l, "\r\x00")
		if strings.TrimSpace(s) == "" || strings.TrimSpace(s) == TermProtoHeaderLine {
			continue
		}
		out = append(out, s)
	}
	return out
}

func diffRecordMultisets(legacyLines, sekiLines []string) lineDiffReport {
	legacyCounts := make(map[string]int, len(legacyLines))
	for _, l := range legacyLines {
		legacyCounts[l]++
	}
	sekiCounts := make(map[string]int, len(sekiLines))
	for _, l := range sekiLines {
		sekiCounts[l]++
	}

	rep := lineDiffReport{
		LegacyCount: len(legacyLines),
		SekiCount:   len(sekiLines),
	}
	for line, lc := range legacyCounts {
		bc := sekiCounts[line]
		rep.Matched += min(lc, bc)
		for i := bc; i < lc; i++ {
			rep.LegacyOnly = append(rep.LegacyOnly, line)
		}
	}
	for line, bc := range sekiCounts {
		lc := legacyCounts[line]
		for i := lc; i < bc; i++ {
			rep.SekiOnly = append(rep.SekiOnly, line)
		}
	}
	slices.Sort(rep.LegacyOnly)
	slices.Sort(rep.SekiOnly)
	return rep
}

func compareSendRec(path string, employees []TimeAccess.Employee, terminals []TimeAccess.Terminal) (lineDiffReport, error) {
	legacyRaw, err := readBoundedFile(path, maxStagingDiffBytes)
	if err != nil {
		return lineDiffReport{}, fmt.Errorf("read legacy SEND.REC %q: %w", path, err)
	}
	sekiRaw, err := TimeAccess.BuildSendRec(employees, terminals)
	if err != nil {
		return lineDiffReport{}, fmt.Errorf("build seki SEND.REC: %w", err)
	}
	return diffRecordMultisets(
		normalizeRecordLines(decodeTextAuto(legacyRaw)),
		normalizeRecordLines(decodeTextAuto(sekiRaw)),
	), nil
}

func compareZutrittDir(dir string, rules []TimeAccess.AccessRule, terminals []TimeAccess.Terminal) (map[string]lineDiffReport, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read zutritt dir %q: %w", dir, err)
	}
	legacyByIdx := make(map[int][]string)
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		upper := strings.ToUpper(ent.Name())
		if !strings.HasPrefix(upper, zutrittFilePrefix) {
			continue
		}
		idxStr := ent.Name()[len(zutrittFilePrefix):]
		idx, err := strconv.Atoi(idxStr)
		if err != nil {
			continue
		}
		raw, err := readBoundedFile(filepath.Join(dir, ent.Name()), maxStagingDiffBytes)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", ent.Name(), err)
		}
		legacyByIdx[idx] = normalizeRecordLines(decodeTextAuto(raw))
	}

	sekiByIdxRaw := TimeAccess.BuildZutrittFiles(rules, terminals)
	allIdx := make(map[int]struct{}, len(legacyByIdx)+len(sekiByIdxRaw))
	for idx := range legacyByIdx {
		allIdx[idx] = struct{}{}
	}
	for idx := range sekiByIdxRaw {
		allIdx[idx] = struct{}{}
	}
	if len(allIdx) == 0 {
		return nil, fmt.Errorf("no ZUTRITT.<TEINDEX> files found in %q or generated from SQL", dir)
	}

	out := make(map[string]lineDiffReport, len(allIdx))
	for idx := range allIdx {
		var sekiLines []string
		if raw, ok := sekiByIdxRaw[idx]; ok {
			sekiLines = normalizeRecordLines(decodeTextAuto(raw))
		}
		out[fmt.Sprintf("%s%d", zutrittFilePrefix, idx)] = diffRecordMultisets(legacyByIdx[idx], sekiLines)
	}
	return out, nil
}

// extractBookingRecord strips an optional "YYYY-MM-DD HH:MM:SS " spool prefix
// (used in stream01.booking) and reverses LegacyBridge's bookings_*.dat archived
// hour-tens shift (X/Y/Z, A/B/C -> 0/1/2) while leaving live records unchanged.
func extractBookingRecord(line string) string {
	s := strings.TrimRight(line, "\r\n\x00")
	if len(s) >= spoolPrefixLen && s[4] == '-' && s[7] == '-' && s[10] == ' ' && s[13] == ':' && s[16] == ':' && s[19] == ' ' {
		s = s[spoolPrefixLen:]
	}
	return TimeAccess.NormalizeArchivedBooking(s)
}

func replayBookingFiles(paths []string, layout TimeAccess.BookingLayout, loc *time.Location) (bookingReplayReport, error) {
	var rep bookingReplayReport
	processLine := func(baseName string, lineNo int, rawLine string) {
		rec := extractBookingRecord(rawLine)
		if strings.TrimSpace(rec) == "" {
			return
		}
		rep.TotalLines++
		parsed, perr := TimeAccess.ParseBooking(rec, layout, loc)
		if perr != nil {
			rep.ErrorLines = append(rep.ErrorLines, fmt.Sprintf("%s:%d: %v", baseName, lineNo, perr))
			return
		}
		switch parsed.Kind {
		case TimeAccess.BookingKindTime:
			rep.TimeCount++
		case TimeAccess.BookingKindAccess:
			rep.AccessCount++
		case TimeAccess.BookingKindStatus:
			rep.StatusCount++
		}
	}

	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return rep, fmt.Errorf("open booking file %q: %w", p, err)
		}
		rep.Files++
		baseName := filepath.Base(p)
		br := bufio.NewReader(f)
		bom, _ := br.Peek(3)
		isUTF16 := len(bom) >= 2 && ((bom[0] == 0xFF && bom[1] == 0xFE) || (bom[0] == 0xFE && bom[1] == 0xFF))
		if isUTF16 {
			raw, rerr := io.ReadAll(io.LimitReader(br, maxStagingDiffBytes))
			_ = f.Close()
			if rerr != nil {
				return rep, fmt.Errorf("read booking file %q: %w", p, rerr)
			}
			for idx, line := range strings.Split(strings.ReplaceAll(decodeTextAuto(raw), "\r\n", "\n"), "\n") {
				processLine(baseName, idx+1, line)
			}
			continue
		}
		if len(bom) == 3 && bom[0] == 0xEF && bom[1] == 0xBB && bom[2] == 0xBF {
			_, _ = br.Discard(3)
		}
		sc := bufio.NewScanner(br)
		sc.Buffer(make([]byte, 4096), bookingScannerMaxBytes)
		lineNo := 0
		for sc.Scan() {
			lineNo++
			processLine(baseName, lineNo, charset.Decode(sc.Bytes(), charset.ISO88591))
		}
		serr := sc.Err()
		_ = f.Close()
		if serr != nil {
			return rep, fmt.Errorf("scan booking file %q: %w", p, serr)
		}
	}
	return rep, nil
}

func isControlDataElevenRecord(rec string) bool {
	if len(rec) < 4 {
		return false
	}
	body := strings.TrimSpace(rec[2:])
	for _, pfx := range []string{"-00", "Y9", ">9", ">8E", "U1", "U7", "T0", "T1", "T2", "T8", ">3"} {
		if strings.HasPrefix(body, pfx) && !strings.HasPrefix(body, ">3p") {
			return true
		}
	}
	return false
}

func comparePCAPSync(
	ctx context.Context,
	pcapPath string,
	port uint16,
	employees []TimeAccess.Employee,
	rules []TimeAccess.AccessRule,
	terminals []TimeAccess.Terminal,
) (pcapParityReport, error) {
	vrep, frames, err := pcapverify.VerifyAndDecodeFile(pcapPath, port)
	if err != nil {
		return pcapParityReport{}, fmt.Errorf("verify pcap %q: %w", pcapPath, err)
	}

	masterSet := make(map[string]struct{})
	if byAddr, err := TimeAccess.BuildMasterRecordBatches(employees, terminals); err == nil {
		for _, recs := range byAddr {
			for _, rec := range recs {
				masterSet[rec] = struct{}{}
			}
		}
	}
	ruleSet := make(map[string]struct{})
	for _, recs := range TimeAccess.BuildAccessRuleBatches(rules, terminals) {
		for _, rec := range recs {
			ruleSet[rec] = struct{}{}
		}
	}

	rep := pcapParityReport{Verify: vrep}
	for _, f := range frames {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		if f.BlockType != TermProto.BlockDataEleven || f.Error != "" {
			continue
		}
		rec := strings.TrimRight(f.Payload, "\r\n\x00")
		if strings.TrimSpace(rec) == "" {
			continue
		}
		rep.DataElevenTotal++
		if _, ok := masterSet[rec]; ok {
			rep.MatchedMaster++
			continue
		}
		if _, ok := ruleSet[rec]; ok {
			rep.MatchedRule++
			continue
		}
		if isControlDataElevenRecord(rec) {
			rep.ControlCommands++
			continue
		}
		rep.UnmatchedRecords = append(rep.UnmatchedRecords, fmt.Sprintf("frame=%d seq=%d %s", f.FrameIndex, f.Seq, rec))
	}
	return rep, nil
}

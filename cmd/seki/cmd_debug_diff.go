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
	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/pcapverify"
	"github.com/otuschhoff/seki/termproto"
)

const (
	diffStatusMatch    = "MATCH"
	diffStatusMismatch = "MISMATCH"
	diffStatusWarn     = "WARN"
	diffStatusPass     = "PASS"
	diffStatusFail     = "FAIL"

	termprotoHeaderLine    = "000-00"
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

type diffSyncFlags struct {
	sendRecPath  string
	zutrittDir   string
	bookingPaths []string
	pcapPath     string
	pcapPort     uint16
	sampleLimit  int
}

type diffSQLSnapshot struct {
	accCfg    timeaccess.Config
	terminals []timeaccess.Terminal
	employees []timeaccess.Employee
	rules     []timeaccess.AccessRule
}

type diffSyncResults struct {
	summaryRows []tblx.Row
	samples     []diffSampleRow
	hasFailures bool
}

func loadDiffSQLSnapshot(ctx context.Context, opts *rootOpts, f diffSyncFlags) (diffSQLSnapshot, error) {
	needSQL := f.sendRecPath != "" || f.zutrittDir != "" || f.pcapPath != ""
	cfgPath := resolveConfigPath(opts.configPath)
	accPath := resolveTimeAccessConfigPath(opts.timeaccessConfigPath, cfgPath)
	var snap diffSQLSnapshot
	switch {
	case accPath != "":
		var err error
		snap.accCfg, err = loadTimeAccessConfigWithFallback(accPath, cfgPath)
		if err != nil {
			if needSQL {
				return snap, fmt.Errorf("load timeaccess config %q: %w", accPath, err)
			}
			snap.accCfg = timeaccess.DefaultConfig(timeaccess.ModeInMemory)
		}
	case needSQL:
		return snap, errors.New("bridge config required for SQL parity checks (pass --bridge-config or set SEKI_BRIDGE_CONFIG)")
	default:
		snap.accCfg = timeaccess.DefaultConfig(timeaccess.ModeInMemory)
	}
	if !needSQL {
		return snap, nil
	}
	store, err := timeaccess.OpenMSSQLStore(ctx, snap.accCfg.SQLDSN)
	if err != nil {
		return snap, fmt.Errorf("connect TimeAccess SQL: %w", err)
	}
	defer func() { _ = store.Close() }()

	if snap.terminals, err = store.LoadActiveTerminals(ctx); err != nil {
		return snap, fmt.Errorf("load active terminals from SQL: %w", err)
	}
	timeaccess.ApplyWideNameTypes(snap.terminals, snap.accCfg.WideNameTerminalTypes)
	if f.sendRecPath != "" || f.pcapPath != "" {
		if snap.employees, err = store.LoadActiveEmployees(ctx, nil); err != nil {
			return snap, fmt.Errorf("load active employees from SQL: %w", err)
		}
	}
	if f.zutrittDir != "" || f.pcapPath != "" {
		if snap.rules, err = store.LoadAccessRules(ctx); err != nil {
			return snap, fmt.Errorf("load access rules from SQL: %w", err)
		}
	}
	return snap, nil
}

func (r *diffSyncResults) appendLineDiff(name string, rep lineDiffReport, sampleLimit int) {
	status := tblx.Cell{Value: diffStatusMatch, Text: diffStatusMatch, Tone: tblx.ToneSuccess}
	if len(rep.LegacyOnly) > 0 || len(rep.SekiOnly) > 0 {
		status = tblx.Cell{Value: diffStatusMismatch, Text: diffStatusMismatch, Tone: tblx.ToneWarning}
		r.hasFailures = true
	}
	r.summaryRows = append(r.summaryRows, tblx.Row{
		name,
		status,
		fmt.Sprintf("legacy=%d seki=%d matched=%d legacy_only=%d seki_only=%d",
			rep.LegacyCount, rep.SekiCount, rep.Matched, len(rep.LegacyOnly), len(rep.SekiOnly)),
	})
	r.samples = appendDiffSamples(r.samples, name, "legacy-only", rep.LegacyOnly, sampleLimit)
	r.samples = appendDiffSamples(r.samples, name, "seki-only", rep.SekiOnly, sampleLimit)
}

func (r *diffSyncResults) runChecks(ctx context.Context, f diffSyncFlags, snap diffSQLSnapshot) error {
	if f.sendRecPath != "" {
		rep, err := compareSendRec(f.sendRecPath, snap.employees, snap.terminals)
		if err != nil {
			return err
		}
		r.appendLineDiff("SEND.REC", rep, f.sampleLimit)
	}
	if f.zutrittDir != "" {
		perFile, err := compareZutrittDir(f.zutrittDir, snap.rules, snap.terminals)
		if err != nil {
			return err
		}
		names := make([]string, 0, len(perFile))
		for name := range perFile {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			r.appendLineDiff(name, perFile[name], f.sampleLimit)
		}
	}
	if len(f.bookingPaths) > 0 {
		rep, err := replayBookingFiles(f.bookingPaths, snap.accCfg.Layout, snap.accCfg.Location())
		if err != nil {
			return err
		}
		status := tblx.Cell{Value: diffStatusPass, Text: diffStatusPass, Tone: tblx.ToneSuccess}
		if len(rep.ErrorLines) > 0 {
			status = tblx.Cell{Value: diffStatusFail, Text: diffStatusFail, Tone: tblx.ToneCritical}
			r.hasFailures = true
		}
		r.summaryRows = append(r.summaryRows, tblx.Row{
			"Bookings Replay",
			status,
			fmt.Sprintf("files=%d lines=%d time=%d access=%d status=%d errors=%d",
				rep.Files, rep.TotalLines, rep.TimeCount, rep.AccessCount, rep.StatusCount, len(rep.ErrorLines)),
		})
		r.samples = appendDiffSamples(r.samples, "Bookings", "parse-error", rep.ErrorLines, f.sampleLimit)
	}
	if f.pcapPath != "" {
		if err := r.runPCAPCheck(ctx, f, snap); err != nil {
			return err
		}
	}
	return nil
}

func (r *diffSyncResults) runPCAPCheck(ctx context.Context, f diffSyncFlags, snap diffSQLSnapshot) error {
	rep, err := comparePCAPSync(ctx, f.pcapPath, f.pcapPort, snap.employees, snap.rules, snap.terminals)
	if err != nil {
		return err
	}
	rtStatus := tblx.Cell{Value: diffStatusPass, Text: diffStatusPass, Tone: tblx.ToneSuccess}
	if len(rep.Verify.DecodeErrors) > 0 || len(rep.Verify.Mismatches) > 0 {
		rtStatus = tblx.Cell{Value: diffStatusFail, Text: diffStatusFail, Tone: tblx.ToneCritical}
		r.hasFailures = true
	}
	r.summaryRows = append(r.summaryRows, tblx.Row{
		"PCAP Round-Trip",
		rtStatus,
		fmt.Sprintf("udp=%d decoded=%d exact=%d decode_err=%d mismatch=%d",
			rep.Verify.UDPMatched, rep.Verify.DecodedOK, rep.Verify.RoundTripExact,
			len(rep.Verify.DecodeErrors), len(rep.Verify.Mismatches)),
	})
	r.samples = appendDiffSamples(r.samples, "PCAP Round-Trip", "decode-err", rep.Verify.DecodeErrors, f.sampleLimit)
	r.samples = appendDiffSamples(r.samples, "PCAP Round-Trip", "mismatch", rep.Verify.Mismatches, f.sampleLimit)

	wireStatus := tblx.Cell{Value: diffStatusMatch, Text: diffStatusMatch, Tone: tblx.ToneSuccess}
	if len(rep.UnmatchedRecords) > 0 {
		wireStatus = tblx.Cell{Value: diffStatusWarn, Text: diffStatusWarn, Tone: tblx.ToneWarning}
	}
	r.summaryRows = append(r.summaryRows, tblx.Row{
		"PCAP DataEleven",
		wireStatus,
		fmt.Sprintf("total=%d master_match=%d rule_match=%d control=%d unmatched=%d",
			rep.DataElevenTotal, rep.MatchedMaster, rep.MatchedRule, rep.ControlCommands, len(rep.UnmatchedRecords)),
	})
	r.samples = appendDiffSamples(r.samples, "PCAP DataEleven", "unmatched", rep.UnmatchedRecords, f.sampleLimit)
	return nil
}

func newDebugDiffSyncCmd(opts *rootOpts) *cobra.Command {
	var (
		f  diffSyncFlags
		tf tableFlags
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
			if f.sendRecPath == "" && f.zutrittDir == "" && len(f.bookingPaths) == 0 && f.pcapPath == "" {
				return errors.New("specify at least one artifact flag: --send-rec, --zutritt-dir, --bookings, or --pcap")
			}
			snap, err := loadDiffSQLSnapshot(cmd.Context(), opts, f)
			if err != nil {
				return err
			}
			var res diffSyncResults
			if err := res.runChecks(cmd.Context(), f, snap); err != nil {
				return err
			}
			return renderDiffSyncOutput(cmd, res, tf)
		},
	}
	cmd.Flags().StringVar(&f.sendRecPath, "send-rec", "", "Path to legacy SEND.REC file to compare against live SQL BuildSendRec")
	cmd.Flags().StringVar(&f.zutrittDir, "zutritt-dir", "", "Directory containing legacy ZUTRITT.<TEINDEX> files to compare against live SQL")
	cmd.Flags().StringSliceVar(&f.bookingPaths, "bookings", nil, "Path(s) to bookings_YYYYMMDD.dat or stream01.booking files to replay through ParseBooking")
	cmd.Flags().StringVar(&f.pcapPath, "pcap", "", "Path to .pcap/.pcapng capture (UDP :30464) for round-trip and DataEleven wire parity")
	cmd.Flags().Uint16VarP(&f.pcapPort, "port", "p", config.DefaultUDPPort, "TermProto UDP port to filter when --pcap is set")
	cmd.Flags().IntVarP(&f.sampleLimit, "limit", "n", defaultDiffSampleLimit, "Maximum sample diff/error lines per category (0 = all)")
	addTableFlags(cmd, &tf, "sekid-diff-sync")
	return cmd
}

func renderDiffSyncOutput(cmd *cobra.Command, res diffSyncResults, tf tableFlags) error {
	summaryModel := tblx.Table{
		Title: "Reference Artifact vs seki Parity Verification (Read-Only)",
		Columns: []tblx.Column{
			tblx.LeftColumn("Check"),
			tblx.LeftColumn("Status"),
			tblx.LeftColumn("Details"),
		},
		Rows: res.summaryRows,
	}
	if err := renderAndExport(cmd, summaryModel, tf); err != nil {
		return err
	}

	if len(res.samples) > 0 {
		diffRows := make([]tblx.Row, 0, len(res.samples))
		for _, s := range res.samples {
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

	if res.hasFailures {
		return errors.New("parity verification detected differences or parse errors")
	}
	return nil
}

func appendDiffSamples(dst []diffSampleRow, check, source string, items []string, limit int) []diffSampleRow {
	n := len(items)
	if limit > 0 && n > limit {
		n = limit
	}
	for i := range n {
		dst = append(dst, diffSampleRow{Check: check, Source: source, Record: items[i]})
	}
	return dst
}

func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	//nolint:gosec // G304: path is an operator-supplied CLI diff artifact path
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	// Bound the read directly via LimitReader (avoiding Stat->ReadFile TOCTOU).
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", path, err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("file %q exceeds limit %d bytes", path, maxBytes)
	}
	return raw, nil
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
		if strings.TrimSpace(s) == "" || strings.TrimSpace(s) == termprotoHeaderLine {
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

func compareSendRec(path string, employees []timeaccess.Employee, terminals []timeaccess.Terminal) (lineDiffReport, error) {
	legacyRaw, err := readBoundedFile(path, maxStagingDiffBytes)
	if err != nil {
		return lineDiffReport{}, fmt.Errorf("read legacy SEND.REC %q: %w", path, err)
	}
	sekiRaw, err := timeaccess.BuildSendRec(employees, terminals)
	if err != nil {
		return lineDiffReport{}, fmt.Errorf("build seki SEND.REC: %w", err)
	}
	return diffRecordMultisets(
		normalizeRecordLines(decodeTextAuto(legacyRaw)),
		normalizeRecordLines(decodeTextAuto(sekiRaw)),
	), nil
}

func compareZutrittDir(dir string, rules []timeaccess.AccessRule, terminals []timeaccess.Terminal) (map[string]lineDiffReport, error) {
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

	sekiByIdxRaw := timeaccess.BuildZutrittFiles(rules, terminals)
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
	return timeaccess.NormalizeArchivedBooking(s)
}

const (
	utf16BOMLen     = 2
	utf8BOMLen      = 3
	minControlLen   = 4
	scanInitBufSize = 4096
)

func replayOneBookingFile(p string, processLine func(baseName string, lineNo int, rawLine string)) error {
	//nolint:gosec // G304: p is an operator-supplied CLI booking archive path
	f, err := os.Open(p)
	if err != nil {
		return fmt.Errorf("open booking file %q: %w", p, err)
	}
	defer func() { _ = f.Close() }()

	baseName := filepath.Base(p)
	br := bufio.NewReader(f)
	bom, _ := br.Peek(utf8BOMLen)
	isUTF16 := len(bom) >= utf16BOMLen && ((bom[0] == 0xFF && bom[1] == 0xFE) || (bom[0] == 0xFE && bom[1] == 0xFF))
	if isUTF16 {
		raw, rerr := io.ReadAll(io.LimitReader(br, maxStagingDiffBytes))
		if rerr != nil {
			return fmt.Errorf("read booking file %q: %w", p, rerr)
		}
		for idx, line := range strings.Split(strings.ReplaceAll(decodeTextAuto(raw), "\r\n", "\n"), "\n") {
			processLine(baseName, idx+1, line)
		}
		return nil
	}
	if len(bom) == utf8BOMLen && bom[0] == 0xEF && bom[1] == 0xBB && bom[2] == 0xBF {
		_, _ = br.Discard(utf8BOMLen)
	}
	sc := bufio.NewScanner(br)
	sc.Buffer(make([]byte, scanInitBufSize), bookingScannerMaxBytes)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		processLine(baseName, lineNo, charset.Decode(sc.Bytes(), charset.ISO88591))
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("scan booking file %q: %w", p, err)
	}
	return nil
}

func replayBookingFiles(paths []string, layout timeaccess.BookingLayout, loc *time.Location) (bookingReplayReport, error) {
	var rep bookingReplayReport
	processLine := func(baseName string, lineNo int, rawLine string) {
		rec := extractBookingRecord(rawLine)
		if strings.TrimSpace(rec) == "" {
			return
		}
		rep.TotalLines++
		parsed, perr := timeaccess.ParseBooking(rec, layout, loc)
		if perr != nil {
			rep.ErrorLines = append(rep.ErrorLines, fmt.Sprintf("%s:%d: %v", baseName, lineNo, perr))
			return
		}
		switch parsed.Kind {
		case timeaccess.BookingKindTime:
			rep.TimeCount++
		case timeaccess.BookingKindAccess:
			rep.AccessCount++
		case timeaccess.BookingKindStatus:
			rep.StatusCount++
		}
	}

	for _, p := range paths {
		if err := replayOneBookingFile(p, processLine); err != nil {
			return rep, err
		}
		rep.Files++
	}
	return rep, nil
}

func isControlDataElevenRecord(rec string) bool {
	if len(rec) < minControlLen {
		return false
	}
	body := strings.TrimSpace(rec[termproto.AddrLen:])
	for _, pfx := range []string{"-00", "Y9", ">9", ">8E", "U1", "U7", "T0", "T1", "T2", "T8", ">3"} {
		if strings.HasPrefix(body, pfx) && !strings.HasPrefix(body, ">3p") {
			return true
		}
	}
	return false
}

func buildExpectedWireSets(employees []timeaccess.Employee, rules []timeaccess.AccessRule, terminals []timeaccess.Terminal) (map[string]struct{}, map[string]struct{}) {
	masterSet := make(map[string]struct{})
	if byAddr, err := timeaccess.BuildMasterRecordBatches(employees, terminals); err == nil {
		for _, recs := range byAddr {
			for _, rec := range recs {
				masterSet[rec] = struct{}{}
			}
		}
	}
	ruleSet := make(map[string]struct{})
	for _, recs := range timeaccess.BuildAccessRuleBatches(rules, terminals) {
		for _, rec := range recs {
			ruleSet[rec] = struct{}{}
		}
	}
	return masterSet, ruleSet
}

func comparePCAPSync(
	ctx context.Context,
	pcapPath string,
	port uint16,
	employees []timeaccess.Employee,
	rules []timeaccess.AccessRule,
	terminals []timeaccess.Terminal,
) (pcapParityReport, error) {
	vrep, frames, err := pcapverify.VerifyAndDecodeFile(pcapPath, port)
	if err != nil {
		return pcapParityReport{}, fmt.Errorf("verify pcap %q: %w", pcapPath, err)
	}
	masterSet, ruleSet := buildExpectedWireSets(employees, rules, terminals)

	rep := pcapParityReport{Verify: vrep}
	for _, f := range frames {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		if f.BlockType != termproto.BlockDataEleven || f.Error != "" {
			continue
		}
		rec := strings.TrimRight(f.Payload, "\r\n\x00")
		if strings.TrimSpace(rec) == "" {
			continue
		}
		rep.DataElevenTotal++
		switch {
		case hasKey(masterSet, rec):
			rep.MatchedMaster++
		case hasKey(ruleSet, rec):
			rep.MatchedRule++
		case isControlDataElevenRecord(rec):
			rep.ControlCommands++
		default:
			rep.UnmatchedRecords = append(rep.UnmatchedRecords, fmt.Sprintf("frame=%d seq=%d %s", f.FrameIndex, f.Seq, rec))
		}
	}
	return rep, nil
}

func hasKey(m map[string]struct{}, k string) bool {
	_, ok := m[k]
	return ok
}

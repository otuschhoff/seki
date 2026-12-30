package seki

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/otuschhoff/seki/internal/fsutil"
	"github.com/otuschhoff/seki/termproto"
)

const (
	pendingCategoryAccess      = "access"
	pendingCategoryBalanceOnly = "balance-only"
	pendingCategoryParameter   = "parameter"
	pendingCategoryClock       = "clock"
	pendingCategoryDST         = "dst"
	pendingCategoryReset       = "reset"
	pendingCategoryOther       = "other"

	y0Len9290     = 68
	y0Len9340     = 55
	y0Len9340HR1  = 174
	y0LenWideTerm = 175

	y0AccessPrefix9290 = 26
	y0BalanceEnd9290   = 57
	y0AccessPrefix9340 = 23
	y0BalanceEnd9340   = 54
	y0TailBalanceStart = 125
	y0WideTailFlagPos  = 174

	maxDiffDetailSamples = 6
	minTermRecordLen     = 5
	minYBodyLen          = 3
	minYBadgeLen         = 7
)

// PendingDiff summarizes how an incoming terminal change compares against the
// daemon's last-known per-terminal baseline.
type PendingDiff struct {
	Category            string `json:"category,omitempty"`
	Added               int    `json:"added,omitempty"`
	Modified            int    `json:"modified,omitempty"`
	Revoked             int    `json:"revoked,omitempty"`
	BalanceOnly         int    `json:"balance_only,omitempty"`
	Unchanged           int    `json:"unchanged,omitempty"`
	DroppedUnconfigured int    `json:"dropped_unconfigured,omitempty"`
	InitialBaseline     bool   `json:"initial_baseline,omitempty"`
	DeltaOnly           bool   `json:"delta_only,omitempty"`
	Details             string `json:"details,omitempty"`
}

// TerminalBaseline records the last-applied (or operator-baselined) logical
// TermProto state for one 2-byte terminal address.
type TerminalBaseline struct {
	UpdatedAt  time.Time         `json:"updated_at"`
	Master     map[string]string `json:"master,omitempty"`     // badge7 -> exact Y0/Y1 wire line
	Parameters []string          `json:"parameters,omitempty"` // non-commit parameter lines in wire order
	DSTYear    int               `json:"dst_year,omitempty"`   // last applied DST schedule year
}

type baselineDiskFile struct {
	Version   int                          `json:"version"`
	Terminals map[string]*TerminalBaseline `json:"terminals"`
}

type baselineStore struct {
	mu        sync.Mutex
	path      string
	logger    *slog.Logger
	terminals map[string]*TerminalBaseline
}

func newBaselineStore(path string, logger *slog.Logger) (*baselineStore, error) {
	if logger == nil {
		logger = slog.Default()
	}
	bs := &baselineStore{
		path:      strings.TrimSpace(path),
		logger:    logger.With("component", "terminal-baseline"),
		terminals: make(map[string]*TerminalBaseline),
	}
	if bs.path == "" {
		return bs, nil
	}
	raw, err := os.ReadFile(bs.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return bs, nil
		}
		return nil, fmt.Errorf("read terminal baseline %q: %w", bs.path, err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return bs, nil
	}
	var disk baselineDiskFile
	if err := json.Unmarshal(raw, &disk); err != nil {
		// Corrupted baseline should never prevent daemon startup; start clean and warn.
		bs.logger.Warn("ignoring corrupt terminal baseline file; starting fresh", "path", bs.path, "err", err)
		return bs, nil
	}
	for addr, tb := range disk.Terminals {
		if tb == nil {
			continue
		}
		if tb.Master == nil {
			tb.Master = make(map[string]string)
		}
		bs.terminals[addr] = tb
	}
	return bs, nil
}

func (b *baselineStore) saveLocked() error {
	if b.path == "" {
		return nil
	}
	payload, err := json.MarshalIndent(baselineDiskFile{
		Version:   1,
		Terminals: b.terminals,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal terminal baseline: %w", err)
	}
	payload = append(payload, '\n')
	if err := fsutil.AtomicWriteFile(b.path, payload, fsutil.FilePerm); err != nil {
		return fmt.Errorf("persist terminal baseline %q: %w", b.path, err)
	}
	return nil
}

func (b *baselineStore) ensureLocked(addr string) *TerminalBaseline {
	tb, ok := b.terminals[addr]
	if !ok || tb == nil {
		tb = &TerminalBaseline{Master: make(map[string]string)}
		b.terminals[addr] = tb
	}
	if tb.Master == nil {
		tb.Master = make(map[string]string)
	}
	return tb
}

// InvalidateAddress clears cached baseline state for addr (e.g. after a
// BlockReset so the next sync delivers a full master & parameter reload).
func (b *baselineStore) InvalidateAddress(addr string) {
	if b == nil || strings.TrimSpace(addr) == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.terminals[addr]; !ok {
		return
	}
	delete(b.terminals, addr)
	if err := b.saveLocked(); err != nil {
		b.logger.Warn("failed persisting baseline invalidation", "addr", addr, "err", err)
	}
}

// RecordMasterBatches merges transmitted or accepted Y0/Y1 master records into
// each target address's baseline and persists atomically.
func (b *baselineStore) RecordMasterBatches(byAddr map[string][]string) {
	if b == nil || len(byAddr) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now().UTC()
	changed := false
	for addr, recs := range byAddr {
		for _, rec := range recs {
			badge, _, ok := parseMasterRecordKey(rec)
			if !ok {
				continue
			}
			tb := b.ensureLocked(addr)
			if tb.Master[badge] != rec {
				tb.Master[badge] = rec
				tb.UpdatedAt = now
				changed = true
			}
		}
	}
	if changed {
		if err := b.saveLocked(); err != nil {
			b.logger.Warn("failed persisting master baseline", "err", err)
		}
	}
}

// RecordParameterBatches stores the transmitted or accepted parameter records
// (excluding trailing >9 commit lines) for each target address.
func (b *baselineStore) RecordParameterBatches(byAddr map[string][]string) {
	if b == nil || len(byAddr) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now().UTC()
	changed := false
	for addr, recs := range byAddr {
		params := extractParameterLines(recs)
		if len(params) == 0 {
			continue
		}
		tb := b.ensureLocked(addr)
		if !slices.Equal(tb.Parameters, params) {
			tb.Parameters = params
			tb.UpdatedAt = now
			changed = true
		}
	}
	if changed {
		if err := b.saveLocked(); err != nil {
			b.logger.Warn("failed persisting parameter baseline", "err", err)
		}
	}
}

// RecordDSTYear records that DST rules for year were applied/accepted on addrs.
func (b *baselineStore) RecordDSTYear(addrs []string, year int) {
	if b == nil || len(addrs) == 0 || year <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now().UTC()
	changed := false
	for _, addr := range addrs {
		tb := b.ensureLocked(addr)
		if tb.DSTYear != year {
			tb.DSTYear = year
			tb.UpdatedAt = now
			changed = true
		}
	}
	if changed {
		if err := b.saveLocked(); err != nil {
			b.logger.Warn("failed persisting DST baseline", "err", err)
		}
	}
}

// RecordMixedBatches records both master (Y0/Y1) and parameter (>3*) records
// from arbitrary per-address batches (e.g. active-mode SendBatchesDirect).
func (b *baselineStore) RecordMixedBatches(byAddr map[string][]string) {
	if b == nil || len(byAddr) == 0 {
		return
	}
	b.RecordMasterBatches(byAddr)
	paramOnly := make(map[string][]string)
	for addr, recs := range byAddr {
		if p := extractParameterLines(recs); len(p) > 0 {
			paramOnly[addr] = p
		}
	}
	if len(paramOnly) > 0 {
		b.RecordParameterBatches(paramOnly)
	}
}

// AssessMasterRecords compares incoming per-address master records against the
// persistent baseline, filters out unconfigured/disabled addresses, and returns
// ONLY the changed per-badge delta batches (+ trailing Y9 commit per changed
// address) along with a structured PendingDiff.
func (b *baselineStore) AssessMasterRecords(
	byAddr map[string][]string,
	configured map[string]addrTerminalMeta,
	allConfiguredAddrs []string,
) (map[string][]string, PendingDiff) {
	b.mu.Lock()
	defer b.mu.Unlock()

	diff := PendingDiff{DeltaOnly: true}
	delta := make(map[string][]string)
	var samples []string

	addrs := slices.Sorted(maps.Keys(byAddr))
	for _, addr := range addrs {
		recs := byAddr[addr]
		if _, ok := configured[addr]; !ok {
			diff.DroppedUnconfigured += len(recs)
			continue
		}
		tb := b.terminals[addr]
		hasBaseline := tb != nil && len(tb.Master) > 0
		if !hasBaseline {
			diff.InitialBaseline = true
		}
		changed := assessAddressMaster(addr, recs, tb, &diff, &samples)
		if len(changed) > 0 {
			changed = append(changed, addr+termproto.MasterCommitCmd)
			delta[addr] = changed
		}
	}

	if len(delta) > 0 {
		appendSubTerminalY9(delta, allConfiguredAddrs)
	}

	accessChanges := diff.Added + diff.Modified + diff.Revoked
	switch {
	case accessChanges > 0:
		diff.Category = pendingCategoryAccess
	case diff.BalanceOnly > 0:
		diff.Category = pendingCategoryBalanceOnly
	default:
		diff.Category = pendingCategoryAccess
	}
	diff.Details = formatMasterDiffDetails(diff, samples)
	return delta, diff
}

func assessAddressMaster(
	addr string,
	recs []string,
	tb *TerminalBaseline,
	diff *PendingDiff,
	samples *[]string,
) []string {
	out := make([]string, 0, len(recs))
	// Deduplicate repeated records for the same badge within one file (last wins).
	seenInWave := make(map[string]int, len(recs))
	for _, rec := range recs {
		if isCommitRecord(rec) {
			continue
		}
		badge, op, ok := parseMasterRecordKey(rec)
		if !ok {
			// Unknown non-commit record in master file: keep conservatively.
			out = append(out, rec)
			diff.Modified++
			continue
		}
		var prev string
		var existed bool
		if tb != nil {
			prev, existed = tb.Master[badge]
		}
		if existed && prev == rec {
			diff.Unchanged++
			continue
		}
		classifyMasterDelta(addr, badge, op, prev, existed, rec, diff, samples)
		if idx, dup := seenInWave[badge]; dup {
			out[idx] = rec
		} else {
			seenInWave[badge] = len(out)
			out = append(out, rec)
		}
	}
	return out
}

func classifyMasterDelta(
	addr, badge, op, prev string,
	existed bool,
	rec string,
	diff *PendingDiff,
	samples *[]string,
) {
	_, prevOp, _ := parseMasterRecordKey(prev)
	switch {
	case op == "Y1":
		diff.Revoked++
		appendSample(samples, fmt.Sprintf("-%s(%s)", badge, addr))
	case !existed || prevOp == "Y1":
		diff.Added++
		appendSample(samples, fmt.Sprintf("+%s(%s)", badge, addr))
	case op == "Y0" && prevOp == "Y0" && y0AccessProjection(prev) == y0AccessProjection(rec):
		diff.BalanceOnly++
	default:
		diff.Modified++
		appendSample(samples, fmt.Sprintf("~%s(%s)", badge, addr))
	}
}

// AssessParameterRecords compares incoming per-address parameter downloads
// (ZUTRITT.*: >3p, >3lk, >3L, >9) against the persistent baseline, drops
// unconfigured/disabled addresses, and returns the changed addresses' full
// parameter sets (preserving exact multi-line >3p slot ordering) plus a
// slot-level PendingDiff. Unchanged addresses are omitted completely.
func (b *baselineStore) AssessParameterRecords(
	byAddr map[string][]string,
	configured map[string]addrTerminalMeta,
) (map[string][]string, PendingDiff) {
	b.mu.Lock()
	defer b.mu.Unlock()

	diff := PendingDiff{Category: pendingCategoryParameter, DeltaOnly: false}
	changedByAddr := make(map[string][]string)
	var samples []string

	addrs := slices.Sorted(maps.Keys(byAddr))
	for _, addr := range addrs {
		recs := byAddr[addr]
		if _, ok := configured[addr]; !ok {
			diff.DroppedUnconfigured += len(recs)
			continue
		}
		incomingParams := extractParameterLines(recs)
		if len(incomingParams) == 0 {
			diff.Unchanged += len(recs)
			continue
		}
		tb := b.terminals[addr]
		var prevParams []string
		if tb != nil {
			prevParams = tb.Parameters
		}
		if len(prevParams) == 0 {
			diff.InitialBaseline = true
		}
		if slices.Equal(prevParams, incomingParams) {
			diff.Unchanged += len(incomingParams)
			continue
		}
		diffParameterSlots(prevParams, incomingParams, &diff, &samples)
		// Preserve full ordered parameter lines + trailing >9 commit for changed terminal.
		full := make([]string, 0, len(incomingParams)+1)
		full = append(full, incomingParams...)
		full = append(full, addr+termproto.ParameterCommitCmd)
		changedByAddr[addr] = full
	}

	diff.Details = formatParamDiffDetails(diff, samples)
	return changedByAddr, diff
}

func diffParameterSlots(prev, next []string, diff *PendingDiff, samples *[]string) {
	prevSlots := groupParameterSlots(prev)
	nextSlots := groupParameterSlots(next)

	nextKeys := slices.Sorted(maps.Keys(nextSlots))
	for _, key := range nextKeys {
		nLines := nextSlots[key]
		pLines, existed := prevSlots[key]
		switch {
		case !existed:
			diff.Added += len(nLines)
			appendSample(samples, "+"+key)
		case slices.Equal(pLines, nLines):
			diff.Unchanged += len(nLines)
		default:
			diff.Modified += len(nLines)
			appendSample(samples, "~"+key)
		}
	}
	prevKeys := slices.Sorted(maps.Keys(prevSlots))
	for _, key := range prevKeys {
		if _, exists := nextSlots[key]; !exists {
			diff.Revoked += len(prevSlots[key])
			appendSample(samples, "-"+key)
		}
	}
}

func groupParameterSlots(lines []string) map[string][]string {
	slots := make(map[string][]string, len(lines))
	for _, line := range lines {
		key := parameterSlotKey(line)
		slots[key] = append(slots[key], line)
	}
	return slots
}

// parameterSlotKey extracts the logical parameter slot key from a wire line:
//   - "<addr> >3p<group:2>..." -> ">3p<group:2>"
//   - "<addr> >3lk<slot:1>..." -> ">3lk<slot:1>"
//   - "<addr> >3L<idx:2>..."   -> ">3L<idx:2>"
//   - fallback                 -> body after "<addr> "
func parameterSlotKey(line string) string {
	if len(line) < minTermRecordLen {
		return line
	}
	body := strings.TrimSpace(line[3:])
	switch {
	case strings.HasPrefix(body, ">3p") && len(body) >= 5:
		return body[:5]
	case strings.HasPrefix(body, ">3lk") && len(body) >= 5:
		return body[:5]
	case strings.HasPrefix(body, ">3L") && len(body) >= 5:
		return body[:5]
	default:
		return body
	}
}

// AssessDST returns only the configured addresses whose recorded DSTYear differs
// from year, along with a PendingDiff.
func (b *baselineStore) AssessDST(targetAddrs []string, year int) ([]string, PendingDiff) {
	b.mu.Lock()
	defer b.mu.Unlock()

	diff := PendingDiff{Category: pendingCategoryDST, DeltaOnly: true}
	need := make([]string, 0, len(targetAddrs))
	for _, addr := range targetAddrs {
		tb := b.terminals[addr]
		if tb != nil && tb.DSTYear == year {
			diff.Unchanged++
			continue
		}
		if tb == nil || tb.DSTYear == 0 {
			diff.InitialBaseline = true
			diff.Added++
		} else {
			diff.Modified++
		}
		need = append(need, addr)
	}
	sort.Strings(need)
	if len(need) > 0 {
		diff.Details = fmt.Sprintf("DST %d needed on %d terminal(s)", year, len(need))
	}
	return need, diff
}

// parseMasterRecordKey parses a TermProto Y0/Y1 line into (badge, opcode, ok).
// Supports both production compact format ("@@ Y00000113...") and spaced test
// fixtures ("@@ Y0 0000001234").
func parseMasterRecordKey(rec string) (string, string, bool) {
	if len(rec) < minTermRecordLen {
		return "", "", false
	}
	body := strings.TrimSpace(rec[3:])
	if len(body) < minYBodyLen {
		return "", "", false
	}
	op := body[:2]
	if op != "Y0" && op != "Y1" {
		return "", "", false
	}
	rest := body[2:]
	if strings.HasPrefix(rest, " ") {
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return "", "", false
		}
		return fields[0], op, true
	}
	if len(rest) < minYBadgeLen {
		return rest, op, true
	}
	return rest[:minYBadgeLen], op, true
}

// y0AccessProjection strips ONLY the on-screen flextime/vacation display balance
// columns from known TermProto Y0 layouts while keeping badge ID, access group,
// tariff, flags, and employee name intact. Unrecognized Y0 lengths are returned
// verbatim so any byte difference is conservatively treated as an access change.
func y0AccessProjection(rec string) string {
	switch len(rec) {
	case y0Len9290:
		// 9290 (68 chars): [0:26]=header+badge+group+mask, [26:57]=4 display balances, [57:68]=trailing flags
		return rec[:y0AccessPrefix9290] + rec[y0BalanceEnd9290:]
	case y0Len9340HR1:
		// 9340BN HR1 (174 chars): [0:23]=header+badge+tariff+mask, [23:54]=4 balances, [54:125]=71 zeros, [125:174]=6 balances
		return rec[:y0AccessPrefix9340] + rec[y0BalanceEnd9340:y0TailBalanceStart]
	case y0Len9340:
		// 9340 (55 chars): [0:23]=header+badge+mask, [23:55]=4 balances
		return rec[:y0AccessPrefix9340]
	case y0LenWideTerm:
		// WIDE-TERM (175 chars): [0:23]=header+badge+mask, [23:54]=4 balances, [54:125]=flags+name, [125:174]=6 balances, [174:175]=tail
		return rec[:y0AccessPrefix9340] + rec[y0BalanceEnd9340:y0TailBalanceStart] + rec[y0WideTailFlagPos:]
	default:
		return rec
	}
}

func isCommitRecord(rec string) bool {
	if len(rec) < minTermRecordLen {
		return false
	}
	body := strings.TrimSpace(rec[3:])
	return body == ">9" || body == "Y9"
}

func isCommitOnlyBatches(byAddr map[string][]string) bool {
	foundAny := false
	for _, recs := range byAddr {
		for _, rec := range recs {
			foundAny = true
			if !isCommitRecord(rec) {
				return false
			}
		}
	}
	return foundAny
}

func extractParameterLines(recs []string) []string {
	out := make([]string, 0, len(recs))
	for _, rec := range recs {
		if isCommitRecord(rec) {
			continue
		}
		if len(rec) >= minTermRecordLen && strings.HasPrefix(strings.TrimSpace(rec[3:]), ">3") {
			out = append(out, rec)
		}
	}
	return out
}

func appendSubTerminalY9(byAddr map[string][]string, allAddrs []string) {
	for _, subAddr := range allAddrs {
		if _, exists := byAddr[subAddr]; exists {
			continue
		}
		gid, did, ok := termproto.ParseAddress(subAddr)
		if !ok || did == 0 {
			continue
		}
		masterAddr, err := termproto.FormatAddress(gid, 0)
		if err != nil {
			continue
		}
		if len(byAddr[masterAddr]) > 0 {
			byAddr[subAddr] = []string{subAddr + termproto.MasterCommitCmd}
		}
	}
}

func appendSample(samples *[]string, s string) {
	if len(*samples) < maxDiffDetailSamples {
		*samples = append(*samples, s)
	}
}

func formatMasterDiffDetails(diff PendingDiff, samples []string) string {
	parts := make([]string, 0, 5)
	if diff.Added > 0 {
		parts = append(parts, fmt.Sprintf("+%d added", diff.Added))
	}
	if diff.Modified > 0 {
		parts = append(parts, fmt.Sprintf("~%d access-modified", diff.Modified))
	}
	if diff.Revoked > 0 {
		parts = append(parts, fmt.Sprintf("-%d revoked", diff.Revoked))
	}
	if diff.BalanceOnly > 0 {
		parts = append(parts, fmt.Sprintf("~%d balance-only", diff.BalanceOnly))
	}
	if diff.Unchanged > 0 {
		parts = append(parts, fmt.Sprintf("%d unchanged skipped", diff.Unchanged))
	}
	if diff.DroppedUnconfigured > 0 {
		parts = append(parts, fmt.Sprintf("%d unconfigured dropped", diff.DroppedUnconfigured))
	}
	if len(parts) == 0 {
		return "no changes"
	}
	out := strings.Join(parts, ", ")
	if len(samples) > 0 {
		out += " [" + strings.Join(samples, " ") + "]"
	}
	return out
}

func formatParamDiffDetails(diff PendingDiff, samples []string) string {
	parts := make([]string, 0, 5)
	if diff.Added > 0 {
		parts = append(parts, fmt.Sprintf("+%d added", diff.Added))
	}
	if diff.Modified > 0 {
		parts = append(parts, fmt.Sprintf("~%d modified", diff.Modified))
	}
	if diff.Revoked > 0 {
		parts = append(parts, fmt.Sprintf("-%d removed", diff.Revoked))
	}
	if diff.Unchanged > 0 {
		parts = append(parts, fmt.Sprintf("%d unchanged", diff.Unchanged))
	}
	if diff.DroppedUnconfigured > 0 {
		parts = append(parts, fmt.Sprintf("%d unconfigured dropped", diff.DroppedUnconfigured))
	}
	if len(parts) == 0 {
		return "no changes"
	}
	out := strings.Join(parts, ", ")
	if len(samples) > 0 {
		out += " [" + strings.Join(samples, " ") + "]"
	}
	return out
}

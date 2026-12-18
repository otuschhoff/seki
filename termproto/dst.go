package TermProto

import (
	"fmt"
	"time"
)

const (
	dstScanHorizonHours = 400 * 24
	dstScanStepHours    = 6

	// dstNoTransitionExtended and dstNoTransitionLegacy are the standard sentinels
	// ("----------+0000" / "----00") when a timezone has no upcoming DST transition.
	dstNoTransitionExtended = " >3E01----------+0000"
	dstNoTransitionLegacy   = " >3E01----00"
)

// DSTTransition describes the next Daylight Saving Time clock shift in a timezone.
type DSTTransition struct {
	// PreTransitionWall is the local wall-clock instant at which the shift occurs,
	// expressed in the pre-transition UTC offset (e.g. 2027-03-28 02:00 for CET->CEST,
	// or 2027-10-31 03:00 for CEST->CET).
	PreTransitionWall time.Time
	// DeltaSeconds is (postOffset - preOffset), e.g. +3600 in spring and -3600 in autumn.
	DeltaSeconds int
}

// NextDSTTransition scans forward up to 400 days from now in loc and returns the
// next UTC-offset transition. Returns ok=false if loc does not observe DST.
func NextDSTTransition(now time.Time, loc *time.Location) (DSTTransition, bool) {
	if loc == nil {
		loc = time.Local
	}
	cur := now.In(loc).Truncate(time.Minute)
	_, baseOff := cur.Zone()

	// Coarse scan in 6-hour increments to locate the bracket containing the transition.
	var bracketStart, bracketEnd time.Time
	found := false
	prev := cur
	for h := dstScanStepHours; h <= dstScanHorizonHours; h += dstScanStepHours {
		cand := cur.Add(time.Duration(h) * time.Hour).In(loc)
		if _, off := cand.Zone(); off != baseOff {
			bracketStart = prev
			bracketEnd = cand
			found = true
			break
		}
		prev = cand
	}
	if !found {
		return DSTTransition{}, false
	}

	// Binary search to exact minute granularity.
	lo := bracketStart
	hi := bracketEnd
	for hi.Sub(lo) > time.Minute {
		mid := lo.Add(hi.Sub(lo) / 2).Truncate(time.Minute).In(loc)
		if !mid.After(lo) {
			break
		}
		if _, off := mid.Zone(); off == baseOff {
			lo = mid
		} else {
			hi = mid
		}
	}

	_, afterOff := hi.In(loc).Zone()
	preZone := time.FixedZone("pre-dst", baseOff)
	return DSTTransition{
		PreTransitionWall: hi.In(preZone),
		DeltaSeconds:      afterOff - baseOff,
	}, true
}

// FormatDSTRecord builds the TermProto E01 Daylight Saving Time parameter record
// for TermProtoAddr in standard 14-char or extended 23-char TermProto DST format:
//   - Legacy 14-char format (DSTExtendedEnabled=N, e.g. [660] AccessCtrl-9290):
//     "<addr> >3E01MMDD00" (e.g. "@@ >3E01032800")
//   - Extended 23-char format (DSTExtendedEnabled=Y, e.g. [666] AccessCtrl-AC3, [751] TimeTerm-HR1):
//     "<addr> >3E01MMDD00HHMM±HHMM" (e.g. "A@ >3E010328000200+0100")
//
// If loc has no upcoming DST transition, the disabled sentinel ("----------+0000" / "----00") is emitted.
func FormatDSTRecord(TermProtoAddr string, now time.Time, loc *time.Location, extended bool) string {
	tr, ok := NextDSTTransition(now, loc)
	if !ok {
		if extended {
			return TermProtoAddr + dstNoTransitionExtended
		}
		return TermProtoAddr + dstNoTransitionLegacy
	}
	mmdd := tr.PreTransitionWall.Format("0102")
	if !extended {
		return fmt.Sprintf("%s >3E01%s00", TermProtoAddr, mmdd)
	}
	hhmm := tr.PreTransitionWall.Format("1504")
	sign := '+'
	absMin := tr.DeltaSeconds / 60
	if absMin < 0 {
		sign = '-'
		absMin = -absMin
	}
	offHH := absMin / 60
	offMM := absMin % 60
	return fmt.Sprintf("%s >3E01%s00%s%c%02d%02d", TermProtoAddr, mmdd, hhmm, sign, offHH, offMM)
}

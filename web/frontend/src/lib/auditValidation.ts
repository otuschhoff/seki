import type { AccessGroupDoorRule, AccessGroupInfo, AuditTerminalEntry, BadgeDirectoryEntry, DoorInfo } from '../types';
import type { GroupResolver } from './companies';

export interface AccessRuleValidation {
  applicable: boolean;
  valid: boolean;
  label: string;
  tone: 'ok' | 'warn' | 'error' | 'muted';
}

interface ParsedWallClock {
  dateISO: string; // YYYY-MM-DD
  hhmm: string; // HH:MM
  monSunIdx: number; // 0=Mon .. 6=Sun
}

function pad2(n: number): string {
  return String(n).padStart(2, '0');
}

// Parse terminal wall-clock YYMMDDHHMM directly from TermProto DataEight raw payload
// ("<addr:2>0<code:2><src:1><YY:2><MM:2><DD:2><HH:2><mm:2>...") so rule checks use the
// controller's own local wall clock regardless of the browser's timezone.
function parseEventWallClock(entry: AuditTerminalEntry): ParsedWallClock | null {
  const raw = (entry.raw ?? '').trim();
  if (raw.length >= 16) {
    const stamp = raw.slice(6, 16);
    if (/^\d{10}$/.test(stamp)) {
      const year = 2000 + Number(stamp.slice(0, 2));
      const month = Number(stamp.slice(2, 4));
      const day = Number(stamp.slice(4, 6));
      const hh = stamp.slice(6, 8);
      const mm = stamp.slice(8, 10);
      const d = new Date(year, month - 1, day);
      if (d.getFullYear() === year && d.getMonth() === month - 1 && d.getDate() === day) {
        return {
          dateISO: `${year}-${pad2(month)}-${pad2(day)}`,
          hhmm: `${hh}:${mm}`,
          monSunIdx: (d.getDay() + 6) % 7
        };
      }
    }
  }
  const d = new Date(entry.ts_utc);
  if (!Number.isFinite(d.getTime())) return null;
  return {
    dateISO: `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`,
    hhmm: `${pad2(d.getHours())}:${pad2(d.getMinutes())}`,
    monSunIdx: (d.getDay() + 6) % 7
  };
}

function ruleMatchesDoor(rule: AccessGroupDoorRule, addr: string, door?: DoorInfo): boolean {
  if (rule.wildcard) {
    return door ? door.access_enabled !== false : true;
  }
  if (addr && rule.address && rule.address === addr) return true;
  if (door && rule.door_id && rule.door_id === door.door_id) return true;
  if (door && rule.terminal_idx === door.index) return true;
  return false;
}

function ruleMatchesClock(rule: AccessGroupDoorRule, clock: ParsedWallClock): boolean {
  const mask = (rule.day_mask ?? '').trim();
  if (mask.length === 7) {
    if (mask[clock.monSunIdx] !== '1') return false;
  } else if (mask === '' || rule.days === 'None') {
    return false;
  }

  const validFrom = (rule.valid_from ?? '').trim();
  if (validFrom && /^\d{4}-\d{2}-\d{2}$/.test(validFrom) && clock.dateISO < validFrom) {
    return false;
  }

  const from = (rule.from_hhmm ?? '00:00').trim() || '00:00';
  const to = (rule.to_hhmm ?? '23:59').trim() || '23:59';
  if (from <= to) {
    return clock.hhmm >= from && clock.hhmm <= to;
  }
  // Overnight window (e.g. 22:00 - 06:00).
  return clock.hhmm >= from || clock.hhmm <= to;
}

export function isHardwareAccessGranted(entry: AuditTerminalEntry): boolean | null {
  const code = (entry.code ?? '').trim();
  if (code === 'a0') return false;
  if (code !== 'A0') return null;
  const raw = entry.raw ?? '';
  if (raw.length > 16 && raw[16] !== '0') return false;
  return true;
}

export function evaluateTerminalAccessRule(
  entry: AuditTerminalEntry,
  ctx: {
    badgesLoaded: boolean;
    badge?: BadgeDirectoryEntry;
    door?: DoorInfo;
    groupResolver: GroupResolver;
    groupById: Map<number, AccessGroupInfo>;
    groupsLoaded: boolean;
  }
): AccessRuleValidation {
  const hwGranted = isHardwareAccessGranted(entry);
  if (hwGranted === null) {
    return { applicable: false, valid: true, label: '-', tone: 'muted' };
  }
  if (!ctx.badgesLoaded || !ctx.groupsLoaded) {
    return { applicable: false, valid: true, label: '…', tone: 'muted' };
  }

  const clock = parseEventWallClock(entry);
  if (!clock) {
    return { applicable: false, valid: true, label: 'Unknown time', tone: 'muted' };
  }

  let expectedGranted = false;
  let denyReason = 'no matching rule';

  if (!ctx.badge) {
    denyReason = 'unknown badge';
  } else if (!ctx.badge.active) {
    denyReason = 'inactive badge';
  } else {
    const resolved = ctx.groupResolver.resolve(ctx.badge);
    const group: AccessGroupInfo | undefined = resolved ? ctx.groupById.get(resolved.id) : undefined;
    if (!group) {
      denyReason = 'no access group';
    } else if (group.deleted || !group.active) {
      denyReason = 'group disabled';
    } else {
      const rules = (group.doors ?? []).filter((r) => !r.disabled);
      const doorRules = rules.filter((r) => ruleMatchesDoor(r, entry.address, ctx.door));
      if (doorRules.length === 0) {
        denyReason = 'door not in group';
      } else if (doorRules.some((r) => ruleMatchesClock(r, clock))) {
        expectedGranted = true;
      } else {
        denyReason = 'outside schedule';
      }
    }
  }

  if (hwGranted === expectedGranted) {
    return {
      applicable: true,
      valid: true,
      label: hwGranted ? 'Valid (allowed)' : `Valid (denied: ${denyReason})`,
      tone: 'ok'
    };
  }
  if (hwGranted && !expectedGranted) {
    return {
      applicable: true,
      valid: false,
      label: `Drift: HW allowed (${denyReason})`,
      tone: 'error'
    };
  }
  return {
    applicable: true,
    valid: false,
    label: 'Drift: HW denied (rules allow)',
    tone: 'warn'
  };
}

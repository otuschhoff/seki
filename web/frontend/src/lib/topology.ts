import type {
  AccessGroupDoorRule,
  AccessGroupInfo,
  BadgeDirectoryEntry,
  DoorInfo,
  TerminalInfo
} from '../types';
import { resolveBadgeGroup } from './companies';

export function doorMatchesGroup(door: DoorInfo, grp: AccessGroupInfo): boolean {
  return (
    Boolean(grp.all_doors) ||
    (grp.doors ?? []).some((r) => r.wildcard || r.door_id === door.door_id || r.address === door.address)
  );
}

export function doorMatchesRule(door: DoorInfo, rule: AccessGroupDoorRule): boolean {
  if (rule.disabled) return false;
  return Boolean(rule.wildcard || rule.door_id === door.door_id || rule.address === door.address);
}

export function formatDoorLabel(door: DoorInfo): string {
  const name = door.name?.trim();
  return name ? `${name} (${door.door_id})` : `${door.address} (${door.door_id})`;
}

export function formatBadgeHolderLabel(b: BadgeDirectoryEntry): string {
  const name = b.first_name ? `${b.display_name}, ${b.first_name}` : b.display_name;
  return `${name} (${b.badge_id})`;
}

export function formatSchedule(fromHHMM?: string, toHHMM?: string, days?: string, dayMask?: string): string {
  const from = (fromHHMM ?? '').trim();
  const to = (toHHMM ?? '').trim();
  const d = (days ?? '').trim();
  const mask = (dayMask ?? '').trim();

  const fullDay = from === '00:00' && (to === '23:59' || to === '24:00');
  const dLow = d.toLowerCase();
  const allDays =
    mask === '1111111' ||
    dLow === 'mon-sun' ||
    dLow === 'mo-so' ||
    dLow === 'mon–sun' ||
    dLow === 'mo–so' ||
    dLow === 'all' ||
    dLow === 'daily';

  if (fullDay && allDays) return '24/7';
  if (!from && !to) return d || mask || '-';
  return `${from}-${to} ${d || mask}`.trim();
}

export function formatRuleLabel(rule: AccessGroupDoorRule): string {
  const target = rule.wildcard ? '* All Doors' : `${rule.door_name || rule.door_id || rule.address || rule.terminal_idx}`;
  return `${target} · ${formatSchedule(rule.from_hhmm, rule.to_hhmm, rule.days, rule.day_mask)}`;
}

export function doorsForGroup(grp: AccessGroupInfo, allDoors: DoorInfo[]): DoorInfo[] {
  return allDoors.filter((d) => doorMatchesGroup(d, grp));
}

export function doorsForBadge(
  badge: BadgeDirectoryEntry,
  groups: AccessGroupInfo[],
  allDoors: DoorInfo[]
): DoorInfo[] {
  const resolved = resolveBadgeGroup(badge, groups);
  if (!resolved) return [];
  const grp = groups.find((g) => g.id === resolved.id);
  if (!grp) return [];
  return doorsForGroup(grp, allDoors);
}

export interface TracedUserCandidate {
  key: string;
  displayName: string;
  adUser: string;
  email: string;
  companyId: number;
  companyName: string;
  badges: BadgeDirectoryEntry[];
  activeBadges: number;
  searchText: string;
}

export interface TracedDoorAccess {
  door: DoorInfo;
  terminal: TerminalInfo | null;
  via: Array<{
    badgeId: string;
    badgeActive: boolean;
    groupId: number;
    groupName: string;
    ruleSummary: string;
    wildcard: boolean;
  }>;
}

export interface TracedTerminalSummary {
  terminal: TerminalInfo;
  doorIds: string[];
}

export interface UserAccessTrace {
  user: TracedUserCandidate;
  badges: Array<{
    badge: BadgeDirectoryEntry;
    group: AccessGroupInfo | null;
    resolvedGroupName: string | null;
  }>;
  groups: AccessGroupInfo[];
  doors: TracedDoorAccess[];
  terminals: TracedTerminalSummary[];
}

export function buildUserCandidates(badges: BadgeDirectoryEntry[]): TracedUserCandidate[] {
  const map = new Map<string, TracedUserCandidate>();
  for (const b of badges) {
    const identity =
      (b.ad_username || b.login_name || b.email || '').trim().toLowerCase() ||
      `${b.company_id}:${b.employee_no}:${b.display_name.trim().toLowerCase()}`;
    let rec = map.get(identity);
    if (!rec) {
      const fullName = b.first_name ? `${b.display_name}, ${b.first_name}` : b.display_name;
      rec = {
        key: identity,
        displayName: fullName || b.badge_id,
        adUser: b.ad_username || b.login_name || '',
        email: b.email || '',
        companyId: b.company_id,
        companyName: b.company_name || `Company #${b.company_id}`,
        badges: [],
        activeBadges: 0,
        searchText: ''
      };
      map.set(identity, rec);
    }
    rec.badges.push(b);
    if (b.active) rec.activeBadges += 1;
    if (!rec.adUser && (b.ad_username || b.login_name)) rec.adUser = b.ad_username || b.login_name || '';
    if (!rec.email && b.email) rec.email = b.email;
  }

  for (const rec of map.values()) {
    rec.searchText = [
      rec.displayName,
      rec.adUser,
      rec.email,
      rec.companyName,
      ...rec.badges.map((b) => `${b.badge_id} ${b.display_name} ${b.first_name ?? ''} ${b.access_group_name ?? ''}`)
    ]
      .join(' ')
      .toLowerCase();
  }

  return [...map.values()].sort(
    (a, b) => b.activeBadges - a.activeBadges || a.displayName.localeCompare(b.displayName)
  );
}

export function traceUserAccess(
  user: TracedUserCandidate,
  groups: AccessGroupInfo[],
  allDoors: DoorInfo[],
  allTerminals: TerminalInfo[]
): UserAccessTrace {
  const groupById = new Map(groups.map((g) => [g.id, g]));
  const terminalById = new Map(allTerminals.map((t) => [t.terminal_id, t]));
  const uniqueGroups = new Map<number, AccessGroupInfo>();
  const doorMap = new Map<string, TracedDoorAccess>();

  const tracedBadges = user.badges.map((badge) => {
    const resolved = resolveBadgeGroup(badge, groups);
    const grp = resolved ? (groupById.get(resolved.id) ?? null) : null;
    if (grp) {
      uniqueGroups.set(grp.id, grp);
      const matchingDoors = allDoors.filter((d) => doorMatchesGroup(d, grp));
      for (const door of matchingDoors) {
        let entry = doorMap.get(door.door_id);
        if (!entry) {
          entry = {
            door,
            terminal: door.controller_id ? (terminalById.get(door.controller_id) ?? null) : null,
            via: []
          };
          doorMap.set(door.door_id, entry);
        }
        const matchedRules = (grp.doors ?? []).filter((r) => doorMatchesRule(door, r));
        const pushVia = (ruleSummary: string, wildcard: boolean) => {
          const existing = entry.via.find(
            (v) => v.groupId === grp.id && v.ruleSummary === ruleSummary && v.wildcard === wildcard
          );
          if (existing) {
            if (badge.active) existing.badgeActive = true;
            return;
          }
          entry.via.push({
            badgeId: badge.badge_id,
            badgeActive: badge.active,
            groupId: grp.id,
            groupName: grp.name,
            ruleSummary,
            wildcard
          });
        };

        if (matchedRules.length > 0) {
          for (const rule of matchedRules) {
            pushVia(formatSchedule(rule.from_hhmm, rule.to_hhmm, rule.days, rule.day_mask), Boolean(rule.wildcard));
          }
        } else {
          const rawSched = (grp.schedule ?? '').trim();
          const m = /^(\d{2}:\d{2})-(\d{2}:\d{2})\s+(.+)$/.exec(rawSched);
          const sched = m ? formatSchedule(m[1], m[2], m[3], '') : rawSched || '24/7';
          pushVia(sched, Boolean(grp.all_doors));
        }
      }
    }
    return {
      badge,
      group: grp,
      resolvedGroupName: resolved?.name ?? null
    };
  });

  const doors = [...doorMap.values()].sort((a, b) =>
    (a.door.name || a.door.door_id).localeCompare(b.door.name || b.door.door_id)
  );

  const termMap = new Map<string, TracedTerminalSummary>();
  for (const td of doors) {
    if (!td.terminal) continue;
    let tEntry = termMap.get(td.terminal.terminal_id);
    if (!tEntry) {
      tEntry = { terminal: td.terminal, doorIds: [] };
      termMap.set(td.terminal.terminal_id, tEntry);
    }
    tEntry.doorIds.push(td.door.door_id);
  }

  return {
    user,
    badges: tracedBadges,
    groups: [...uniqueGroups.values()].sort((a, b) => a.id - b.id),
    doors,
    terminals: [...termMap.values()].sort((a, b) => a.terminal.terminal_id.localeCompare(b.terminal.terminal_id))
  };
}

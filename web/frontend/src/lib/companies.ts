import type { AccessGroupInfo, BadgeDirectoryEntry, CompanySummary } from '../types';

export function resolveBadgeGroup(
  badge: BadgeDirectoryEntry,
  groups: AccessGroupInfo[]
): { id: number; name: string } | null {
  if (badge.access_group_id && badge.access_group_id > 0) {
    const match = groups.find((g) => g.id === badge.access_group_id);
    return {
      id: badge.access_group_id,
      name: match?.name || badge.access_group_name || badge.access_group || `Group #${badge.access_group_id}`
    };
  }
  const raw = badge.access_group?.trim();
  if (raw) {
    const byCodeOrId = groups.find((g) => g.code === raw || String(g.id) === raw);
    if (byCodeOrId) {
      return { id: byCodeOrId.id, name: byCodeOrId.name || badge.access_group_name || raw };
    }
    const parsed = Number(raw);
    if (Number.isInteger(parsed) && parsed > 0) {
      return { id: parsed, name: badge.access_group_name || `Group #${parsed}` };
    }
  }
  const rawName = badge.access_group_name?.trim();
  if (rawName) {
    const byName = groups.find((g) => g.name.toLowerCase() === rawName.toLowerCase());
    if (byName) return { id: byName.id, name: byName.name };
  }
  return null;
}

export function summarizeCompanies(
  badges: BadgeDirectoryEntry[],
  groups: AccessGroupInfo[]
): CompanySummary[] {
  const byCompany = new Map<
    number,
    {
      id: number;
      name: string;
      badges_total: number;
      active_badges: number;
      ad_matched: number;
      groupCounts: Map<number, { id: number; name: string; members: number }>;
      members: BadgeDirectoryEntry[];
    }
  >();

  for (const b of badges) {
    const cid = b.company_id;
    let rec = byCompany.get(cid);
    if (!rec) {
      rec = {
        id: cid,
        name: b.company_name?.trim() || `Company #${cid}`,
        badges_total: 0,
        active_badges: 0,
        ad_matched: 0,
        groupCounts: new Map(),
        members: []
      };
      byCompany.set(cid, rec);
    } else if (b.company_name?.trim() && rec.name === `Company #${cid}`) {
      rec.name = b.company_name.trim();
    }

    rec.badges_total += 1;
    if (b.active) rec.active_badges += 1;
    if (b.ad_username || b.login_name) rec.ad_matched += 1;
    rec.members.push(b);

    const resolvedGrp = resolveBadgeGroup(b, groups);
    if (resolvedGrp) {
      const existing = rec.groupCounts.get(resolvedGrp.id);
      if (existing) {
        existing.members += 1;
      } else {
        rec.groupCounts.set(resolvedGrp.id, {
          id: resolvedGrp.id,
          name: resolvedGrp.name,
          members: 1
        });
      }
    }
  }

  return [...byCompany.values()]
    .map((c) => ({
      id: c.id,
      name: c.name,
      badges_total: c.badges_total,
      active_badges: c.active_badges,
      ad_matched: c.ad_matched,
      groups: [...c.groupCounts.values()].sort((a, b) => b.members - a.members || a.id - b.id),
      members: c.members
    }))
    .sort((a, b) => a.id - b.id);
}

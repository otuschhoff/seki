import type { AccessGroupInfo, BadgeDirectoryEntry, CompanySummary } from '../types';

export function summarizeCompanies(
  badges: BadgeDirectoryEntry[],
  groups: AccessGroupInfo[]
): CompanySummary[] {
  const groupNameById = new Map(groups.map((g) => [g.id, g.name]));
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

    const gid = b.access_group_id;
    if (gid && gid > 0) {
      const existing = rec.groupCounts.get(gid);
      if (existing) {
        existing.members += 1;
      } else {
        rec.groupCounts.set(gid, {
          id: gid,
          name: groupNameById.get(gid) || b.access_group_name || b.access_group || `Group #${gid}`,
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

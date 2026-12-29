import { describe, expect, it } from 'vitest';
import type { AccessGroupInfo, BadgeDirectoryEntry, DoorInfo, TerminalInfo } from '../types';
import { buildUserCandidates, doorsForBadge, formatSchedule, traceUserAccess } from './topology';

const sampleTerminals: TerminalInfo[] = [
  {
    name: 'SiteA-Ctrl',
    terminal_id: '0100',
    address: 'A@',
    ip: '192.0.2.10',
    port: 30464,
    gid: 1,
    did: 0,
    device_range_start: 0,
    device_range_end: 5,
    model: 'TimeTerm-9300',
    dst_extended: true,
    bps: 9600,
    mode: 120,
    type: 0,
    flags: 0,
    encoding: 'din66003',
    disabled: false,
    configured: true,
    online: true,
    last_recv_seq: 0,
    last_sent_seq: 0,
    packets_in: 0,
    packets_out: 0,
    retransmits: 0,
    bookings_total: 0
  }
];

const sampleDoors: DoorInfo[] = [
  { index: 1, door_id: '0102', address: 'AB', gid: 1, did: 2, name: 'Server Room', active: true, access_enabled: true, controller_id: '0100', source: 'sql' },
  { index: 2, door_id: '0103', address: 'AC', gid: 1, did: 3, name: 'Lab', active: true, access_enabled: true, controller_id: '0100', source: 'sql' }
];

const sampleGroups: AccessGroupInfo[] = [
  {
    id: 9,
    code: '9',
    name: 'IT Ops',
    state: 'active',
    active: true,
    deleted: false,
    users_total: 1,
    active_badges: 1,
    door_count: 1,
    rule_count: 1,
    doors: [{ door_id: '0102', terminal_idx: 1, from_hhmm: '06:00', to_hhmm: '22:00', day_mask: '1111100', days: 'Mon-Fri' }]
  }
];

const sampleBadges: BadgeDirectoryEntry[] = [
  {
    company_id: 1,
    company_name: 'Socionext Langen',
    employee_no: 7,
    badge_id: '00113',
    display_name: 'Example',
    first_name: 'Alice',
    ad_username: 'alice',
    email: 'alice@corp.example.com',
    access_group: '9',
    access_group_name: 'IT Ops',
    active: true
  },
  {
    company_id: 1,
    company_name: 'Socionext Langen',
    employee_no: 7,
    badge_id: '00999',
    display_name: 'Example',
    first_name: 'Alice',
    ad_username: 'alice',
    email: 'alice@corp.example.com',
    access_group: '9',
    access_group_name: 'IT Ops',
    active: false
  }
];

describe('topology trace helpers', () => {
  it('traces user -> multiple badges -> access groups/rules -> doors -> controlling terminals', () => {
    const candidates = buildUserCandidates(sampleBadges);
    expect(candidates).toHaveLength(1);
    expect(candidates[0].badges).toHaveLength(2);
    expect(candidates[0].activeBadges).toBe(1);

    expect(doorsForBadge(sampleBadges[0], sampleGroups, sampleDoors).map((d) => d.door_id)).toEqual(['0102']);

    const trace = traceUserAccess(candidates[0], sampleGroups, sampleDoors, sampleTerminals);
    expect(trace.groups.map((g) => g.name)).toEqual(['IT Ops']);
    expect(trace.doors).toHaveLength(1);
    expect(trace.doors[0].door.name).toBe('Server Room');
    // Both badges share group 9 and the same rule -> deduplicated to 1 via entry.
    expect(trace.doors[0].via).toHaveLength(1);
    expect(trace.doors[0].via[0].ruleSummary).toBe('06:00-22:00 Mon-Fri');
    expect(trace.terminals).toHaveLength(1);
    expect(trace.terminals[0].terminal.name).toBe('SiteA-Ctrl');
    expect(trace.terminals[0].doorIds).toEqual(['0102']);

    expect(formatSchedule('00:00', '23:59', 'Mon-Sun', '1111111')).toBe('24/7');
    expect(formatSchedule('00:00', '24:00', 'Mo-So', '')).toBe('24/7');
    expect(formatSchedule('06:00', '22:00', 'Mon-Fri', '1111100')).toBe('06:00-22:00 Mon-Fri');
  });
});

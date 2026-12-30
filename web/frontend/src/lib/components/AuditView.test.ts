import { mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { AccessGroupInfo, BadgeDirectoryEntry, DoorInfo, TerminalInfo } from '../../types';
import { api } from '../api';
import AuditView from './AuditView.svelte';

const terminals: TerminalInfo[] = [
  {
    name: 'SiteA-AC-0100',
    terminal_id: '0100',
    address: 'A@',
    ip: '192.0.2.10',
    port: 30464,
    gid: 1,
    did: 0,
    device_range_start: 0,
    device_range_end: 16,
    model: 'AC3',
    dst_extended: true,
    bps: 9600,
    mode: 123,
    type: 1,
    flags: 16,
    encoding: 'ISO-8859-1',
    disabled: false,
    configured: true,
    online: true,
    last_recv_seq: 10,
    last_sent_seq: 10,
    packets_in: 10,
    packets_out: 10,
    retransmits: 0,
    bookings_total: 2
  }
];

const doors: DoorInfo[] = [
  {
    index: 266,
    door_id: '0110',
    address: 'AJ',
    gid: 1,
    did: 10,
    name: 'Garage Gate',
    active: true,
    access_enabled: true,
    controller_id: '0100',
    controller_name: 'SiteA-AC-0100',
    source: 'sql+config'
  }
];

const groups: AccessGroupInfo[] = [
  {
    id: 55,
    code: '52',
    name: 'Employees',
    state: 'active',
    active: true,
    deleted: false,
    users_total: 1,
    active_badges: 1,
    door_count: 1,
    rule_count: 1,
    doors: [
      {
        door_id: '0110',
        address: 'AJ',
        terminal_idx: 266,
        from_hhmm: '06:00',
        to_hhmm: '20:30',
        day_mask: '1111111',
        days: 'Mon-Sun'
      }
    ]
  },
  {
    // Collision trap: another disabled group whose hardware code ('55') equals group 55's ZGLNR id.
    id: 60,
    code: '55',
    name: 'Legacy Disabled Group',
    state: 'deleted',
    active: false,
    deleted: true,
    users_total: 0,
    active_badges: 0,
    door_count: 0,
    rule_count: 0,
    doors: []
  }
];

const badges: BadgeDirectoryEntry[] = [
  {
    company_id: 1,
    employee_no: 13456,
    badge_id: '4',
    display_name: 'Smith',
    first_name: 'Alice',
    access_group: '55',
    access_group_name: 'Employees',
    active: true
  }
];

async function flushMicrotasks(): Promise<void> {
  for (let i = 0; i < 8; i++) {
    await Promise.resolve();
  }
}

describe('AuditView terminal stream enrichment', () => {
  afterEach(() => {
    document.body.innerHTML = '';
    vi.restoreAllMocks();
  });

  it('shows linked Door, Terminal name, Badge user name, and explained codes', async () => {
    vi.spyOn(api, 'auditStatus').mockResolvedValue({
      config_enabled: true,
      terminal_enabled: true,
      sql_enabled: true,
      dir: '/data/audit',
      max_bytes: 1024 * 1024,
      current_bytes: 1024,
      config_files: 0,
      terminal_files: 1,
      sql_files: 1,
      config_entries: 0,
      terminal_entries: 3,
      sql_entries: 1,
      retired_files: 0
    });
    vi.spyOn(api, 'auditFiles').mockResolvedValue([]);
    vi.spyOn(api, 'auditConfigEntries').mockResolvedValue([]);
    vi.spyOn(api, 'auditTerminalEntries').mockResolvedValue([
      {
        ts_utc: '2026-12-29T19:11:06Z',
        terminal_id: '0100',
        address: 'AJ',
        badge: '00004',
        event_type: 'access_booking',
        code: 'A0',
        seq: 3958,
        raw: 'AJ0A012612292011002001>?600004'
      },
      {
        ts_utc: '2026-12-29T19:11:07Z',
        terminal_id: '0100',
        address: 'AJ',
        badge: '00004',
        event_type: 'door_feedback',
        code: 'b0',
        seq: 3959,
        raw: 'AJ0b012612292011002001>?600004'
      },
      {
        ts_utc: '2026-12-29T19:12:00Z',
        terminal_id: '0100',
        address: 'AJ',
        badge: '00004',
        event_type: 'access_booking',
        code: 'A0',
        seq: 3960,
        raw: 'AJ0A012612292012902001>?600004'
      },
      {
        ts_utc: '2026-12-29T21:15:00Z',
        terminal_id: '0100',
        address: 'AJ',
        badge: '00004',
        event_type: 'access_booking',
        code: 'A0',
        seq: 3961,
        raw: 'AJ0A012612292215002001>?600004'
      }
    ]);

    const openedDoors: string[] = [];
    const openedTerminals: string[] = [];
    const openedBadges: string[] = [];

    const host = document.createElement('div');
    document.body.appendChild(host);
    const inst = mount(AuditView, {
      target: host,
      props: {
        isAdmin: false,
        terminals,
        doors,
        groups,
        badges,
        onOpenDoor: (id) => openedDoors.push(id),
        onOpenTerminal: (id) => openedTerminals.push(id),
        onOpenBadge: (id) => openedBadges.push(id),
        onNotify: () => {}
      }
    });
    await flushMicrotasks();

    // Terminal Stream is the default tab (no click needed).
    const text = host.textContent ?? '';
    expect(text).toContain('Garage Gate');
    expect(text).toContain('AJ');
    expect(text).toContain('SiteA-AC-0100');
    expect(text).toContain('0100');
    expect(text).toContain('00004 — Smith, Alice');
    expect(text).toContain('A0 — Access granted');
    expect(text).toContain('b0 — Door opened / feedback');
    expect(text).toContain('A0 — Access denied (err 9)');
    expect(text).toContain('Valid (allowed)');
    expect(text).toContain('Drift: HW denied (rules allow)');
    expect(text).toContain('Drift: HW allowed (outside schedule)');

    const doorBtn = Array.from(host.querySelectorAll('button')).find((b) => b.textContent?.includes('Garage Gate'));
    const doorSpans = doorBtn?.querySelectorAll('span') ?? [];
    expect(doorSpans[0]?.className ?? '').not.toContain('font-mono');
    expect(doorSpans[1]?.textContent).toBe('AJ');
    expect(doorSpans[1]?.className).toContain('font-mono');
    expect(doorSpans[1]?.className).toContain('text-slate-400');
    doorBtn?.click();

    const termBtn = Array.from(host.querySelectorAll('button')).find((b) => b.textContent?.includes('SiteA-AC-0100'));
    const termSpans = termBtn?.querySelectorAll('span') ?? [];
    expect(termSpans[0]?.getAttribute('data-testid')).toBe('terminal-swatch');
    expect(termSpans[1]?.textContent).toBe('SiteA-AC-0100');
    expect(termSpans[1]?.className ?? '').not.toContain('font-mono');
    expect(termSpans[2]?.textContent).toBe('0100');
    expect(termSpans[2]?.className).toContain('font-mono');
    expect(termSpans[2]?.className).toContain('text-slate-400');
    termBtn?.click();

    const badgeBtn = Array.from(host.querySelectorAll('button')).find((b) => b.textContent?.trim() === '00004 — Smith, Alice');
    badgeBtn?.click();

    expect(openedDoors).toEqual(['0110']);
    expect(openedTerminals).toEqual(['0100']);
    expect(openedBadges).toEqual(['4']);

    // Open Timestamp filter popover and verify From/Till date & time inputs filter rows.
    const filterTsBtn = host.querySelector('button[aria-label="Filter Timestamp"]') as HTMLButtonElement | null;
    expect(filterTsBtn).toBeTruthy();
    filterTsBtn?.click();
    await flushMicrotasks();

    const fromDate = host.querySelector('input[aria-label="From date"]') as HTMLInputElement | null;
    const fromTime = host.querySelector('input[aria-label="From time"]') as HTMLInputElement | null;
    const tillDate = host.querySelector('input[aria-label="Till date"]') as HTMLInputElement | null;
    const tillTime = host.querySelector('input[aria-label="Till time"]') as HTMLInputElement | null;
    expect(fromDate?.type).toBe('date');
    expect(fromTime?.type).toBe('time');
    expect(tillDate?.type).toBe('date');
    expect(tillTime?.type).toBe('time');

    const pad = (n: number) => String(n).padStart(2, '0');
    const mid = new Date('2026-12-29T19:11:07Z');
    const midDate = `${mid.getFullYear()}-${pad(mid.getMonth() + 1)}-${pad(mid.getDate())}`;
    const midTime = `${pad(mid.getHours())}:${pad(mid.getMinutes())}:${pad(mid.getSeconds())}`;
    for (const [el, val] of [
      [fromDate, midDate],
      [fromTime, midTime],
      [tillDate, midDate],
      [tillTime, midTime]
    ] as const) {
      if (el) {
        el.value = val;
        el.dispatchEvent(new Event('input', { bubbles: true }));
      }
    }
    await flushMicrotasks();

    expect(host.textContent).toContain('1 / 4');
    expect(host.textContent).toContain('b0 — Door opened / feedback');
    expect(host.textContent).not.toContain('A0 — Access granted');

    await unmount(inst);
  });
});

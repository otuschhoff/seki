import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { AccessGroupInfo, BadgeDirectoryEntry, DoorInfo, TerminalInfo } from '../../types';
import UserTraceView from './UserTraceView.svelte';

const terminals: TerminalInfo[] = [
  {
    name: 'SiteA-Main',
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

const doors: DoorInfo[] = [
  { index: 1, door_id: '0102', address: 'AB', gid: 1, did: 2, name: 'Server Room', active: true, access_enabled: true, controller_id: '0100', source: 'sql' }
];

const groups: AccessGroupInfo[] = [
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

const badges: BadgeDirectoryEntry[] = [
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
  }
];

describe('UserTraceView', () => {
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('searches users and renders badges, access groups/rules, reachable doors, and controlling terminals', () => {
    const onOpenTerminal = vi.fn();
    const onOpenDoor = vi.fn();
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(UserTraceView, {
      target,
      props: {
        badges,
        groups,
        doors,
        terminals,
        onOpenTerminal,
        onOpenDoor
      }
    });
    flushSync();

    expect(target.textContent).toContain('Badge 00113');
    expect(target.textContent).toContain('IT Ops');
    expect(target.textContent).toContain('06:00-22:00 Mon-Fri');
    expect(target.textContent).toContain('Server Room');
    expect(target.textContent).toContain('SiteA-Main');

    const doorBtn = Array.from(target.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Server Room') as HTMLButtonElement;
    doorBtn.click();
    expect(onOpenDoor).toHaveBeenCalledWith('0102');

    unmount(comp);
  });

  it('expands >20 group rules, prints 24/7, links via group, filters doors by terminals, and shows controller name after door name', () => {
    const onOpenGroup = vi.fn();
    const onOpenTerminal = vi.fn();
    const manyRules = Array.from({ length: 23 }, (_, idx) => ({
      rule_id: `r-${idx}`,
      door_id: idx === 0 ? '0102' : idx === 1 ? '0201' : `010${idx + 3}`,
      door_name: idx === 0 ? 'Server Room' : idx === 1 ? 'Warehouse' : `Door ${idx + 1}`,
      terminal_idx: idx + 1,
      from_hhmm: '00:00',
      to_hhmm: '23:59',
      day_mask: '1111111',
      days: 'Mon-Sun'
    }));

    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(UserTraceView, {
      target,
      props: {
        badges,
        groups: [{ ...groups[0], doors: manyRules }],
        doors: [
          ...doors,
          { index: 2, door_id: '0201', address: 'BA', gid: 2, did: 1, name: 'Warehouse', active: true, access_enabled: true, controller_id: '0200', source: 'sql' }
        ],
        terminals: [
          ...terminals,
          { ...terminals[0], terminal_id: '0200', address: 'B@', name: 'SiteB-Annex' }
        ],
        onOpenGroup,
        onOpenTerminal
      }
    });
    flushSync();

    expect(target.textContent).toContain('24/7');
    expect(target.textContent).toContain('Door 20');
    expect(target.textContent).not.toContain('Door 23');

    const expandBtn = target.querySelector('[data-testid="expand-group-rules-9"]') as HTMLButtonElement;
    expect(expandBtn.textContent).toContain('Show all 23 rules');
    expandBtn.click();
    flushSync();
    expect(target.textContent).toContain('Door 23');

    // Filter Reachable Doors by Terminal via multi-select Terminals picker.
    (target.querySelector('[data-testid="trace-doors-terminal-filter-btn"]') as HTMLButtonElement).click();
    flushSync();
    const siteALabel = Array.from(target.querySelectorAll('label')).find((l) => l.textContent?.includes('SiteA-Main'))!;
    const siteACB = siteALabel.querySelector('input[type="checkbox"]') as HTMLInputElement;
    siteACB.checked = true;
    siteACB.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    expect(target.textContent).toContain('3. Reachable Doors (1)');

    // Click "via IT Ops" group link in Reachable Doors card.
    const viaGroupLink = Array.from(target.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'IT Ops') as HTMLButtonElement;
    viaGroupLink.click();
    expect(onOpenGroup).toHaveBeenCalledWith('9');

    // Controller name is rendered grey & smaller next to door name and links to terminal.
    const ctrlLink = Array.from(target.querySelectorAll('button')).find(
      (b) => b.textContent?.trim() === 'SiteA-Main' && b.className.includes('text-slate-500')
    ) as HTMLButtonElement;
    expect(ctrlLink).toBeDefined();
    ctrlLink.click();
    expect(onOpenTerminal).toHaveBeenCalledWith('0100');

    unmount(comp);
  });
});

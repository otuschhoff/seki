import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { DoorInfo, TerminalInfo } from '../../types';
import DoorsView from './DoorsView.svelte';

const sampleTerminals: TerminalInfo[] = [
  {
    name: 'SiteA-MainCtrl',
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
  {
    index: 1,
    door_id: '0102',
    address: 'AB',
    gid: 1,
    did: 2,
    name: 'Server Room',
    active: true,
    access_enabled: true,
    controller_id: '0100',
    controller_ip: '192.0.2.10',
    source: 'sql'
  }
];

describe('DoorsView', () => {
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('links doors to their terminal by resolved name instead of showing Controller ID/IP columns', () => {
    const onSelect = vi.fn();
    const onOpenTerminal = vi.fn();
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(DoorsView, {
      target,
      props: {
        doors: sampleDoors,
        terminals: sampleTerminals,
        selectedId: '0102',
        isAdmin: false,
        onSelect,
        onOpenTerminal,
        onRefresh: vi.fn()
      }
    });
    flushSync();

    const headers = Array.from(target.querySelectorAll('thead th')).map((th) => th.textContent?.trim());
    expect(headers).toEqual(['Name', 'Terminal', 'State', 'Access', 'Access Groups', 'Door ID', 'Addr', 'Source']);
    expect(headers).not.toContain('Controller');
    expect(headers).not.toContain('Controller IP');

    const termLink = target.querySelector('tbody button') as HTMLButtonElement | null;
    expect(termLink?.textContent?.trim()).toBe('SiteA-MainCtrl');

    termLink!.click();
    expect(onOpenTerminal).toHaveBeenCalledWith('0100');
    expect(onSelect).not.toHaveBeenCalled();

    unmount(comp);
  });

  it('applies initialTerminalFilter to pre-filter the Doors table by terminal', () => {
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(DoorsView, {
      target,
      props: {
        doors: [
          ...sampleDoors,
          {
            index: 2,
            door_id: '0201',
            address: 'BA',
            gid: 2,
            did: 1,
            name: 'Warehouse',
            active: true,
            access_enabled: true,
            controller_id: '0200',
            controller_name: 'SiteB-Ctrl',
            source: 'sql'
          }
        ],
        terminals: sampleTerminals,
        selectedId: null,
        initialTerminalFilter: 'SiteA-MainCtrl',
        isAdmin: false,
        onSelect: vi.fn(),
        onRefresh: vi.fn()
      }
    });
    flushSync();

    const rows = target.querySelectorAll('tbody tr');
    expect(rows).toHaveLength(1);
    expect(rows[0].textContent).toContain('Server Room');
    expect(target.textContent).toContain('Clear filters (1)');

    unmount(comp);
  });

  it('filters doors by multiple selected Access Group names via searchable picker and header auto-filter', () => {
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(DoorsView, {
      target,
      props: {
        doors: [
          ...sampleDoors,
          {
            index: 2,
            door_id: '0201',
            address: 'BA',
            gid: 2,
            did: 1,
            name: 'Warehouse',
            active: true,
            access_enabled: true,
            controller_id: '0200',
            source: 'sql'
          },
          {
            index: 3,
            door_id: '0301',
            address: 'CA',
            gid: 3,
            did: 1,
            name: 'Lab',
            active: true,
            access_enabled: true,
            controller_id: '0300',
            source: 'sql'
          }
        ],
        terminals: sampleTerminals,
        groups: [
          {
            id: 9,
            name: 'IT Room Only',
            state: 'active',
            active: true,
            deleted: false,
            users_total: 2,
            active_badges: 2,
            door_count: 1,
            rule_count: 1,
            doors: [{ door_id: '0102', terminal_idx: 1, from_hhmm: '00:00', to_hhmm: '23:59', day_mask: '1111111', days: 'Mon-Sun' }]
          },
          {
            id: 12,
            name: 'Lab Access',
            state: 'active',
            active: true,
            deleted: false,
            users_total: 1,
            active_badges: 1,
            door_count: 1,
            rule_count: 1,
            doors: [{ door_id: '0301', terminal_idx: 3, from_hhmm: '00:00', to_hhmm: '23:59', day_mask: '1111111', days: 'Mon-Sun' }]
          }
        ],
        selectedId: null,
        isAdmin: false,
        onSelect: vi.fn(),
        onRefresh: vi.fn()
      }
    });
    flushSync();

    expect(target.querySelectorAll('tbody tr')).toHaveLength(3);
    // Row 0 (Server Room) matches 1 group; Row 1 (Warehouse) matches 0 -> grey "-".
    const rowsBefore = target.querySelectorAll('tbody tr');
    expect(rowsBefore[0].querySelectorAll('td')[4].textContent?.trim()).toBe('1');
    expect(rowsBefore[1].querySelectorAll('td')[4].textContent?.trim()).toBe('-');
    expect(rowsBefore[1].querySelectorAll('td')[4].querySelector('span.text-slate-500')).not.toBeNull();

    // Open searchable multi-select Access Groups picker and select both "IT Room Only" and "Lab Access".
    (target.querySelector('[data-testid="doors-group-filter-btn"]') as HTMLButtonElement).click();
    flushSync();

    const checkGroup = (labelText: string) => {
      const lbl = Array.from(target.querySelectorAll('label')).find((l) => l.textContent?.includes(labelText))!;
      const cb = lbl.querySelector('input[type="checkbox"]') as HTMLInputElement;
      cb.checked = true;
      cb.dispatchEvent(new Event('change', { bubbles: true }));
      flushSync();
    };

    checkGroup('IT Room Only');
    expect(target.querySelectorAll('tbody tr')).toHaveLength(1);
    expect(target.querySelector('tbody tr')?.textContent).toContain('Server Room');

    checkGroup('Lab Access');
    const twoRows = target.querySelectorAll('tbody tr');
    expect(twoRows).toHaveLength(2);
    expect(target.textContent).toContain('Access Groups (2)');

    unmount(comp);
  });
});

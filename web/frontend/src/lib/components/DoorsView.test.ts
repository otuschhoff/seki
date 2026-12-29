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
    expect(headers).toEqual(['Name', 'Terminal', 'State', 'Access', 'Door ID', 'Addr', 'Source']);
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
});

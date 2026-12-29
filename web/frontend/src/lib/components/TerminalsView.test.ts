import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { DoorInfo, TerminalInfo } from '../../types';
import TerminalsView from './TerminalsView.svelte';

const baseTerminal: TerminalInfo = {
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
};

const sampleDoors: DoorInfo[] = [
  { index: 1, door_id: '0101', address: 'AA', gid: 1, did: 1, name: 'North', active: true, access_enabled: true, controller_id: '0100', source: 'sql' },
  { index: 2, door_id: '0102', address: 'AB', gid: 1, did: 2, name: 'South', active: false, access_enabled: true, controller_id: '0100', source: 'sql' },
  { index: 3, door_id: '0103', address: 'AC', gid: 1, did: 3, name: 'East', active: true, access_enabled: true, controller_id: '0100', source: 'sql' }
];

describe('TerminalsView door counts', () => {
  afterEach(() => {
    document.body.innerHTML = '';
    localStorage.clear();
  });

  it('shows Doors (Act/Tot) as clickable link for non-zero and non-clickable grey dash for 0/0', () => {
    const onOpenDoorsForTerminal = vi.fn();
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(TerminalsView, {
      target,
      props: {
        terminals: [
          baseTerminal,
          { ...baseTerminal, terminal_id: '0200', address: 'B@', name: 'SiteB-Empty' }
        ],
        doors: sampleDoors,
        selectedId: '0100',
        isAdmin: false,
        onSelect: vi.fn(),
        onOpenDoorsForTerminal,
        onProbe: vi.fn().mockResolvedValue([]),
        onReset: vi.fn().mockResolvedValue(undefined),
        onRefresh: vi.fn()
      }
    });
    flushSync();

    const headers = Array.from(target.querySelectorAll('thead th')).map((th) => th.textContent?.trim());
    expect(headers.slice(0, 7)).toEqual(['Name', 'IP:Port', 'Model', 'Doors (Act/Tot)', 'Status', 'ID', 'Addr']);

    const rows = target.querySelectorAll('tbody tr');
    expect(rows).toHaveLength(2);
    // Row 0 (0100) has 2 active of 3 total doors -> clickable link invoking onOpenDoorsForTerminal.
    const doorLink = rows[0].querySelectorAll('td')[3].querySelector('button') as HTMLButtonElement | null;
    expect(doorLink?.textContent?.trim()).toBe('2/3');
    doorLink!.click();
    expect(onOpenDoorsForTerminal).toHaveBeenCalledWith('SiteA-Main');

    // Row 1 (0200) has 0 doors -> rendered as non-clickable grey "-" in HTML (and 0 in tblx exports).
    const emptyDoorCell = rows[1].querySelectorAll('td')[3];
    expect(emptyDoorCell.textContent?.trim()).toBe('-');
    expect(emptyDoorCell.querySelector('span.text-slate-500')).not.toBeNull();
    expect(emptyDoorCell.querySelector('button')).toBeNull();

    unmount(comp);
  });
});

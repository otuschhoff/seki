import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import CommandPalette from './CommandPalette.svelte';

describe('CommandPalette', () => {
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('filters terminals and badges and invokes navigation on selection', () => {
    const onNavigate = vi.fn();
    const onClose = vi.fn();
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(CommandPalette, {
      target,
      props: {
        open: true,
        onClose,
        onNavigate,
        onProbeAll: vi.fn(),
        onToggleDrawer: vi.fn(),
        terminals: [
          {
            name: 'Server Room',
            terminal_id: '0102',
            address: '@B',
            ip: '192.0.2.20',
            port: 4001,
            gid: 0,
            did: 2,
            device_range_start: 0,
            device_range_end: 0,
            model: 'B9500',
            dst_extended: false,
            bps: 9600,
            mode: 0,
            type: 0,
            flags: 0,
            encoding: 'ascii',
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
        ],
        doors: [],
        groups: [],
        badges: [
          {
            company_id: 1,
            employee_no: 42,
            badge_id: '00113',
            display_name: 'Alice Example',
            ad_username: 'alice',
            active: true
          }
        ]
      }
    });

    const input = target.querySelector('input[type="text"]') as HTMLInputElement;
    input.value = '00113';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();

    const buttons = target.querySelectorAll('button');
    expect(buttons).toHaveLength(1);
    expect(buttons[0].textContent).toContain('Alice Example');

    buttons[0].click();
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onNavigate).toHaveBeenCalledWith('badges', '00113');

    unmount(comp);
  });
});

import { flushSync, mount, tick, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import CommandPalette from './CommandPalette.svelte';

describe('CommandPalette', () => {
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('auto-focuses input, searches full object fields (e.g. terminal model), and closes on Escape or backdrop click', async () => {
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
            model: 'TimeTerm-9300',
            program_number: '666-00-X-001',
            dst_extended: false,
            bps: 9600,
            mode: 0,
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
        ],
        doors: [],
        groups: [],
        badges: [
          {
            company_id: 1,
            company_name: 'Acme GmbH',
            employee_no: 42,
            badge_id: '00113',
            display_name: 'Alice Example',
            ad_username: 'alice',
            email: 'alice@corp.example.com',
            active: true
          }
        ]
      }
    });
    flushSync();
    await tick();

    const input = target.querySelector('input[type="text"]') as HTMLInputElement;
    expect(document.activeElement).toBe(input);

    // Search by terminal model name.
    input.value = 'TimeTerm-9300';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    const modelButtons = target.querySelectorAll('button');
    expect(modelButtons).toHaveLength(1);
    expect(modelButtons[0].textContent).toContain('Server Room');

    // Search by badge email / company.
    input.value = 'alice@corp.example.com';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    const badgeButtons = target.querySelectorAll('button');
    expect(badgeButtons).toHaveLength(1);
    expect(badgeButtons[0].textContent).toContain('Alice Example');

    badgeButtons[0].click();
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onNavigate).toHaveBeenCalledWith('badges', '00113');

    // Window-level Escape closes modal even when input is blurred.
    input.blur();
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    expect(onClose).toHaveBeenCalledTimes(2);

    // Clicking outside modal (on backdrop) closes modal.
    const backdrop = target.querySelector('[data-testid="palette-backdrop"]') as HTMLElement;
    backdrop.click();
    expect(onClose).toHaveBeenCalledTimes(3);

    unmount(comp);
  });
});

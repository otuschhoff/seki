import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { TerminalInfo } from '../types';
import TerminalModal from './components/modals/TerminalModal.svelte';
import TerminalsView from './components/TerminalsView.svelte';
import {
  TERMINAL_COLOR_PRESETS,
  defaultTerminalColor,
  isValidHexColor,
  resolveTerminalColor
} from './terminalColor';

const mounted: Array<{ inst: Record<string, unknown>; host: HTMLElement }> = [];

afterEach(() => {
  while (mounted.length > 0) {
    const entry = mounted.pop()!;
    unmount(entry.inst);
    entry.host.remove();
  }
});

function createHost(): HTMLElement {
  const host = document.createElement('div');
  document.body.appendChild(host);
  return host;
}

const sampleTerminal: TerminalInfo = {
  name: 'SiteA-AC-0000',
  terminal_id: '0000',
  address: '@@',
  ip: '192.0.2.10',
  port: 30464,
  gid: 0,
  did: 0,
  device_range_start: 0,
  device_range_end: 0,
  model: 'AccessCtrl-9290',
  dst_extended: false,
  color: '#fb7185',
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
  packets_in: 1,
  packets_out: 1,
  retransmits: 0,
  bookings_total: 0
};

describe('terminalColor', () => {
  it('assigns distinct deterministic colours to sequential 4-digit terminal IDs', () => {
    const ids = Array.from({ length: TERMINAL_COLOR_PRESETS.length }, (_, i) => `${String(i).padStart(2, '0')}00`);
    const colors = ids.map((id) => defaultTerminalColor(id));
    expect(new Set(colors).size).toBe(TERMINAL_COLOR_PRESETS.length);
    expect(defaultTerminalColor('0100')).toBe(colors[1]);
  });

  it('prefers explicit valid hex colour and normalizes casing, falling back on invalid values', () => {
    expect(isValidHexColor('#38BDF8')).toBe(true);
    expect(isValidHexColor('#fff')).toBe(false);
    expect(isValidHexColor('red')).toBe(false);

    expect(resolveTerminalColor({ terminal_id: '0000', color: ' #38BDF8 ' })).toBe('#38bdf8');
    expect(resolveTerminalColor({ terminal_id: '0000', color: 'not-a-color' })).toBe(defaultTerminalColor('0000'));

    const map = new Map<string, TerminalInfo>([['0000', sampleTerminal]]);
    expect(resolveTerminalColor('0000', map)).toBe('#fb7185');
    expect(resolveTerminalColor('0100', map)).toBe(defaultTerminalColor('0100'));
    expect(resolveTerminalColor(null)).toBeNull();
  });

  it('renders coloured rounded squares before terminal names in TerminalsView', () => {
    const host = createHost();
    const inst = mount(TerminalsView, {
      target: host,
      props: {
        terminals: [sampleTerminal],
        doors: [],
        selectedId: '0000',
        isAdmin: false,
        onSelect: vi.fn(),
        onProbe: vi.fn(async () => []),
        onReset: vi.fn(async () => {}),
        onRefresh: vi.fn()
      }
    });
    flushSync();
    mounted.push({ inst: inst as Record<string, unknown>, host });

    const swatches = host.querySelectorAll('[data-testid="terminal-swatch"]');
    expect(swatches.length).toBeGreaterThanOrEqual(2);
    for (const el of swatches) {
      expect(el.getAttribute('style')).toContain('rgb(251, 113, 133)');
    }
  });

  it('submits selected colour preset and supports resetting to auto in TerminalModal', () => {
    const onSave = vi.fn();
    const host = createHost();
    const inst = mount(TerminalModal, {
      target: host,
      props: {
        open: true,
        initial: sampleTerminal,
        onSave,
        onCancel: vi.fn()
      }
    });
    flushSync();
    mounted.push({ inst: inst as Record<string, unknown>, host });

    const emeraldBtn = host.querySelector<HTMLButtonElement>('[data-testid="color-preset-emerald"]');
    const form = host.querySelector<HTMLFormElement>('form');
    expect(emeraldBtn).not.toBeNull();
    expect(form).not.toBeNull();

    emeraldBtn!.click();
    flushSync();
    form!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
    expect(onSave).toHaveBeenCalledTimes(1);
    expect(onSave.mock.calls[0][0].color).toBe('#34d399');

    const autoBtn = host.querySelector<HTMLButtonElement>('[data-testid="terminal-color-auto"]');
    expect(autoBtn).not.toBeNull();
    autoBtn!.click();
    flushSync();
    form!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
    expect(onSave).toHaveBeenCalledTimes(2);
    expect(onSave.mock.calls[1][0].color).toBeUndefined();
  });
});

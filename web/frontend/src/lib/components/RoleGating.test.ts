import { mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { DBConfigResponse, DBHealthResponse, TerminalInfo } from '../../types';
import DatabaseView from './DatabaseView.svelte';
import TerminalsView from './TerminalsView.svelte';

const sampleTerminal: TerminalInfo = {
  name: 'Main Gate',
  terminal_id: '0000',
  address: '@@',
  ip: '192.0.2.10',
  port: 4001,
  gid: 0,
  did: 0,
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
  last_recv_seq: 10,
  last_sent_seq: 10,
  packets_in: 100,
  packets_out: 100,
  retransmits: 0,
  bookings_total: 5
};

const sampleDBHealth: DBHealthResponse = {
  configured: true,
  reachable: true,
  latency_ms: 4,
  checked_at: '2026-04-20T12:00:00Z',
  buffered_pending: 0,
  replayed_total: 0,
  bookings_received: 10,
  bookings_stored: 10,
  syncs_completed: 2,
  syncs_failed: 0
};

const sampleDBConfig: DBConfigResponse = {
  configured: true,
  mode: 'sql',
  driver: 'sqlserver',
  server: 'sql.corp.example.com',
  port: '1433',
  database: 'accessdb',
  write_audit_log: true,
  send_date_time: true,
  send_dst: true
};

describe('Role-gating in views', () => {
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('gates Reset vs Edit/Delete/Add Terminal across viewer, operator, and admin roles', () => {
    const mountTerm = (isAdmin: boolean, isOperator: boolean) => {
      const el = document.createElement('div');
      document.body.appendChild(el);
      const comp = mount(TerminalsView, {
        target: el,
        props: {
          terminals: [sampleTerminal],
          selectedId: '0000',
          isAdmin,
          isOperator,
          onSelect: vi.fn(),
          onProbe: vi.fn().mockResolvedValue([]),
          onReset: vi.fn().mockResolvedValue(undefined),
          onRefresh: vi.fn()
        }
      });
      return { el, comp };
    };

    const viewer = mountTerm(false, false);
    expect(viewer.el.querySelector('[data-testid="reset-terminal-btn"]')).toBeNull();
    expect(viewer.el.querySelector('[data-testid="add-terminal-btn"]')).toBeNull();
    expect(viewer.el.querySelector('[data-testid="edit-terminal-btn"]')).toBeNull();
    expect(viewer.el.querySelector('[data-testid="delete-terminal-btn"]')).toBeNull();
    unmount(viewer.comp);

    const operator = mountTerm(false, true);
    expect(operator.el.querySelector('[data-testid="reset-terminal-btn"]')).not.toBeNull();
    expect(operator.el.querySelector('[data-testid="add-terminal-btn"]')).toBeNull();
    expect(operator.el.querySelector('[data-testid="edit-terminal-btn"]')).toBeNull();
    expect(operator.el.querySelector('[data-testid="delete-terminal-btn"]')).toBeNull();
    unmount(operator.comp);

    const admin = mountTerm(true, true);
    expect(admin.el.querySelector('[data-testid="reset-terminal-btn"]')).not.toBeNull();
    expect(admin.el.querySelector('[data-testid="add-terminal-btn"]')).not.toBeNull();
    expect(admin.el.querySelector('[data-testid="edit-terminal-btn"]')).not.toBeNull();
    expect(admin.el.querySelector('[data-testid="delete-terminal-btn"]')).not.toBeNull();
    unmount(admin.comp);
  });

  it('hides Trigger Sync Now for viewer and renders it for operator and admin', () => {
    for (const tc of [
      { isAdmin: false, isOperator: false, want: false },
      { isAdmin: false, isOperator: true, want: true },
      { isAdmin: true, isOperator: true, want: true }
    ]) {
      const el = document.createElement('div');
      document.body.appendChild(el);
      const comp = mount(DatabaseView, {
        target: el,
        props: {
          config: sampleDBConfig,
          health: sampleDBHealth,
          isAdmin: tc.isAdmin,
          isOperator: tc.isOperator,
          onTriggerSync: vi.fn().mockResolvedValue(undefined),
          onRefresh: vi.fn()
        }
      });
      if (tc.want) {
        expect(el.querySelector('[data-testid="trigger-sync-btn"]')).not.toBeNull();
      } else {
        expect(el.querySelector('[data-testid="trigger-sync-btn"]')).toBeNull();
      }
      unmount(comp);
    }
  });
});

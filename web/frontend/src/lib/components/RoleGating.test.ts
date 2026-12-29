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

  it('hides Reset Terminal for viewer and renders it for admin', () => {
    const viewerEl = document.createElement('div');
    document.body.appendChild(viewerEl);
    const viewerComp = mount(TerminalsView, {
      target: viewerEl,
      props: {
        terminals: [sampleTerminal],
        selectedId: '0000',
        isAdmin: false,
        onSelect: vi.fn(),
        onProbe: vi.fn().mockResolvedValue([]),
        onReset: vi.fn().mockResolvedValue(undefined),
        onRefresh: vi.fn()
      }
    });
    expect(viewerEl.querySelector('[data-testid="reset-terminal-btn"]')).toBeNull();
    unmount(viewerComp);

    const adminEl = document.createElement('div');
    document.body.appendChild(adminEl);
    const adminComp = mount(TerminalsView, {
      target: adminEl,
      props: {
        terminals: [sampleTerminal],
        selectedId: '0000',
        isAdmin: true,
        onSelect: vi.fn(),
        onProbe: vi.fn().mockResolvedValue([]),
        onReset: vi.fn().mockResolvedValue(undefined),
        onRefresh: vi.fn()
      }
    });
    expect(adminEl.querySelector('[data-testid="reset-terminal-btn"]')).not.toBeNull();
    unmount(adminComp);
  });

  it('hides Trigger Sync Now for viewer and renders it for admin', () => {
    const viewerEl = document.createElement('div');
    document.body.appendChild(viewerEl);
    const viewerComp = mount(DatabaseView, {
      target: viewerEl,
      props: {
        config: sampleDBConfig,
        health: sampleDBHealth,
        isAdmin: false,
        onTriggerSync: vi.fn().mockResolvedValue(undefined),
        onRefresh: vi.fn()
      }
    });
    expect(viewerEl.querySelector('[data-testid="trigger-sync-btn"]')).toBeNull();
    unmount(viewerComp);

    const adminEl = document.createElement('div');
    document.body.appendChild(adminEl);
    const adminComp = mount(DatabaseView, {
      target: adminEl,
      props: {
        config: sampleDBConfig,
        health: sampleDBHealth,
        isAdmin: true,
        onTriggerSync: vi.fn().mockResolvedValue(undefined),
        onRefresh: vi.fn()
      }
    });
    expect(adminEl.querySelector('[data-testid="trigger-sync-btn"]')).not.toBeNull();
    unmount(adminComp);
  });
});

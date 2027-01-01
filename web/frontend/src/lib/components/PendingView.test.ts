import { mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { api } from '../api';
import PendingView from './PendingView.svelte';

const samplePending = [
  {
    id: 'chg-1',
    created_at: '2026-04-20T12:00:00Z',
    source: 'timeaccess-badge-sync',
    kind: 'badge_sync',
    summary: 'Partial badge sync: 1 employee(s) across 1 address(es)',
    record_count: 2,
    wave_count: 2,
    diff: {
      category: 'access',
      added: 1,
      unchanged: 150,
      dropped_unconfigured: 800,
      delta_only: true,
      details: '+1 added, 150 unchanged skipped [+0001234(@@)]'
    },
    status: 'pending' as const,
    batches: [
      {
        address: '@@',
        terminal_id: '0000',
        terminal_name: 'AC-0000',
        records: ['@@ Y0 0000001234', '@@ >9']
      }
    ]
  }
];

async function flushMicrotasks(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await Promise.resolve();
  }
}

describe('PendingView', () => {
  afterEach(() => {
    document.body.innerHTML = '';
    vi.restoreAllMocks();
  });

  it('renders raw TermProto records and gates Approve/Reject by role', async () => {
    vi.spyOn(api, 'pendingChanges').mockResolvedValue(samplePending);

    const viewerHost = document.createElement('div');
    document.body.appendChild(viewerHost);
    const viewerInst = mount(PendingView, {
      target: viewerHost,
      props: {
        isAdmin: false,
        terminalMode: 'manual-confirm',
        onChanged: () => {},
        onNotify: () => {}
      }
    });
    await flushMicrotasks();
    expect(viewerHost.textContent).toContain('@@ Y0 0000001234');
    expect(viewerHost.textContent).toContain('Delta Assessment');
    expect(viewerHost.textContent).toContain('150 unchanged skipped');
    expect(viewerHost.textContent).toContain('2 waves coalesced');
    expect(viewerHost.textContent).not.toContain('Approve & Send');
    expect(viewerHost.textContent).not.toContain('Accept as Baseline');
    await unmount(viewerInst);

    const opHost = document.createElement('div');
    document.body.appendChild(opHost);
    const opInst = mount(PendingView, {
      target: opHost,
      props: {
        isAdmin: false,
        isOperator: true,
        terminalMode: 'manual-confirm',
        onChanged: () => {},
        onNotify: () => {}
      }
    });
    await flushMicrotasks();
    expect(opHost.textContent).toContain('Approve & Send');
    expect(opHost.textContent).toContain('Accept as Baseline');
    expect(opHost.textContent).toContain('Reject');
    await unmount(opInst);

    const adminHost = document.createElement('div');
    document.body.appendChild(adminHost);
    const adminInst = mount(PendingView, {
      target: adminHost,
      props: {
        isAdmin: true,
        terminalMode: 'manual-confirm',
        onChanged: () => {},
        onNotify: () => {}
      }
    });
    await flushMicrotasks();
    expect(adminHost.textContent).toContain('Approve & Send');
    expect(adminHost.textContent).toContain('Accept as Baseline');
    expect(adminHost.textContent).toContain('Reject');
    await unmount(adminInst);
  });
});

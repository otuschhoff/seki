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
    expect(viewerHost.textContent).not.toContain('Approve & Send');
    await unmount(viewerInst);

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
    expect(adminHost.textContent).toContain('Reject');
    await unmount(adminInst);
  });
});

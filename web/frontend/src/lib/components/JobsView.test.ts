import { mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { api } from '../api';
import JobsView from './JobsView.svelte';

async function flushMicrotasks(): Promise<void> {
  for (let i = 0; i < 8; i++) {
    await Promise.resolve();
  }
}

describe('JobsView', () => {
  afterEach(() => {
    document.body.innerHTML = '';
    vi.restoreAllMocks();
  });

  it('renders modular components, toggles enable/dry-run, triggers dry-run, and shows history', async () => {
    const sampleJob = {
      id: 'tariff_calc',
      name: 'Tariff & Time-Account Engine',
      description: 'Processes TARIFBEARBEITUNGEN into ZEITKONTENWERTE',
      enabled: false,
      dry_run: true,
      running: false,
      interval: '2s',
      schedule_desc: 'every 2s',
      last_duration_ms: 1.5,
      last_status: 'idle',
      runs_total: 0,
      runs_failed: 0,
      items_total: 0
    };
    vi.spyOn(api, 'jobs').mockResolvedValue([sampleJob]);
    const setSpy = vi.spyOn(api, 'setJobConfig').mockResolvedValue({ ...sampleJob, enabled: true });
    const trigSpy = vi.spyOn(api, 'triggerJob').mockResolvedValue({
      run_id: 'run-1',
      component: 'tariff_calc',
      trigger: 'manual',
      dry_run: true,
      started_utc: '2026-12-30T09:00:00Z',
      duration_ms: 4.2,
      status: 'dry_run',
      items: 5,
      summary: 'dry-run evaluated 5 tariff day(s)'
    });
    vi.spyOn(api, 'jobRuns').mockResolvedValue([
      {
        run_id: 'run-1',
        component: 'tariff_calc',
        trigger: 'manual',
        dry_run: true,
        started_utc: '2026-12-30T09:00:00Z',
        duration_ms: 4.2,
        status: 'dry_run',
        items: 5,
        summary: 'dry-run evaluated 5 tariff day(s)'
      }
    ]);

    const notes: string[] = [];
    const host = document.createElement('div');
    document.body.appendChild(host);
    const comp = mount(JobsView, {
      target: host,
      props: { isAdmin: true, onNotify: (_t, msg) => notes.push(msg) }
    });
    await flushMicrotasks();

    expect(host.textContent).toContain('Tariff & Time-Account Engine');
    expect(host.textContent).toContain('DISABLED');
    expect(host.textContent).toContain('DRY-RUN');

    const enableBtn = Array.from(host.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Enable') as HTMLButtonElement;
    enableBtn.click();
    await flushMicrotasks();
    expect(setSpy).toHaveBeenCalledWith('tariff_calc', { enabled: true });

    const dryNowBtn = Array.from(host.querySelectorAll('button')).find((b) => b.textContent?.includes('Dry-Run Now')) as HTMLButtonElement;
    dryNowBtn.click();
    await flushMicrotasks();
    expect(trigSpy).toHaveBeenCalledWith('tariff_calc', true);

    const histBtn = Array.from(host.querySelectorAll('button')).find((b) => b.textContent?.includes('History')) as HTMLButtonElement;
    histBtn.click();
    await flushMicrotasks();
    expect(host.textContent).toContain('dry-run evaluated 5 tariff day(s)');

    unmount(comp);
  });
});

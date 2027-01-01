<script lang="ts">
  import { FlaskConical, History, Play, Power, RefreshCw, SlidersHorizontal } from '@lucide/svelte';
  import type { JobConfigUpdate, JobRun, JobStatus } from '../../types';
  import { api } from '../api';
  import { formatTimestamp } from '../format';
  import { t } from '../i18n.svelte';
  import StatusBadge from './StatusBadge.svelte';

  interface Props {
    isAdmin: boolean;
    isOperator?: boolean;
    onNotify: (tone: 'ok' | 'error', text: string) => void;
  }

  let { isAdmin, isOperator = false, onNotify }: Props = $props();

  const canOperate = $derived(isOperator || isAdmin);

  let jobs = $state<JobStatus[]>([]);
  let loading = $state(false);
  let busyId = $state<string | null>(null);
  let historyJobId = $state<string | null>(null);
  let historyRuns = $state<JobRun[]>([]);
  let loadingHistory = $state(false);

  let editingId = $state<string | null>(null);
  let editInterval = $state('');
  let editDailyTimes = $state('');
  let editWindowStart = $state('');
  let editWindowEnd = $state('');
  let editWeekdays = $state('');
  let editLogLevel = $state('');

  const enabledCount = $derived(jobs.filter((j) => j.enabled).length);
  const dryRunCount = $derived(jobs.filter((j) => j.dry_run).length);

  async function loadJobs() {
    loading = true;
    try {
      jobs = await api.jobs();
      if (historyJobId) {
        await loadHistory(historyJobId);
      }
    } catch (err) {
      onNotify('error', err instanceof Error ? err.message : 'Failed to load TimeEngine jobs');
    } finally {
      loading = false;
    }
  }

  async function loadHistory(id: string) {
    historyJobId = id;
    loadingHistory = true;
    try {
      historyRuns = await api.jobRuns(id, 30);
    } catch (err) {
      onNotify('error', err instanceof Error ? err.message : `Failed to load history for ${id}`);
    } finally {
      loadingHistory = false;
    }
  }

  async function updateJob(id: string, upd: JobConfigUpdate, okMsg: string) {
    if (!isAdmin) return;
    busyId = id;
    try {
      const updated = await api.setJobConfig(id, upd);
      jobs = jobs.map((j) => (j.id === id ? updated : j));
      onNotify('ok', okMsg);
    } catch (err) {
      onNotify('error', err instanceof Error ? err.message : `Failed to update ${id}`);
    } finally {
      busyId = null;
    }
  }

  async function runJob(id: string, dryRun?: boolean) {
    if (!canOperate) return;
    busyId = id;
    try {
      const run = await api.triggerJob(id, dryRun);
      onNotify('ok', `${id}: ${run.status} (${run.items} items, ${run.duration_ms.toFixed(1)} ms) — ${run.summary || 'done'}`);
      await loadJobs();
      if (historyJobId === id) {
        await loadHistory(id);
      }
    } catch (err) {
      onNotify('error', err instanceof Error ? err.message : `Failed to trigger ${id}`);
    } finally {
      busyId = null;
    }
  }

  function openEditor(j: JobStatus) {
    if (editingId === j.id) {
      editingId = null;
      return;
    }
    editingId = j.id;
    editInterval = j.interval ?? '';
    editDailyTimes = (j.daily_times ?? []).join(', ');
    editWindowStart = j.window_start ?? '';
    editWindowEnd = j.window_end ?? '';
    editWeekdays = (j.weekdays ?? []).join(', ');
    editLogLevel = j.log_level ?? '';
  }

  async function saveSchedule(id: string) {
    const parseList = (s: string) =>
      s
        .split(',')
        .map((v) => v.trim())
        .filter(Boolean);
    await updateJob(
      id,
      {
        interval: editInterval.trim(),
        daily_times: parseList(editDailyTimes),
        window_start: editWindowStart.trim(),
        window_end: editWindowEnd.trim(),
        weekdays: parseList(editWeekdays),
        log_level: editLogLevel.trim()
      },
      `Updated schedule & logging for ${id}.`
    );
    editingId = null;
  }

  function statusTone(st: string): 'ok' | 'warn' | 'error' | 'info' | 'muted' {
    switch (st) {
      case 'ok':
        return 'ok';
      case 'dry_run':
        return 'info';
      case 'error':
        return 'error';
      default:
        return 'muted';
    }
  }

  $effect(() => {
    void loadJobs();
  });
</script>

<div class="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div>
      <h1 class="text-base font-semibold text-slate-100">{t('jobs.title')}</h1>
      <p class="text-xs text-slate-400">{t('jobs.subtitle')}</p>
    </div>
    <div class="flex items-center gap-2 text-xs">
      <StatusBadge tone={enabledCount > 0 ? 'ok' : 'muted'} label={`Enabled: ${enabledCount} / ${jobs.length}`} />
      {#if dryRunCount > 0}
        <StatusBadge tone="info" label={`Dry-Run: ${dryRunCount}`} />
      {/if}
      <button
        type="button"
        onclick={() => void loadJobs()}
        disabled={loading}
        aria-label="Refresh engine jobs"
        class="rounded border border-slate-700 bg-slate-900 p-1.5 text-slate-300 hover:bg-slate-800 disabled:opacity-50"
      >
        <RefreshCw class="h-3.5 w-3.5" />
      </button>
    </div>
  </div>

  {#if jobs.length === 0}
    <div class="rounded-lg border border-slate-800 bg-slate-900/60 p-6 text-center text-xs text-slate-400">
      No TimeEngine components registered (configure SQL TimeAccess bridge to enable modular workers).
    </div>
  {:else}
    <div class="grid grid-cols-1 gap-3 xl:grid-cols-2">
      {#each jobs as j (j.id)}
        <div class="flex flex-col gap-2.5 rounded-lg border border-slate-800 bg-slate-900/70 p-3.5">
          <div class="flex flex-wrap items-start justify-between gap-2">
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <span class="text-sm font-semibold text-slate-100">{j.name}</span>
                <span class="rounded bg-slate-800 px-1.5 py-0.5 font-mono text-[11px] text-slate-400">{j.id}</span>
                {#if j.running}
                  <StatusBadge tone="warn" label="RUNNING" dot />
                {:else if j.enabled}
                  <StatusBadge tone="ok" label="ENABLED" dot />
                {:else}
                  <StatusBadge tone="muted" label="DISABLED" />
                {/if}
                {#if j.dry_run}
                  <StatusBadge tone="info" label="DRY-RUN" />
                {/if}
              </div>
              <p class="mt-1 text-xs text-slate-400">{j.description}</p>
            </div>
          </div>

          <div class="grid grid-cols-2 gap-2 rounded border border-slate-800/80 bg-slate-950/50 p-2 text-[11px] sm:grid-cols-4">
            <div>
              <div class="text-[10px] uppercase text-slate-500">Schedule</div>
              <div class="font-mono text-slate-200">{j.schedule_desc}</div>
            </div>
            <div>
              <div class="text-[10px] uppercase text-slate-500">Last Run</div>
              <div class="flex items-center gap-1.5">
                <StatusBadge tone={statusTone(j.last_status)} label={j.last_status} />
                <span class="font-mono text-slate-400">{j.last_run_utc ? formatTimestamp(j.last_run_utc) : '-'}</span>
              </div>
            </div>
            <div>
              <div class="text-[10px] uppercase text-slate-500">Runs / Errors</div>
              <div class="font-mono text-slate-200">
                {j.runs_total} / <span class={j.runs_failed > 0 ? 'text-rose-400' : 'text-slate-400'}>{j.runs_failed}</span>
              </div>
            </div>
            <div>
              <div class="text-[10px] uppercase text-slate-500">Items / Latency</div>
              <div class="font-mono text-slate-200">{j.items_total} ({j.last_duration_ms.toFixed(1)} ms)</div>
            </div>
          </div>

          {#if j.last_error}
            <div class="rounded border border-rose-500/30 bg-rose-500/10 px-2.5 py-1.5 font-mono text-[11px] text-rose-300">
              {j.last_error}
            </div>
          {:else if j.last_summary}
            <div class="font-mono text-[11px] text-slate-300">{j.last_summary}</div>
          {/if}

          <div class="flex flex-wrap items-center gap-1.5 pt-0.5 text-[11px]">
            {#if isAdmin}
              <button
                type="button"
                disabled={busyId === j.id}
                onclick={() => void updateJob(j.id, { enabled: !j.enabled }, `${j.id} ${j.enabled ? 'disabled' : 'enabled'}.`)}
                class={`inline-flex items-center gap-1 rounded border px-2 py-1 font-medium disabled:opacity-50 ${
                  j.enabled
                    ? 'border-amber-500/40 bg-amber-500/10 text-amber-300 hover:bg-amber-500/20'
                    : 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300 hover:bg-emerald-500/20'
                }`}
              >
                <Power class="h-3 w-3" /> {j.enabled ? 'Disable' : 'Enable'}
              </button>
              <button
                type="button"
                disabled={busyId === j.id}
                onclick={() => void updateJob(j.id, { dry_run: !j.dry_run }, `${j.id} dry-run ${j.dry_run ? 'off' : 'on'}.`)}
                class="inline-flex items-center gap-1 rounded border border-sky-500/30 bg-sky-500/10 px-2 py-1 text-sky-300 hover:bg-sky-500/20 disabled:opacity-50"
              >
                <FlaskConical class="h-3 w-3" /> {j.dry_run ? 'Exit Dry-Run' : 'Set Dry-Run'}
              </button>
            {/if}
            {#if canOperate}
              <button
                type="button"
                disabled={busyId === j.id || j.running}
                onclick={() => void runJob(j.id, true)}
                class="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-800 px-2 py-1 text-slate-200 hover:bg-slate-700 disabled:opacity-50"
              >
                <FlaskConical class="h-3 w-3" /> Dry-Run Now
              </button>
              <button
                type="button"
                disabled={busyId === j.id || j.running}
                onclick={() => void runJob(j.id, false)}
                class="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-800 px-2 py-1 text-slate-200 hover:bg-slate-700 disabled:opacity-50"
              >
                <Play class="h-3 w-3" /> Run Now
              </button>
            {/if}
            {#if isAdmin}
              <button
                type="button"
                onclick={() => openEditor(j)}
                class="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-900 px-2 py-1 text-slate-300 hover:bg-slate-800"
              >
                <SlidersHorizontal class="h-3 w-3" /> Schedule
              </button>
            {/if}
            <button
              type="button"
              onclick={() => void (historyJobId === j.id ? (historyJobId = null) : loadHistory(j.id))}
              class={`inline-flex items-center gap-1 rounded border px-2 py-1 ${
                historyJobId === j.id
                  ? 'border-sky-500/40 bg-sky-500/20 text-sky-200'
                  : 'border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'
              }`}
            >
              <History class="h-3 w-3" /> History
            </button>
          </div>

          {#if editingId === j.id && isAdmin}
            <div class="grid grid-cols-2 gap-2 rounded border border-slate-700 bg-slate-950/80 p-2.5 text-[11px] sm:grid-cols-3">
              <label class="flex flex-col gap-1">
                <span class="text-slate-400">Interval (e.g. 2s, 30m)</span>
                <input type="text" bind:value={editInterval} class="px-2 py-1 font-mono text-xs" />
              </label>
              <label class="flex flex-col gap-1">
                <span class="text-slate-400">Daily Times (HH:MM)</span>
                <input type="text" bind:value={editDailyTimes} placeholder="00:12" class="px-2 py-1 font-mono text-xs" />
              </label>
              <label class="flex flex-col gap-1">
                <span class="text-slate-400">Log Level</span>
                <select bind:value={editLogLevel} class="px-2 py-1 font-mono text-xs">
                  <option value="">inherit</option>
                  <option value="debug">debug</option>
                  <option value="info">info</option>
                  <option value="warn">warn</option>
                  <option value="error">error</option>
                </select>
              </label>
              <label class="flex flex-col gap-1">
                <span class="text-slate-400">Window Start</span>
                <input type="text" bind:value={editWindowStart} placeholder="07:00" class="px-2 py-1 font-mono text-xs" />
              </label>
              <label class="flex flex-col gap-1">
                <span class="text-slate-400">Window End</span>
                <input type="text" bind:value={editWindowEnd} placeholder="20:00" class="px-2 py-1 font-mono text-xs" />
              </label>
              <label class="flex flex-col gap-1">
                <span class="text-slate-400">Weekdays</span>
                <input type="text" bind:value={editWeekdays} placeholder="Mon,Tue,Wed,Thu,Fri" class="px-2 py-1 font-mono text-xs" />
              </label>
              <div class="col-span-full flex justify-end gap-2 pt-1">
                <button
                  type="button"
                  onclick={() => (editingId = null)}
                  class="rounded border border-slate-700 px-2.5 py-1 text-slate-300 hover:bg-slate-800"
                >
                  Cancel
                </button>
                <button
                  type="button"
                  onclick={() => void saveSchedule(j.id)}
                  class="rounded border border-sky-500/40 bg-sky-500/20 px-2.5 py-1 font-medium text-sky-200 hover:bg-sky-500/30"
                >
                  Save Schedule
                </button>
              </div>
            </div>
          {/if}
        </div>
      {/each}
    </div>
  {/if}

  {#if historyJobId}
    <div class="rounded-lg border border-slate-800 bg-slate-900/80 p-3">
      <div class="mb-2 flex items-center justify-between">
        <div class="text-xs font-semibold text-slate-200">
          Dedicated Run History — <span class="font-mono text-sky-300">{historyJobId}</span>
        </div>
        <button
          type="button"
          onclick={() => (historyJobId = null)}
          class="text-[11px] text-slate-400 hover:text-slate-200"
        >
          Close
        </button>
      </div>
      {#if loadingHistory}
        <div class="py-4 text-center text-xs text-slate-400">Loading run history...</div>
      {:else if historyRuns.length === 0}
        <div class="py-4 text-center text-xs text-slate-500">No executions recorded yet for this component.</div>
      {:else}
        <div class="max-h-72 overflow-auto">
          <table class="w-full border-collapse text-left text-xs">
            <thead class="border-b border-slate-800 text-[10px] uppercase text-slate-400">
              <tr>
                <th class="px-2 py-1.5">Started</th>
                <th class="px-2 py-1.5">Trigger</th>
                <th class="px-2 py-1.5">Status</th>
                <th class="px-2 py-1.5 text-right">Duration</th>
                <th class="px-2 py-1.5 text-right">Items</th>
                <th class="px-2 py-1.5">Summary / Error</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-800/60 font-mono text-[11px]">
              {#each historyRuns as r (r.run_id)}
                <tr class="hover:bg-slate-800/50">
                  <td class="px-2 py-1.5 whitespace-nowrap text-slate-300">{formatTimestamp(r.started_utc)}</td>
                  <td class="px-2 py-1.5 text-slate-400">{r.trigger}{r.dry_run ? ' (dry)' : ''}</td>
                  <td class="px-2 py-1.5"><StatusBadge tone={statusTone(r.status)} label={r.status} /></td>
                  <td class="px-2 py-1.5 text-right text-slate-300">{r.duration_ms.toFixed(2)} ms</td>
                  <td class="px-2 py-1.5 text-right text-slate-300">{r.items}</td>
                  <td class={`px-2 py-1.5 ${r.error ? 'text-rose-300' : 'text-slate-300'}`}>{r.error || r.summary || '-'}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </div>
  {/if}
</div>

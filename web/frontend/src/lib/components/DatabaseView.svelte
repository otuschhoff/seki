<script lang="ts">
  import { Database, RefreshCw } from '@lucide/svelte';
  import type { DBConfigResponse, DBHealthResponse } from '../../types';
  import { formatTimestamp } from '../format';
  import { t } from '../i18n.svelte';
  import ConfirmModal from './ConfirmModal.svelte';
  import StatusBadge from './StatusBadge.svelte';

  interface Props {
    config: DBConfigResponse | null;
    health: DBHealthResponse | null;
    isAdmin: boolean;
    isOperator?: boolean;
    onTriggerSync: () => Promise<void>;
    onRefresh: () => void;
  }

  let { config, health, isAdmin, isOperator = false, onTriggerSync, onRefresh }: Props = $props();

  const canOperate = $derived(isOperator || isAdmin);

  let confirmOpen = $state(false);
  let busySync = $state(false);

  async function doSync() {
    busySync = true;
    try {
      await onTriggerSync();
      confirmOpen = false;
    } finally {
      busySync = false;
    }
  }
</script>

<div class="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto p-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div>
      <h1 class="text-base font-semibold text-slate-100">{t('database.title')}</h1>
      <p class="text-xs text-slate-400">{t('database.subtitle')}</p>
    </div>
    <div class="flex items-center gap-2">
      {#if canOperate}
        <button
          type="button"
          onclick={() => (confirmOpen = true)}
          data-testid="trigger-sync-btn"
          class="inline-flex items-center gap-1.5 rounded-md bg-sky-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-sky-500"
        >
          <Database class="h-3.5 w-3.5" /> Trigger Sync Now
        </button>
      {/if}
      <button
        type="button"
        onclick={onRefresh}
        class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
        aria-label="Refresh database status"
      >
        <RefreshCw class="h-3.5 w-3.5" />
      </button>
    </div>
  </div>

  <div class="grid grid-cols-1 gap-4 lg:grid-cols-2">
    <section class="rounded-lg border border-slate-800 bg-slate-900/80 p-4 text-xs">
      <div class="mb-3 flex items-center justify-between border-b border-slate-800 pb-2">
        <h2 class="font-semibold text-slate-200">Live Health &amp; Catch-Up Spool</h2>
        {#if health}
          <StatusBadge
            tone={!health.configured ? 'muted' : health.reachable ? 'ok' : 'error'}
            label={!health.configured ? 'Unconfigured' : health.reachable ? 'Reachable' : 'Unreachable'}
            dot
          />
        {/if}
      </div>
      {#if health}
        <dl class="space-y-2">
          <div class="flex justify-between"><dt class="text-slate-400">Ping Latency</dt><dd class="font-mono tabular-nums">{health.latency_ms} ms</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Checked At</dt><dd class="font-mono">{formatTimestamp(health.checked_at)}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Spool Pending / Replayed</dt><dd class="font-mono tabular-nums">{health.buffered_pending} / {health.replayed_total}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Bookings RX / Stored</dt><dd class="font-mono tabular-nums">{health.bookings_received} / {health.bookings_stored}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Syncs OK / Failed</dt><dd class="font-mono tabular-nums">{health.syncs_completed} / {health.syncs_failed}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Last Replay</dt><dd class="font-mono">{formatTimestamp(health.last_replay_at)}</dd></div>
        </dl>
        {#if health.error || health.buffer_last_error}
          <div class="mt-3 rounded border border-rose-500/30 bg-rose-500/10 p-2 font-mono text-[11px] text-rose-300">
            {health.error || health.buffer_last_error}
          </div>
        {/if}
      {:else}
        <div class="text-slate-500">Loading database health...</div>
      {/if}
    </section>

    <section class="rounded-lg border border-slate-800 bg-slate-900/80 p-4 text-xs">
      <div class="mb-3 border-b border-slate-800 pb-2">
        <h2 class="font-semibold text-slate-200">Connection Configuration</h2>
      </div>
      {#if config}
        <dl class="space-y-2">
          <div class="flex justify-between"><dt class="text-slate-400">Mode / Driver</dt><dd class="font-mono">{config.mode || '-'} / {config.driver || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Server / Port</dt><dd class="font-mono">{config.server || '-'}:{config.port || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Database / User</dt><dd class="font-mono">{config.database || '-'} / {config.username || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">TLS Encrypt</dt><dd class="font-mono">{config.encrypt || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Timezone</dt><dd class="font-mono">{config.timezone || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Scheduled Syncs</dt><dd class="font-mono">{config.sync_times?.join(', ') || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Send Date/Time · DST</dt><dd class="font-mono">{config.send_date_time ? 'yes' : 'no'} · {config.send_dst ? 'yes' : 'no'}</dd></div>
        </dl>
        {#if config.redacted_dsn}
          <div class="mt-3 rounded border border-slate-800 bg-slate-950 p-2 font-mono text-[11px] break-all text-slate-400">
            {config.redacted_dsn}
          </div>
        {/if}
      {:else}
        <div class="text-slate-500">Loading database configuration...</div>
      {/if}
    </section>
  </div>

  <ConfirmModal
    open={confirmOpen}
    title="Trigger Immediate Database Sync"
    message="Start an immediate database master-data sync and push updated badge/access tables to connected terminals?"
    confirmLabel="Trigger Sync"
    busy={busySync}
    onConfirm={doSync}
    onCancel={() => (confirmOpen = false)}
  />
</div>

<script lang="ts">
  import { Activity, Cpu, Database, Download, KeyRound, ListChecks, RefreshCw, Zap } from '@lucide/svelte';
  import type {
    DaemonEvent,
    DBHealthResponse,
    KeytabRotationSummary,
    Order,
    PingResponse,
    TerminalInfo
  } from '../../types';
  import { formatTimestamp, formatUptime } from '../format';
  import { t } from '../i18n.svelte';
  import StatusBadge from './StatusBadge.svelte';

  interface Props {
    ping: PingResponse | null;
    terminals: TerminalInfo[];
    dbHealth: DBHealthResponse | null;
    orders: Order[];
    events: DaemonEvent[];
    keytabRotation?: KeytabRotationSummary | null;
    isAdmin: boolean;
    isOperator?: boolean;
    busyProbe: boolean;
    busySync: boolean;
    busyBundle: boolean;
    busyKeytabRotate?: boolean;
    onProbeAll: () => void;
    onTriggerSync: () => void;
    onDownloadBundle: () => void;
    onRotateKeytab?: () => void;
    onRefresh: () => void;
  }

  let {
    ping,
    terminals,
    dbHealth,
    orders,
    events,
    keytabRotation = null,
    isAdmin,
    isOperator = false,
    busyProbe,
    busySync,
    busyBundle,
    busyKeytabRotate = false,
    onProbeAll,
    onTriggerSync,
    onDownloadBundle,
    onRotateKeytab,
    onRefresh
  }: Props = $props();

  const canOperate = $derived(isOperator || isAdmin);

  const onlineCount = $derived(terminals.filter((t) => t.online && !t.disabled).length);
  const offlineCount = $derived(terminals.filter((t) => !t.online && !t.disabled).length);
  const disabledCount = $derived(terminals.filter((t) => t.disabled).length);
  const recentEvents = $derived(events.slice(-12).reverse());

  function eventLevelClass(lvl: string): string {
    switch (lvl.toUpperCase()) {
      case 'ERROR':
        return 'border-rose-500/30 bg-rose-500/15 text-rose-300';
      case 'WARN':
      case 'WARNING':
        return 'border-amber-500/30 bg-amber-500/15 text-amber-300';
      case 'DEBUG':
        return 'border-slate-700 bg-slate-800 text-slate-400';
      default:
        return 'border-sky-500/30 bg-sky-500/15 text-sky-300';
    }
  }
</script>

<div class="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto p-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div>
      <h1 class="text-base font-semibold text-slate-100">{t('dashboard.title')}</h1>
      <p class="text-xs text-slate-400">{t('dashboard.subtitle')}</p>
    </div>
    <div class="flex items-center gap-2">
      <button
        type="button"
        onclick={onProbeAll}
        disabled={busyProbe}
        class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-medium text-slate-100 hover:bg-slate-700 disabled:opacity-50"
      >
        <Zap class="h-3.5 w-3.5 text-sky-400" />
        {busyProbe ? t('dashboard.probing') : t('dashboard.probeAll')}
      </button>
      {#if canOperate}
        <button
          type="button"
          onclick={onTriggerSync}
          disabled={busySync}
          data-testid="dashboard-trigger-sync-btn"
          class="inline-flex items-center gap-1.5 rounded-md bg-sky-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-sky-500 disabled:opacity-50"
        >
          <Database class="h-3.5 w-3.5" />
          {busySync ? t('dashboard.syncing') : t('dashboard.triggerSync')}
        </button>
      {/if}
      {#if isAdmin}
        <button
          type="button"
          onclick={onDownloadBundle}
          disabled={busyBundle}
          data-testid="download-bundle-btn"
          class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-medium text-slate-100 hover:bg-slate-700 disabled:opacity-50"
        >
          <Download class="h-3.5 w-3.5 text-sky-400" />
          {busyBundle ? t('dashboard.bundling') : t('dashboard.supportBundle')}
        </button>
      {/if}
      <button
        type="button"
        onclick={onRefresh}
        class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
        aria-label={t('common.refresh')}
      >
        <RefreshCw class="h-3.5 w-3.5" />
      </button>
    </div>
  </div>

  <div class="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-4">
    <div class="rounded-lg border border-slate-800 bg-slate-900/80 p-4">
      <div class="flex items-center justify-between text-xs text-slate-400">
        <span>{t('dashboard.card.daemon')}</span>
        <Activity class="h-4 w-4 text-sky-400" />
      </div>
      <div class="mt-2 flex items-baseline gap-2">
        <span class="font-mono text-lg font-semibold tabular-nums text-slate-100">
          {ping ? formatUptime(ping.uptime_seconds) : '-'}
        </span>
        {#if ping}
          <StatusBadge tone={ping.read_only ? 'warn' : 'ok'} label={ping.read_only ? 'Read-Only' : t('common.active')} dot />
        {/if}
      </div>
      <div class="mt-2 font-mono text-[11px] text-slate-400">
        {ping ? `v${ping.version} · PID ${ping.pid} · ${ping.os}/${ping.arch}` : t('common.loading')}
      </div>
    </div>

    <div class="rounded-lg border border-slate-800 bg-slate-900/80 p-4">
      <div class="flex items-center justify-between text-xs text-slate-400">
        <span>{t('dashboard.card.terminals')}</span>
        <Cpu class="h-4 w-4 text-emerald-400" />
      </div>
      <div class="mt-2 flex items-baseline gap-2">
        <span class="font-mono text-lg font-semibold tabular-nums text-slate-100">
          {onlineCount} / {terminals.length}
        </span>
        <span class="text-xs text-emerald-400">{t('common.online')}</span>
      </div>
      <div class="mt-2 flex gap-2 font-mono text-[11px] tabular-nums text-slate-400">
        <span>{t('common.offline')}: {offlineCount}</span>
        <span>·</span>
        <span>{t('common.disabled')}: {disabledCount}</span>
      </div>
    </div>

    <div class="rounded-lg border border-slate-800 bg-slate-900/80 p-4">
      <div class="flex items-center justify-between text-xs text-slate-400">
        <span>{t('dashboard.card.sql')}</span>
        <Database class="h-4 w-4 text-sky-400" />
      </div>
      <div class="mt-2 flex items-baseline gap-2">
        {#if !dbHealth}
          <span class="text-sm text-slate-400">{t('common.loading')}</span>
        {:else if !dbHealth.configured}
          <StatusBadge tone="muted" label={t('dashboard.notConfigured')} />
        {:else}
          <StatusBadge tone={dbHealth.reachable ? 'ok' : 'error'} label={dbHealth.reachable ? t('dashboard.reachable') : t('dashboard.unreachable')} dot />
          <span class="font-mono text-xs tabular-nums text-slate-300">{dbHealth.latency_ms} ms</span>
        {/if}
      </div>
      <div class="mt-2 font-mono text-[11px] tabular-nums text-slate-400">
        {#if dbHealth}
          spool pending: {dbHealth.buffered_pending} · replayed: {dbHealth.replayed_total}
        {:else}
          -
        {/if}
      </div>
    </div>

    <div class="rounded-lg border border-slate-800 bg-slate-900/80 p-4">
      <div class="flex items-center justify-between text-xs text-slate-400">
        <span>{t('dashboard.card.orders')}</span>
        <ListChecks class="h-4 w-4 text-amber-400" />
      </div>
      <div class="mt-2 flex items-baseline gap-2">
        <span class="font-mono text-lg font-semibold tabular-nums text-slate-100">{orders.length}</span>
        <span class="text-xs text-slate-400">{t('nav.orders')}</span>
      </div>
      <div class="mt-2 font-mono text-[11px] tabular-nums text-slate-400">
        dropped UDP packets: {ping?.dropped_packets ?? 0}
      </div>
    </div>
  </div>

  {#if keytabRotation?.configured}
    <div class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-slate-800 bg-slate-900/75 px-4 py-3 text-xs">
      <div class="flex flex-wrap items-center gap-3">
        <KeyRound class="h-4 w-4 text-sky-400" />
        <div>
          <div class="flex items-center gap-2">
            <span class="font-semibold text-slate-200">Kerberos Keytab Rotation</span>
            <StatusBadge
              tone={keytabRotation.last_error ? 'error' : keytabRotation.enabled ? 'ok' : 'muted'}
              label={keytabRotation.last_error ? 'Error' : keytabRotation.enabled ? 'Active' : 'Disabled'}
              dot
            />
          </div>
          <div class="mt-0.5 flex flex-wrap gap-x-3 gap-y-0.5 font-mono text-[11px] text-slate-400">
            <span>
              principal: {keytabRotation.principal || '-'}{keytabRotation.realm ? `@${keytabRotation.realm}` : ''}
            </span>
            {#if keytabRotation.current_kvno}
              <span>KVNO: {keytabRotation.current_kvno}</span>
            {/if}
            {#if keytabRotation.interval}
              <span>interval: {keytabRotation.interval}</span>
            {/if}
            {#if keytabRotation.next_rotation_at}
              <span>next: {formatTimestamp(keytabRotation.next_rotation_at)}</span>
            {/if}
          </div>
          {#if keytabRotation.last_error}
            <div class="mt-1 font-mono text-[11px] text-rose-300">{keytabRotation.last_error}</div>
          {/if}
        </div>
      </div>
      {#if isAdmin && keytabRotation.enabled && onRotateKeytab}
        <button
          type="button"
          onclick={onRotateKeytab}
          disabled={busyKeytabRotate}
          data-testid="rotate-keytab-btn"
          class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-medium text-slate-100 hover:bg-slate-700 disabled:opacity-50"
        >
          <KeyRound class="h-3.5 w-3.5 text-sky-400" />
          {busyKeytabRotate ? 'Rotating…' : 'Rotate Keytab'}
        </button>
      {/if}
    </div>
  {/if}

  <div class="rounded-lg border border-slate-800 bg-slate-900/70">
    <div class="flex items-center justify-between border-b border-slate-800 px-4 py-2.5">
      <h2 class="text-xs font-semibold uppercase tracking-wider text-slate-300">{t('dashboard.recentEvents')}</h2>
      <span class="font-mono text-[11px] text-slate-500">{t('dashboard.liveStream')}</span>
    </div>
    <div class="divide-y divide-slate-800/70 font-mono text-[11px]">
      {#if recentEvents.length === 0}
        <div class="px-4 py-6 text-center text-slate-500">{t('dashboard.noEvents')}</div>
      {:else}
        {#each recentEvents as ev, idx (`${ev.seq}-${ev.timestamp}-${idx}`)}
          <div class="flex items-center gap-3 px-4 py-1.5">
            <span class="shrink-0 tabular-nums text-slate-500">{formatTimestamp(ev.timestamp)}</span>
            <span class={`w-14 shrink-0 rounded border px-1.5 py-0.5 text-center text-[10px] font-semibold uppercase ${eventLevelClass(ev.level)}`}>{ev.level}</span>
            <span class="w-28 shrink-0 truncate text-slate-400">{ev.component || '-'}</span>
            <span class="min-w-0 flex-1 truncate text-slate-200">{ev.message}</span>
          </div>
        {/each}
      {/if}
    </div>
  </div>
</div>

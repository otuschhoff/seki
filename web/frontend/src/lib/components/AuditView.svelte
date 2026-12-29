<script lang="ts">
  import { RefreshCw } from '@lucide/svelte';
  import type { AuditConfigEntry, AuditFileInfo, AuditSQLEntry, AuditStatus, AuditTerminalEntry, TableColumn } from '../../types';
  import { api } from '../api';
  import { formatBytes, formatTimestamp } from '../format';
  import DataTable from './DataTable.svelte';
  import StatusBadge from './StatusBadge.svelte';

  interface Props {
    isAdmin: boolean;
    onOpenTerminal?: (terminalId: string) => void;
    onOpenBadge?: (badgeId: string) => void;
    onNotify: (tone: 'ok' | 'error', text: string) => void;
  }

  let { isAdmin, onOpenTerminal, onOpenBadge, onNotify }: Props = $props();

  let status = $state<AuditStatus | null>(null);
  let files = $state<AuditFileInfo[]>([]);
  let stream = $state<'config' | 'terminal' | 'sql'>('config');
  let selectedFile = $state('');
  let sqlErrorsOnly = $state(false);
  let configEntries = $state<AuditConfigEntry[]>([]);
  let terminalEntries = $state<AuditTerminalEntry[]>([]);
  let sqlEntries = $state<AuditSQLEntry[]>([]);
  let loading = $state(false);
  let saving = $state(false);

  const configCols: TableColumn<AuditConfigEntry>[] = [
    { key: 'ts', label: 'Timestamp', mono: true, value: (e) => formatTimestamp(e.ts_utc) },
    {
      key: 'term',
      label: 'Terminal',
      mono: true,
      value: (e) => e.terminal_id,
      link: (e) =>
        e.terminal_id && onOpenTerminal
          ? { label: e.terminal_name || e.terminal_id, title: e.terminal_id, onClick: () => onOpenTerminal(e.terminal_id) }
          : null
    },
    { key: 'actor', label: 'Actor', mono: true, value: (e) => e.actor || '-' },
    { key: 'type', label: 'Change', mono: true, value: (e) => e.change_type },
    {
      key: 'badge',
      label: 'Badge',
      mono: true,
      value: (e) => e.badge || '-',
      link: (e) => (e.badge && onOpenBadge ? { label: e.badge, onClick: () => onOpenBadge(e.badge!) } : null)
    },
    { key: 'ack', label: 'Status', mono: true, value: (e) => e.ack_status },
    { key: 'details', label: 'Details', value: (e) => e.details || e.error || '-' }
  ];

  const termCols: TableColumn<AuditTerminalEntry>[] = [
    { key: 'ts', label: 'Timestamp', mono: true, value: (e) => formatTimestamp(e.ts_utc) },
    {
      key: 'term',
      label: 'Terminal',
      mono: true,
      value: (e) => e.terminal_id,
      link: (e) => (e.terminal_id && onOpenTerminal ? { label: e.terminal_id, onClick: () => onOpenTerminal(e.terminal_id) } : null)
    },
    { key: 'event', label: 'Event', mono: true, value: (e) => e.event_type },
    {
      key: 'badge',
      label: 'Badge',
      mono: true,
      value: (e) => e.badge || '-',
      link: (e) => (e.badge && onOpenBadge ? { label: e.badge, onClick: () => onOpenBadge(e.badge!) } : null)
    },
    { key: 'code', label: 'Code', mono: true, value: (e) => e.code || '-' },
    { key: 'seq', label: 'Seq', mono: true, align: 'right', count: true, value: (e) => e.seq, sortValue: (e) => e.seq }
  ];

  const sqlCols: TableColumn<AuditSQLEntry>[] = [
    { key: 'ts', label: 'Timestamp', mono: true, value: (e) => formatTimestamp(e.ts_utc) },
    { key: 'op', label: 'Operation', mono: true, value: (e) => e.op },
    {
      key: 'dur',
      label: 'Duration (ms)',
      mono: true,
      align: 'right',
      value: (e) => e.duration_ms.toFixed(2),
      sortValue: (e) => e.duration_ms
    },
    { key: 'rows', label: 'Rows', mono: true, align: 'right', count: true, value: (e) => e.rows, sortValue: (e) => e.rows },
    {
      key: 'err',
      label: 'Status',
      value: (e) => (e.error ? e.error : 'OK'),
      badge: (e) => (e.error ? { tone: 'error', label: 'ERR' } : { tone: 'ok', label: 'OK' })
    },
    { key: 'query', label: 'SQL Statement', mono: true, value: (e) => e.query }
  ];

  const streamFiles = $derived(files.filter((f) => f.stream === stream));

  async function loadAll() {
    loading = true;
    try {
      const [st, fl] = await Promise.all([api.auditStatus(), api.auditFiles()]);
      status = st;
      files = fl;
      await loadEntries();
    } catch (err) {
      onNotify('error', err instanceof Error ? err.message : 'Failed to load audit status');
    } finally {
      loading = false;
    }
  }

  async function loadEntries() {
    try {
      if (stream === 'config') {
        configEntries = await api.auditConfigEntries({ file: selectedFile || undefined, limit: 250 });
      } else if (stream === 'terminal') {
        terminalEntries = await api.auditTerminalEntries({ file: selectedFile || undefined, limit: 250 });
      } else {
        sqlEntries = await api.auditSQLEntries({
          file: selectedFile || undefined,
          limit: 250,
          errors_only: sqlErrorsOnly
        });
      }
    } catch (err) {
      onNotify('error', err instanceof Error ? err.message : 'Failed to load audit entries');
    }
  }

  async function toggleFlag(field: 'config_enabled' | 'terminal_enabled' | 'sql_enabled') {
    if (!status || !isAdmin) return;
    saving = true;
    try {
      const current = field === 'sql_enabled' ? Boolean(status.sql_enabled) : status[field];
      status = await api.setAuditConfig({ [field]: !current });
      const label = field === 'config_enabled' ? 'config' : field === 'terminal_enabled' ? 'terminal' : 'SQL';
      onNotify('ok', `Audit ${label} stream updated.`);
    } catch (err) {
      onNotify('error', err instanceof Error ? err.message : 'Failed to update audit config');
    } finally {
      saving = false;
    }
  }

  $effect(() => {
    void loadAll();
  });
</script>

<div class="flex min-h-0 flex-1 flex-col gap-3 p-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div>
      <h1 class="text-base font-semibold text-slate-100">Audit Trail</h1>
      <p class="text-xs text-slate-400">Append-only configuration changes, terminal events, and SQL query telemetry</p>
    </div>
    <div class="flex flex-wrap items-center gap-2 text-xs">
      {#if status}
        <StatusBadge tone={status.config_enabled ? 'ok' : 'muted'} label={`Config: ${status.config_enabled ? 'ON' : 'OFF'}`} />
        <StatusBadge tone={status.terminal_enabled ? 'ok' : 'muted'} label={`Terminal: ${status.terminal_enabled ? 'ON' : 'OFF'}`} />
        <StatusBadge tone={status.sql_enabled ? 'ok' : 'muted'} label={`SQL: ${status.sql_enabled ? 'ON' : 'OFF'}`} />
        <span class="font-mono text-[11px] text-slate-400">{formatBytes(status.current_bytes)} / {formatBytes(status.max_bytes)}</span>
      {/if}
      {#if isAdmin && status}
        <button
          type="button"
          disabled={saving}
          onclick={() => toggleFlag('config_enabled')}
          class="rounded border border-slate-700 bg-slate-800 px-2.5 py-1 text-slate-200 hover:bg-slate-700 disabled:opacity-50"
        >
          Toggle Config Audit
        </button>
        <button
          type="button"
          disabled={saving}
          onclick={() => toggleFlag('terminal_enabled')}
          class="rounded border border-slate-700 bg-slate-800 px-2.5 py-1 text-slate-200 hover:bg-slate-700 disabled:opacity-50"
        >
          Toggle Terminal Audit
        </button>
        <button
          type="button"
          disabled={saving}
          onclick={() => toggleFlag('sql_enabled')}
          class="rounded border border-slate-700 bg-slate-800 px-2.5 py-1 text-slate-200 hover:bg-slate-700 disabled:opacity-50"
        >
          Toggle SQL Audit
        </button>
      {/if}
      <button
        type="button"
        onclick={loadAll}
        disabled={loading}
        class="rounded border border-slate-700 bg-slate-900 p-1.5 text-slate-300 hover:bg-slate-800"
        aria-label="Refresh audit trail"
      >
        <RefreshCw class="h-3.5 w-3.5" />
      </button>
    </div>
  </div>

  <div class="flex flex-wrap items-center gap-2 text-xs">
    <div class="inline-flex rounded-md border border-slate-700 bg-slate-900 p-0.5">
      <button
        type="button"
        onclick={() => {
          stream = 'config';
          selectedFile = '';
          void loadEntries();
        }}
        class={`rounded px-2.5 py-1 ${stream === 'config' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-slate-200'}`}
      >
        Config Stream
      </button>
      <button
        type="button"
        onclick={() => {
          stream = 'terminal';
          selectedFile = '';
          void loadEntries();
        }}
        class={`rounded px-2.5 py-1 ${stream === 'terminal' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-slate-200'}`}
      >
        Terminal Stream
      </button>
      <button
        type="button"
        onclick={() => {
          stream = 'sql';
          selectedFile = '';
          void loadEntries();
        }}
        class={`rounded px-2.5 py-1 ${stream === 'sql' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-slate-200'}`}
      >
        SQL Stream
      </button>
    </div>

    {#if stream === 'sql'}
      <label class="inline-flex items-center gap-1.5 text-slate-300">
        <input
          type="checkbox"
          bind:checked={sqlErrorsOnly}
          onchange={() => void loadEntries()}
          class="rounded border-slate-700 bg-slate-900"
        />
        Errors only
      </label>
    {/if}

    <select
      bind:value={selectedFile}
      onchange={() => void loadEntries()}
      aria-label="Audit segment file"
      class="px-2.5 py-1 text-xs"
    >
      <option value="">Latest segment</option>
      {#each streamFiles as f (f.name)}
        <option value={f.name}>{f.name} ({formatBytes(f.size_bytes)})</option>
      {/each}
    </select>
  </div>

  {#if stream === 'config'}
    <DataTable
      rows={configEntries}
      columns={configCols}
      rowKey={(e) => `${e.ts_utc}-${e.terminal_id}-${e.change_type}-${e.badge ?? ''}`}
      searchPlaceholder="Filter config audit by actor, terminal, badge, change..."
      exportName="seki-audit-config"
      emptyText="No config audit entries in this segment."
    />
  {:else if stream === 'terminal'}
    <DataTable
      rows={terminalEntries}
      columns={termCols}
      rowKey={(e) => `${e.ts_utc}-${e.terminal_id}-${e.seq}`}
      searchPlaceholder="Filter terminal audit by terminal, event, badge, code..."
      exportName="seki-audit-terminal"
      emptyText="No terminal audit entries in this segment."
    />
  {:else}
    <DataTable
      rows={sqlEntries}
      columns={sqlCols}
      rowKey={(e) => `${e.ts_utc}-${e.op}-${e.duration_ms}-${e.rows}`}
      searchPlaceholder="Filter SQL audit by operation, query, or error..."
      exportName="seki-audit-sql"
      emptyText="No SQL audit entries in this segment (enable SQL Audit to record queries)."
    />
  {/if}
</div>

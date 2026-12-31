<script lang="ts">
  import { RefreshCw } from '@lucide/svelte';
  import type {
    AccessGroupInfo,
    AuditBridgeEntry,
    AuditConfigEntry,
    AuditFileInfo,
    AuditSQLEntry,
    AuditStatus,
    AuditTerminalEntry,
    BadgeDirectoryEntry,
    DoorInfo,
    TableColumn,
    TerminalInfo
  } from '../../types';
  import { api } from '../api';
  import { evaluateTerminalAccessRule } from '../auditValidation';
  import { createGroupResolver } from '../companies';
  import { formatBytes, formatTimestamp } from '../format';
  import { t } from '../i18n.svelte';
  import { resolveTerminalColor } from '../terminalColor';
  import DataTable from './DataTable.svelte';
  import StatusBadge from './StatusBadge.svelte';

  interface Props {
    isAdmin: boolean;
    terminals?: TerminalInfo[];
    doors?: DoorInfo[];
    groups?: AccessGroupInfo[];
    badges?: BadgeDirectoryEntry[];
    onOpenTerminal?: (terminalId: string) => void;
    onOpenDoor?: (doorId: string) => void;
    onOpenBadge?: (badgeId: string) => void;
    onNotify: (tone: 'ok' | 'error', text: string) => void;
  }

  let {
    isAdmin,
    terminals = [],
    doors = [],
    groups = [],
    badges = [],
    onOpenTerminal,
    onOpenDoor,
    onOpenBadge,
    onNotify
  }: Props = $props();

  let status = $state<AuditStatus | null>(null);
  let files = $state<AuditFileInfo[]>([]);
  let stream = $state<'terminal' | 'bridge' | 'config' | 'sql'>('terminal');
  let selectedFile = $state('');
  let sqlErrorsOnly = $state(false);
  let bridgeErrorsOnly = $state(false);
  let configEntries = $state<AuditConfigEntry[]>([]);
  let terminalEntries = $state<AuditTerminalEntry[]>([]);
  let sqlEntries = $state<AuditSQLEntry[]>([]);
  let bridgeEntries = $state<AuditBridgeEntry[]>([]);
  let loading = $state(false);
  let saving = $state(false);

  function normalizeBadgeKey(raw?: string): string {
    const trimmed = (raw ?? '').trim();
    if (!trimmed) return '';
    return trimmed.replace(/^0+/, '') || '0';
  }

  function formatBadgePerson(b: BadgeDirectoryEntry): string {
    if (b.display_name && b.first_name) return `${b.display_name}, ${b.first_name}`;
    return b.display_name || b.first_name || b.ad_username || b.login_name || '';
  }

  const terminalById = $derived.by(() => {
    const m = new Map<string, TerminalInfo>();
    for (const t of terminals) m.set(t.terminal_id, t);
    return m;
  });

  const doorByAddr = $derived.by(() => {
    const m = new Map<string, DoorInfo>();
    for (const d of doors) {
      if (d.address) m.set(d.address, d);
    }
    return m;
  });

  const badgeByNorm = $derived.by(() => {
    const m = new Map<string, BadgeDirectoryEntry>();
    for (const b of badges) {
      const k = normalizeBadgeKey(b.badge_id);
      if (!k) continue;
      // Prefer active badge entries when duplicate numeric IDs exist.
      const prev = m.get(k);
      if (!prev || (!prev.active && b.active)) m.set(k, b);
    }
    return m;
  });

  const groupResolver = $derived(createGroupResolver(groups));
  const groupById = $derived.by(() => {
    const m = new Map<number, AccessGroupInfo>();
    for (const g of groups) m.set(g.id, g);
    return m;
  });

  function validateEntry(e: AuditTerminalEntry) {
    return evaluateTerminalAccessRule(e, {
      badgesLoaded: badges.length > 0,
      badge: e.badge ? badgeByNorm.get(normalizeBadgeKey(e.badge)) : undefined,
      door: doorByAddr.get(e.address),
      groupResolver,
      groupById,
      groupsLoaded: groups.length > 0
    });
  }

  function formatTerminalLabel(terminalId: string, fallbackName?: string): string {
    const name = fallbackName || terminalById.get(terminalId)?.name;
    return name ? `${name} (${terminalId})` : terminalId;
  }

  function formatDoorLabel(addr: string): string {
    if (!addr) return '-';
    const d = doorByAddr.get(addr);
    return d?.name ? `${d.name} (${addr})` : addr;
  }

  function resolveBadge(raw?: string): { label: string; targetId: string | null } {
    const cleaned = (raw ?? '').trim();
    if (!cleaned) return { label: '-', targetId: null };
    const matched = badgeByNorm.get(normalizeBadgeKey(cleaned));
    if (!matched) return { label: cleaned, targetId: cleaned };
    const person = formatBadgePerson(matched);
    return {
      label: person ? `${cleaned} — ${person}` : cleaned,
      targetId: matched.badge_id
    };
  }

  function describeTerminalCode(
    code?: string,
    raw?: string
  ): { text: string; tone: 'ok' | 'warn' | 'error' | 'info' | 'muted' } {
    const c = (code ?? '').trim();
    if (!c) return { text: '-', tone: 'muted' };
    switch (c) {
      case 'A0': {
        // In 30-byte DataEight frames ("<addr>0A01YYMMDDHHMM<err>..."), index 16 is ErrorByte ('0' = granted).
        const errByte = raw && raw.length > 16 ? raw[16] : '0';
        if (errByte && errByte !== '0') {
          return { text: `A0 — Access denied (err ${errByte})`, tone: 'error' };
        }
        return { text: 'A0 — Access granted', tone: 'ok' };
      }
      case 'a0':
        return { text: 'a0 — Access denied', tone: 'error' };
      case 'b0':
        return { text: 'b0 — Door opened / feedback', tone: 'info' };
      case 'B0':
        return { text: 'B0 — Time booking', tone: 'info' };
      case 'B1':
        return { text: 'B1 — Clock in (Kommen)', tone: 'ok' };
      case 'B2':
        return { text: 'B2 — Clock out (Gehen)', tone: 'info' };
      case 'B3':
        return { text: 'B3 — Business trip out', tone: 'info' };
      case 'B4':
        return { text: 'B4 — Business trip return', tone: 'info' };
      case 'B5':
        return { text: 'B5 — Break start', tone: 'muted' };
      case 'B6':
        return { text: 'B6 — Break end', tone: 'muted' };
      case 'BA':
        return { text: 'BA — Absence booking', tone: 'info' };
      case 'BB':
        return { text: 'BB — Balance / special booking', tone: 'info' };
      case 'SV':
        return { text: 'SV — Controller status / firmware', tone: 'muted' };
      case 'U8':
        return { text: 'U8 — Clock sync request', tone: 'muted' };
      case 'sa':
      case 'sb':
        return { text: `${c} — Door sensor / alarm status`, tone: 'warn' };
      case '>9':
        return { text: '>9 — Parameter commit ack', tone: 'muted' };
      default:
        return { text: c, tone: 'muted' };
    }
  }

  const configCols: TableColumn<AuditConfigEntry>[] = [
    {
      key: 'ts',
      label: 'Timestamp',
      mono: true,
      value: (e) => formatTimestamp(e.ts_utc),
      timestampValue: (e) => e.ts_utc,
      sortValue: (e) => e.ts_utc
    },
    {
      key: 'term',
      label: 'Terminal',
      value: (e) => formatTerminalLabel(e.terminal_id, e.terminal_name),
      swatch: (e) => resolveTerminalColor(e.terminal_id, terminalById),
      link: (e) => {
        if (!e.terminal_id || !onOpenTerminal) return null;
        const name = e.terminal_name || terminalById.get(e.terminal_id)?.name;
        return {
          label: name || e.terminal_id,
          secondary: name ? e.terminal_id : undefined,
          title: e.terminal_id,
          onClick: () => onOpenTerminal(e.terminal_id)
        };
      }
    },
    { key: 'actor', label: 'Actor', mono: true, value: (e) => e.actor || '-' },
    { key: 'type', label: 'Change', mono: true, value: (e) => e.change_type },
    {
      key: 'badge',
      label: 'Badge / User',
      value: (e) => resolveBadge(e.badge).label,
      link: (e) => {
        const b = resolveBadge(e.badge);
        return b.targetId && onOpenBadge ? { label: b.label, onClick: () => onOpenBadge(b.targetId!) } : null;
      }
    },
    { key: 'ack', label: 'Status', mono: true, value: (e) => e.ack_status },
    { key: 'details', label: 'Details', value: (e) => e.details || e.error || '-' }
  ];

  const termCols: TableColumn<AuditTerminalEntry>[] = [
    {
      key: 'ts',
      label: 'Timestamp',
      mono: true,
      value: (e) => formatTimestamp(e.ts_utc),
      timestampValue: (e) => e.ts_utc,
      sortValue: (e) => e.ts_utc
    },
    {
      key: 'door',
      label: 'Door',
      value: (e) => formatDoorLabel(e.address),
      link: (e) => {
        const d = doorByAddr.get(e.address);
        if (!d || !onOpenDoor) return null;
        return {
          label: d.name || e.address,
          secondary: d.name ? e.address : undefined,
          title: `Door ${d.door_id} (${e.address})`,
          onClick: () => onOpenDoor(d.door_id)
        };
      }
    },
    {
      key: 'term',
      label: 'Terminal',
      value: (e) => formatTerminalLabel(e.terminal_id),
      swatch: (e) => resolveTerminalColor(e.terminal_id, terminalById),
      link: (e) => {
        if (!e.terminal_id || !onOpenTerminal) return null;
        const name = terminalById.get(e.terminal_id)?.name;
        return {
          label: name || e.terminal_id,
          secondary: name ? e.terminal_id : undefined,
          title: e.terminal_id,
          onClick: () => onOpenTerminal(e.terminal_id)
        };
      }
    },
    {
      key: 'badge',
      label: 'Badge / User',
      value: (e) => resolveBadge(e.badge).label,
      link: (e) => {
        const b = resolveBadge(e.badge);
        return b.targetId && onOpenBadge ? { label: b.label, onClick: () => onOpenBadge(b.targetId!) } : null;
      }
    },
    {
      key: 'code',
      label: 'Code',
      value: (e) => describeTerminalCode(e.code, e.raw).text,
      badge: (e) => {
        const d = describeTerminalCode(e.code, e.raw);
        return e.code ? { tone: d.tone, label: d.text } : null;
      }
    },
    {
      key: 'valid',
      label: 'Valid',
      value: (e) => validateEntry(e).label,
      badge: (e) => {
        const v = validateEntry(e);
        return v.applicable ? { tone: v.tone, label: v.label } : null;
      }
    },
    { key: 'event', label: 'Event', mono: true, hiddenByDefault: true, value: (e) => e.event_type },
    { key: 'seq', label: 'Seq', mono: true, align: 'right', count: true, value: (e) => e.seq, sortValue: (e) => e.seq }
  ];

  const sqlCols: TableColumn<AuditSQLEntry>[] = [
    {
      key: 'ts',
      label: 'Timestamp',
      mono: true,
      value: (e) => formatTimestamp(e.ts_utc),
      timestampValue: (e) => e.ts_utc,
      sortValue: (e) => e.ts_utc
    },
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

  const bridgeCols: TableColumn<AuditBridgeEntry>[] = [
    {
      key: 'ts',
      label: 'Timestamp',
      mono: true,
      value: (e) => formatTimestamp(e.ts_utc),
      timestampValue: (e) => e.ts_utc,
      sortValue: (e) => e.ts_utc
    },
    { key: 'channel', label: 'Channel', mono: true, value: (e) => e.channel },
    { key: 'dir', label: 'Dir', mono: true, value: (e) => e.dir },
    { key: 'peer', label: 'Peer', mono: true, value: (e) => e.peer || '-' },
    { key: 'cmd', label: 'Command', mono: true, value: (e) => e.command },
    {
      key: 'status',
      label: 'Status',
      value: (e) => e.status,
      badge: (e) => {
        const st = e.status.toUpperCase();
        if (st === 'ACK' || st === 'OK') return { tone: 'ok', label: e.status };
        if (st === 'REJECTED' || st === 'NACK' || st === 'ERR' || e.error) return { tone: 'error', label: e.status };
        return { tone: 'info', label: e.status };
      }
    },
    {
      key: 'dur',
      label: 'Duration (ms)',
      mono: true,
      align: 'right',
      value: (e) => (e.duration_ms !== undefined ? e.duration_ms.toFixed(2) : '-'),
      sortValue: (e) => e.duration_ms ?? 0
    },
    { key: 'file', label: 'File', mono: true, value: (e) => e.file || '-' },
    {
      key: 'records',
      label: 'Records',
      mono: true,
      align: 'right',
      count: true,
      value: (e) => e.records ?? 0,
      sortValue: (e) => e.records ?? 0
    },
    { key: 'payload', label: 'Payload / Error', mono: true, value: (e) => e.error || e.payload || '-' }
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
      } else if (stream === 'bridge') {
        bridgeEntries = await api.auditBridgeEntries({
          file: selectedFile || undefined,
          limit: 250,
          errors_only: bridgeErrorsOnly
        });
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

  async function toggleFlag(field: 'config_enabled' | 'terminal_enabled' | 'sql_enabled' | 'bridge_enabled') {
    if (!status || !isAdmin) return;
    saving = true;
    try {
      const current =
        field === 'sql_enabled'
          ? Boolean(status.sql_enabled)
          : field === 'bridge_enabled'
            ? Boolean(status.bridge_enabled)
            : status[field];
      status = await api.setAuditConfig({ [field]: !current });
      const label =
        field === 'config_enabled'
          ? 'config'
          : field === 'terminal_enabled'
            ? 'terminal'
            : field === 'bridge_enabled'
              ? 'bridge'
              : 'SQL';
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
      <h1 class="text-base font-semibold text-slate-100">{t('audit.title')}</h1>
      <p class="text-xs text-slate-400">{t('audit.subtitle')}</p>
    </div>
    <div class="flex flex-wrap items-center gap-2 text-xs">
      {#if status}
        <StatusBadge tone={status.terminal_enabled ? 'ok' : 'muted'} label={`Terminal: ${status.terminal_enabled ? 'ON' : 'OFF'}`} />
        <StatusBadge tone={status.bridge_enabled ? 'ok' : 'muted'} label={`Bridge: ${status.bridge_enabled ? 'ON' : 'OFF'}`} />
        <StatusBadge tone={status.config_enabled ? 'ok' : 'muted'} label={`Config: ${status.config_enabled ? 'ON' : 'OFF'}`} />
        <StatusBadge tone={status.sql_enabled ? 'ok' : 'muted'} label={`SQL: ${status.sql_enabled ? 'ON' : 'OFF'}`} />
        <span class="font-mono text-[11px] text-slate-400">{formatBytes(status.current_bytes)} / {formatBytes(status.max_bytes)}</span>
      {/if}
      {#if isAdmin && status}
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
          onclick={() => toggleFlag('bridge_enabled')}
          class="rounded border border-slate-700 bg-slate-800 px-2.5 py-1 text-slate-200 hover:bg-slate-700 disabled:opacity-50"
        >
          Toggle Bridge Audit
        </button>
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
          stream = 'terminal';
          selectedFile = '';
          void loadEntries();
        }}
        class={`rounded px-2.5 py-1 ${stream === 'terminal' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-slate-200'}`}
      >
        {t('audit.stream.terminal')}
      </button>
      <button
        type="button"
        onclick={() => {
          stream = 'bridge';
          selectedFile = '';
          void loadEntries();
        }}
        class={`rounded px-2.5 py-1 ${stream === 'bridge' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-slate-200'}`}
      >
        {t('audit.stream.bridge')}
      </button>
      <button
        type="button"
        onclick={() => {
          stream = 'config';
          selectedFile = '';
          void loadEntries();
        }}
        class={`rounded px-2.5 py-1 ${stream === 'config' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-slate-200'}`}
      >
        {t('audit.stream.config')}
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
        {t('audit.stream.sql')}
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
    {:else if stream === 'bridge'}
      <label class="inline-flex items-center gap-1.5 text-slate-300">
        <input
          type="checkbox"
          bind:checked={bridgeErrorsOnly}
          onchange={() => void loadEntries()}
          class="rounded border-slate-700 bg-slate-900"
        />
        Errors / NACKs only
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
      autoScrollBottom
    />
  {:else if stream === 'terminal'}
    <DataTable
      rows={terminalEntries}
      columns={termCols}
      rowKey={(e) => `${e.ts_utc}-${e.terminal_id}-${e.seq}`}
      searchPlaceholder="Filter terminal audit by terminal, event, badge, code..."
      exportName="seki-audit-terminal"
      emptyText="No terminal audit entries in this segment."
      autoScrollBottom
    />
  {:else if stream === 'bridge'}
    <DataTable
      rows={bridgeEntries}
      columns={bridgeCols}
      rowKey={(e) => `${e.ts_utc}-${e.channel}-${e.dir}-${e.command}-${e.status}-${e.peer ?? ''}-${e.file ?? ''}`}
      searchPlaceholder="Filter bridge audit by channel (helper_xml, booking_push, file_parse), command, file, peer..."
      exportName="seki-audit-bridge"
      emptyText="No LegacyBridge audit entries in this segment (enable Bridge Audit to record Helper XML, booking pushes, and file parses)."
      autoScrollBottom
    />
  {:else}
    <DataTable
      rows={sqlEntries}
      columns={sqlCols}
      rowKey={(e) => `${e.ts_utc}-${e.op}-${e.duration_ms}-${e.rows}`}
      searchPlaceholder="Filter SQL audit by operation, query, or error..."
      exportName="seki-audit-sql"
      emptyText="No SQL audit entries in this segment (enable SQL Audit to record queries)."
      autoScrollBottom
    />
  {/if}
</div>

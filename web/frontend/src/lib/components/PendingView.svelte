<script lang="ts">
  import { BookmarkCheck, CheckCircle2, Copy, RefreshCw, ShieldAlert, XCircle } from '@lucide/svelte';
  import type { PendingChange, PendingStatus, TableColumn, TerminalInfo, TerminalMode } from '../../types';
  import { api } from '../api';
  import { formatTimestamp } from '../format';
  import { t } from '../i18n.svelte';
  import { resolveTerminalColor } from '../terminalColor';
  import ConfirmModal from './ConfirmModal.svelte';
  import DataTable from './DataTable.svelte';
  import DetailPane from './DetailPane.svelte';
  import StatusBadge from './StatusBadge.svelte';
  import TerminalSwatch from './TerminalSwatch.svelte';

  interface Props {
    isAdmin: boolean;
    isOperator?: boolean;
    terminalMode: TerminalMode;
    terminals?: TerminalInfo[];
    selectedId?: string | null;
    onSelect?: (id: string) => void;
    onOpenTerminal?: (terminalId: string) => void;
    onChanged: () => void;
    onNotify: (tone: 'ok' | 'warn' | 'error', text: string) => void;
  }

  let {
    isAdmin,
    isOperator = false,
    terminalMode,
    terminals = [],
    selectedId = null,
    onSelect,
    onOpenTerminal,
    onChanged,
    onNotify
  }: Props = $props();

  const canOperate = $derived(isOperator || isAdmin);

  const terminalById = $derived(new Map(terminals.map((t) => [t.terminal_id, t])));

  let changes = $state<PendingChange[]>([]);
  let statusFilter = $state<string>('');
  let loading = $state(false);
  let activeId = $state<string | null>(null);
  let note = $state('');
  let modalAction = $state<'approve' | 'baseline' | 'reject' | null>(null);
  let busyAction = $state(false);

  $effect(() => {
    if (selectedId) activeId = selectedId;
  });

  const selected = $derived(changes.find((c) => c.id === activeId) ?? changes[0] ?? null);
  const pendingCount = $derived(changes.filter((c) => c.status === 'pending').length);

  function statusTone(st: PendingStatus): 'ok' | 'warn' | 'error' | 'info' | 'muted' {
    switch (st) {
      case 'pending':
        return 'warn';
      case 'applying':
        return 'info';
      case 'applied':
        return 'ok';
      case 'baselined':
        return 'info';
      case 'failed':
        return 'error';
      case 'rejected':
        return 'muted';
    }
  }

  function categoryTone(cat?: string): 'ok' | 'warn' | 'error' | 'info' | 'muted' {
    switch (cat) {
      case 'access':
      case 'parameter':
        return 'warn';
      case 'balance-only':
      case 'clock':
      case 'dst':
        return 'info';
      case 'reset':
        return 'error';
      default:
        return 'muted';
    }
  }

  const columns = $derived<TableColumn<PendingChange>[]>([
    { key: 'id', label: t('pending.col.id'), mono: true, value: (c) => c.id },
    {
      key: 'status',
      label: t('common.status'),
      value: (c) => c.status,
      badge: (c) => ({ tone: statusTone(c.status), label: c.status })
    },
    {
      key: 'category',
      label: t('pending.col.category'),
      value: (c) => c.diff?.category || c.kind,
      badge: (c) =>
        c.diff?.category ? { tone: categoryTone(c.diff.category), label: c.diff.category } : null
    },
    { key: 'created', label: t('pending.col.created'), mono: true, value: (c) => formatTimestamp(c.created_at) },
    { key: 'source', label: t('pending.col.source'), mono: true, value: (c) => c.source },
    { key: 'kind', label: t('pending.col.kind'), mono: true, value: (c) => c.kind },
    {
      key: 'targets',
      label: t('pending.col.targets'),
      mono: true,
      align: 'right',
      count: true,
      value: (c) => c.batches?.length ?? 0,
      sortValue: (c) => c.batches?.length ?? 0
    },
    {
      key: 'records',
      label: t('pending.col.records'),
      mono: true,
      align: 'right',
      count: true,
      value: (c) => c.record_count,
      sortValue: (c) => c.record_count
    },
    { key: 'summary', label: t('pending.col.summary'), value: (c) => c.summary },
    { key: 'decided_by', label: t('pending.col.decidedBy'), mono: true, hiddenByDefault: true, value: (c) => c.decided_by || '-' }
  ]);

  async function loadChanges() {
    loading = true;
    try {
      changes = await api.pendingChanges(statusFilter || undefined);
    } catch (err) {
      onNotify('error', err instanceof Error ? err.message : 'Failed to load pending changes');
    } finally {
      loading = false;
    }
  }

  function handleSelect(c: PendingChange) {
    activeId = c.id;
    note = '';
    onSelect?.(c.id);
  }

  function formatRawText(ch: PendingChange): string {
    const lines: string[] = [];
    for (const b of ch.batches ?? []) {
      const label = b.terminal_name ? `${b.address} (${b.terminal_id ?? ''} / ${b.terminal_name})` : b.address;
      lines.push(`# Target ${label} (${b.records.length} records)`);
      lines.push(...b.records);
      lines.push('');
    }
    return lines.join('\n').trim();
  }

  async function copyRaw(ch: PendingChange) {
    try {
      await navigator.clipboard.writeText(formatRawText(ch));
      onNotify('ok', `Copied ${ch.record_count} raw record(s) from ${ch.id}.`);
    } catch {
      onNotify('error', 'Clipboard copy failed.');
    }
  }

  async function executeDecision() {
    if (!selected || !modalAction) return;
    busyAction = true;
    const id = selected.id;
    const action = modalAction;
    try {
      if (action === 'approve') {
        const res = await api.approvePendingChange(id, note);
        onNotify('ok', `Approved & transmitted ${res.id} (${res.record_count} records).`);
      } else if (action === 'baseline') {
        const res = await api.acceptPendingBaseline(id, note);
        onNotify('ok', `Saved ${res.id} as terminal baseline (no packets sent).`);
      } else {
        const res = await api.rejectPendingChange(id, note);
        onNotify('warn', `Rejected & discarded ${res.id}.`);
      }
      modalAction = null;
      note = '';
      await loadChanges();
      onChanged();
    } catch (err) {
      onNotify('error', err instanceof Error ? err.message : `Failed to ${action} ${id}`);
    } finally {
      busyAction = false;
    }
  }

  $effect(() => {
    void loadChanges();
  });
</script>

<div class="flex min-h-0 flex-1 flex-col gap-3 p-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div>
      <h1 class="text-base font-semibold text-slate-100">{t('pending.title')}</h1>
      <p class="text-xs text-slate-400">{t('pending.subtitle')}</p>
    </div>
    <div class="flex items-center gap-2 text-xs">
      <StatusBadge
        tone={terminalMode === 'active' ? 'ok' : terminalMode === 'manual-confirm' ? 'info' : 'warn'}
        label={`Mode: ${terminalMode}`}
      />
      <StatusBadge tone={pendingCount > 0 ? 'warn' : 'muted'} label={t('pending.count', { count: pendingCount })} />
      <select
        bind:value={statusFilter}
        onchange={() => void loadChanges()}
        aria-label="Filter by status"
        class="px-2.5 py-1 text-xs"
      >
        <option value="">{t('pending.filter.all')}</option>
        <option value="pending">{t('pending.filter.pending')}</option>
        <option value="applied">{t('pending.filter.applied')}</option>
        <option value="baselined">{t('pending.filter.baselined')}</option>
        <option value="rejected">{t('pending.filter.rejected')}</option>
        <option value="failed">{t('pending.filter.failed')}</option>
      </select>
      <button
        type="button"
        onclick={loadChanges}
        disabled={loading}
        class="rounded border border-slate-700 bg-slate-900 p-1.5 text-slate-300 hover:bg-slate-800"
        aria-label={t('common.refresh')}
      >
        <RefreshCw class="h-3.5 w-3.5" />
      </button>
    </div>
  </div>

  <div class="flex min-h-0 flex-1 gap-0 overflow-hidden">
    <div class="flex min-h-0 min-w-0 flex-1 flex-col">
      <DataTable
        rows={changes}
        {columns}
        rowKey={(c) => c.id}
        selectedKey={selected?.id ?? null}
        onSelect={handleSelect}
        searchPlaceholder={t('table.search')}
        exportName="seki-pending-changes"
        emptyText={t('pending.empty')}
      />
    </div>

    {#if selected}
      <DetailPane defaultWidth={580} storageKey="sekiweb.pendingDetailWidth">
        <div class="flex h-full flex-col gap-3 overflow-y-auto p-4 text-xs">
          <div class="flex items-start justify-between gap-2 border-b border-slate-800 pb-3">
            <div class="min-w-0">
              <div class="flex items-center gap-2">
                <span class="font-mono text-sm font-semibold text-slate-100">{selected.id}</span>
                <StatusBadge tone={statusTone(selected.status)} label={selected.status} />
              </div>
              <p class="mt-1 text-slate-300">{selected.summary}</p>
            </div>
            <button
              type="button"
              onclick={() => void copyRaw(selected)}
              class="inline-flex shrink-0 items-center gap-1 rounded border border-slate-700 bg-slate-800 px-2 py-1 text-[11px] text-slate-200 hover:bg-slate-700"
            >
              <Copy class="h-3 w-3" /> {t('common.copyRaw')}
            </button>
          </div>

          <dl class="grid grid-cols-2 gap-x-3 gap-y-1.5 rounded-lg border border-slate-800 bg-slate-900/60 p-3">
            <dt class="text-slate-500">Created</dt>
            <dd class="font-mono text-slate-200">{formatTimestamp(selected.created_at)}</dd>
            <dt class="text-slate-500">Source / Kind</dt>
            <dd class="font-mono text-slate-200">{selected.source} / {selected.kind}</dd>
            <dt class="text-slate-500">Records / Targets</dt>
            <dd class="font-mono text-slate-200">
              {selected.record_count} across {selected.batches?.length ?? 0} target(s)
              {#if (selected.wave_count ?? 1) > 1}
                <span class="ml-1 text-slate-400">({selected.wave_count} waves coalesced)</span>
              {/if}
            </dd>
            {#if selected.decided_at}
              <dt class="text-slate-500">Decided</dt>
              <dd class="font-mono text-slate-200">{formatTimestamp(selected.decided_at)} by {selected.decided_by || '-'}</dd>
            {/if}
            {#if selected.decision_note}
              <dt class="text-slate-500">Operator Note</dt>
              <dd class="text-slate-200">{selected.decision_note}</dd>
            {/if}
            {#if selected.error}
              <dt class="text-rose-400">Error</dt>
              <dd class="font-mono text-rose-300">{selected.error}</dd>
            {/if}
          </dl>

          {#if selected.diff}
            <div data-testid="pending-diff-card" class="space-y-2 rounded-lg border border-slate-800 bg-slate-900/60 p-3">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <span class="text-[11px] font-semibold uppercase tracking-wider text-slate-400">{t('pending.diffTitle')}</span>
                <div class="flex flex-wrap items-center gap-1.5">
                  {#if selected.diff.category}
                    <StatusBadge tone={categoryTone(selected.diff.category)} label={selected.diff.category} />
                  {/if}
                  {#if selected.diff.initial_baseline}
                    <StatusBadge tone="info" label="initial baseline" />
                  {/if}
                  {#if selected.diff.delta_only}
                    <StatusBadge tone="ok" label="delta-only send" />
                  {/if}
                </div>
              </div>
              <div class="flex flex-wrap gap-2 font-mono text-[11px]">
                {#if selected.diff.added}<span class="rounded bg-emerald-500/15 px-1.5 py-0.5 text-emerald-300">+{selected.diff.added} added</span>{/if}
                {#if selected.diff.modified}<span class="rounded bg-amber-500/15 px-1.5 py-0.5 text-amber-300">~{selected.diff.modified} modified</span>{/if}
                {#if selected.diff.revoked}<span class="rounded bg-rose-500/15 px-1.5 py-0.5 text-rose-300">-{selected.diff.revoked} revoked</span>{/if}
                {#if selected.diff.balance_only}<span class="rounded bg-sky-500/15 px-1.5 py-0.5 text-sky-300">~{selected.diff.balance_only} balance-only</span>{/if}
                {#if selected.diff.unchanged}<span class="rounded bg-slate-800 px-1.5 py-0.5 text-slate-400">{selected.diff.unchanged} unchanged skipped</span>{/if}
                {#if selected.diff.dropped_unconfigured}<span class="rounded bg-slate-800 px-1.5 py-0.5 text-slate-500">{selected.diff.dropped_unconfigured} unconfigured dropped</span>{/if}
              </div>
              {#if selected.diff.details}
                <p class="font-mono text-[11px] text-slate-300">{selected.diff.details}</p>
              {/if}
            </div>
          {/if}

          {#if selected.status === 'pending' && canOperate}
            <div class="space-y-2 rounded-lg border border-slate-800 bg-slate-900/70 p-3">
              {#if terminalMode === 'read-only'}
                <div class="flex items-center gap-2 rounded border border-amber-500/30 bg-amber-500/10 px-2.5 py-2 text-amber-300">
                  <ShieldAlert class="h-4 w-4 shrink-0" />
                  Switch mode from read-only to manual-confirm or active before approving changes.
                </div>
              {/if}
              <label class="block space-y-1">
                <span class="text-[11px] text-slate-400">Verification / audit note (optional)</span>
                <input
                  type="text"
                  bind:value={note}
                  placeholder="e.g. Verified badge 12345 change before cutover"
                  class="w-full px-2.5 py-1.5 text-xs"
                />
              </label>
              <div class="flex items-center gap-2 pt-1">
                <button
                  type="button"
                  disabled={terminalMode === 'read-only'}
                  onclick={() => (modalAction = 'approve')}
                  class="inline-flex flex-1 items-center justify-center gap-1.5 rounded bg-emerald-600 px-3 py-1.5 font-medium text-white hover:bg-emerald-500 disabled:opacity-40"
                >
                  <CheckCircle2 class="h-3.5 w-3.5" /> {t('pending.approve')}
                </button>
                <button
                  type="button"
                  onclick={() => (modalAction = 'baseline')}
                  title="Record these values as already present on hardware without transmitting any UDP packets"
                  class="inline-flex flex-1 items-center justify-center gap-1.5 rounded border border-sky-500/40 bg-sky-950/60 px-3 py-1.5 font-medium text-sky-200 hover:bg-sky-900/70"
                >
                  <BookmarkCheck class="h-3.5 w-3.5" /> {t('pending.acceptBaseline')}
                </button>
                <button
                  type="button"
                  onclick={() => (modalAction = 'reject')}
                  class="inline-flex flex-1 items-center justify-center gap-1.5 rounded border border-rose-500/40 bg-rose-950/60 px-3 py-1.5 font-medium text-rose-200 hover:bg-rose-900/70"
                >
                  <XCircle class="h-3.5 w-3.5" /> {t('pending.reject')}
                </button>
              </div>
            </div>
          {/if}

          <div class="space-y-2">
            <div class="text-[11px] font-semibold uppercase tracking-wider text-slate-400">
              Exact Raw Wire Records ({selected.record_count})
            </div>
            {#each selected.batches ?? [] as batch (batch.address)}
              <div class="rounded-lg border border-slate-800 bg-slate-950/80">
                <div class="flex items-center justify-between border-b border-slate-800/80 px-3 py-1.5">
                  <div class="flex items-center gap-2">
                    <span class="font-mono font-semibold text-sky-300">{batch.address}</span>
                    {#if batch.terminal_name || batch.terminal_id}
                      {#if onOpenTerminal && batch.terminal_id}
                        <button
                          type="button"
                          onclick={() => onOpenTerminal(batch.terminal_id!)}
                          class="inline-flex items-center gap-1.5 text-slate-300 underline decoration-slate-600 hover:text-sky-300"
                        >
                          <TerminalSwatch color={resolveTerminalColor(batch.terminal_id, terminalById)} />
                          <span>{batch.terminal_name || batch.terminal_id}</span>
                        </button>
                      {:else}
                        <span class="inline-flex items-center gap-1.5 text-slate-400">
                          <TerminalSwatch color={resolveTerminalColor(batch.terminal_id, terminalById)} />
                          <span>{batch.terminal_name || batch.terminal_id}</span>
                        </span>
                      {/if}
                    {/if}
                  </div>
                  <span class="font-mono text-[11px] text-slate-500">{batch.records.length} line(s)</span>
                </div>
                <pre class="max-h-72 overflow-auto p-3 font-mono text-[11px] leading-relaxed text-slate-200">{batch.records.join('\n')}</pre>
              </div>
            {/each}
          </div>
        </div>
      </DetailPane>
    {/if}
  </div>
</div>

<ConfirmModal
  open={modalAction !== null && selected !== null}
  title={modalAction === 'approve'
    ? `Transmit ${selected?.id ?? ''} to hardware?`
    : modalAction === 'baseline'
      ? `Accept ${selected?.id ?? ''} as baseline?`
      : `Reject ${selected?.id ?? ''}?`}
  message={modalAction === 'approve'
    ? `This will immediately transmit ${selected?.record_count ?? 0} raw TermProto record(s) across ${selected?.batches?.length ?? 0} target address(es): ${selected?.summary ?? ''}`
    : modalAction === 'baseline'
      ? `This will record ${selected?.id ?? ''} into the persistent terminal baseline WITHOUT sending any UDP packets, so future identical dumps are auto-skipped.`
      : `This will discard ${selected?.id ?? ''} without sending anything to physical terminals.`}
  confirmLabel={modalAction === 'approve' ? 'Approve & Send' : modalAction === 'baseline' ? 'Save Baseline' : 'Reject Change'}
  danger={modalAction === 'reject'}
  busy={busyAction}
  onConfirm={executeDecision}
  onCancel={() => (modalAction = null)}
/>

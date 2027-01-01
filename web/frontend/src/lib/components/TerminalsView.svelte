<script lang="ts">
  import { Pencil, Plus, RefreshCw, RotateCcw, Trash2, Zap } from '@lucide/svelte';
  import type { DoorInfo, ProbeOptions, TableColumn, TerminalConfigInput, TerminalInfo, TerminalProbeResult } from '../../types';
  import { api } from '../api';
  import { formatTimestamp } from '../format';
  import { t } from '../i18n.svelte';
  import { resolveTerminalColor } from '../terminalColor';
  import { formatDoorLabel } from '../topology';
  import ConfirmModal from './ConfirmModal.svelte';
  import DataTable from './DataTable.svelte';
  import DetailPane from './DetailPane.svelte';
  import MultiFilterPicker from './MultiFilterPicker.svelte';
  import StatusBadge from './StatusBadge.svelte';
  import TerminalSwatch from './TerminalSwatch.svelte';
  import TerminalModal from './modals/TerminalModal.svelte';

  interface Props {
    terminals: TerminalInfo[];
    doors?: DoorInfo[];
    selectedId: string | null;
    isAdmin: boolean;
    isOperator?: boolean;
    onSelect: (id: string) => void;
    onOpenDoor?: (doorId: string) => void;
    onOpenDoorsForTerminal?: (terminalLabel: string) => void;
    onProbe: (id?: string, opts?: ProbeOptions) => Promise<TerminalProbeResult[]>;
    onReset: (id: string) => Promise<void>;
    onRefresh: () => void;
    onNotify?: (tone: 'ok' | 'error', text: string) => void;
  }

  let {
    terminals,
    doors = [],
    selectedId,
    isAdmin,
    isOperator = false,
    onSelect,
    onOpenDoor,
    onOpenDoorsForTerminal,
    onProbe,
    onReset,
    onRefresh,
    onNotify
  }: Props = $props();

  let busyProbe = $state(false);
  let busyReset = $state(false);
  let busyMutate = $state(false);
  let resetModalOpen = $state(false);
  let deleteModalOpen = $state(false);
  let modalOpen = $state(false);
  let editingTerminal = $state<TerminalInfo | null>(null);
  let lastProbes = $state<Record<string, TerminalProbeResult>>({});
  let colFilters = $state<Record<string, string[]>>({});

  const selected = $derived(terminals.find((t) => t.terminal_id === selectedId) ?? terminals[0] ?? null);
  const selectedProbe = $derived(selected ? lastProbes[selected.terminal_id] : undefined);

  const doorsByTerminal = $derived.by(() => {
    const map = new Map<string, DoorInfo[]>();
    for (const d of doors) {
      const key = d.controller_id || '';
      if (!key) continue;
      const list = map.get(key) ?? [];
      list.push(d);
      map.set(key, list);
    }
    return map;
  });

  const doorOptions = $derived(
    [...doors]
      .sort((a, b) => (a.name || a.door_id).localeCompare(b.name || b.door_id))
      .map((d) => ({ value: formatDoorLabel(d), label: d.name || d.address, meta: d.door_id }))
  );

  const selectedDoorFilters = $derived(colFilters.total_doors ?? []);

  function setDoorFilter(next: string[]) {
    if (next.length === 0) {
      const copy = { ...colFilters };
      delete copy.total_doors;
      colFilters = copy;
    } else {
      colFilters = { ...colFilters, total_doors: next };
    }
  }

  const selectedDoors = $derived(selected ? (doorsByTerminal.get(selected.terminal_id) ?? []) : []);

  function doorCountsFor(t: TerminalInfo): { active: number; total: number } {
    const list = doorsByTerminal.get(t.terminal_id) ?? [];
    let active = 0;
    for (const d of list) {
      if (d.active) active += 1;
    }
    return { active, total: list.length };
  }

  const columns = $derived<TableColumn<TerminalInfo>[]>([
    { key: 'name', label: t('common.name'), value: (row) => row.name || '-', swatch: (row) => resolveTerminalColor(row) },
    { key: 'ip', label: t('terminals.col.ip'), mono: true, value: (row) => `${row.ip}:${row.port}` },
    { key: 'model', label: t('terminals.col.model'), value: (row) => row.model || '-' },
    {
      key: 'active_doors',
      label: t('terminals.col.activeDoors'),
      mono: true,
      align: 'right',
      count: true,
      value: (row) => doorCountsFor(row).active,
      filterValues: (row) => (doorsByTerminal.get(row.terminal_id) ?? []).filter((d) => d.active).map(formatDoorLabel),
      sortValue: (row) => doorCountsFor(row).active,
      link: (row) => {
        const c = doorCountsFor(row);
        if (c.active === 0 || !onOpenDoorsForTerminal) return null;
        const label = row.name || row.terminal_id;
        return {
          label: String(c.active),
          title: `Show doors for ${label}`,
          onClick: () => onOpenDoorsForTerminal(label)
        };
      }
    },
    {
      key: 'total_doors',
      label: t('terminals.col.totalDoors'),
      mono: true,
      align: 'right',
      count: true,
      value: (row) => doorCountsFor(row).total,
      filterValues: (row) => (doorsByTerminal.get(row.terminal_id) ?? []).map(formatDoorLabel),
      sortValue: (row) => doorCountsFor(row).total,
      link: (row) => {
        const c = doorCountsFor(row);
        if (c.total === 0 || !onOpenDoorsForTerminal) return null;
        const label = row.name || row.terminal_id;
        return {
          label: String(c.total),
          title: `Show doors for ${label}`,
          onClick: () => onOpenDoorsForTerminal(label)
        };
      }
    },
    {
      key: 'status',
      label: t('common.status'),
      value: (row) => (row.disabled ? 'disabled' : row.online ? 'online' : 'offline'),
      badge: (row) =>
        row.disabled
          ? { tone: 'muted', label: 'Disabled' }
          : row.online
            ? { tone: 'ok', label: 'Online' }
            : { tone: 'error', label: 'Offline' }
    },
    { key: 'id', label: 'ID', mono: true, value: (row) => row.terminal_id },
    { key: 'addr', label: 'Addr', mono: true, value: (row) => row.address },
    { key: 'rtt', label: 'ACK RTT', mono: true, align: 'right', value: (row) => (row.last_ack_rtt_ms ? `${row.last_ack_rtt_ms} ms` : '-'), sortValue: (row) => row.last_ack_rtt_ms ?? -1 },
    { key: 'rx', label: 'RX', mono: true, align: 'right', count: true, value: (row) => row.packets_in, sortValue: (row) => row.packets_in },
    { key: 'tx', label: 'TX', mono: true, align: 'right', count: true, value: (row) => row.packets_out, sortValue: (row) => row.packets_out },
    { key: 'last_seen', label: t('terminals.col.lastSeen'), mono: true, value: (row) => formatTimestamp(row.last_seen) }
  ]);

  async function runProbe(id?: string, opts?: ProbeOptions) {
    busyProbe = true;
    try {
      const results = await onProbe(id, opts);
      const next = { ...lastProbes };
      for (const r of results) next[r.terminal_id] = r;
      lastProbes = next;
    } finally {
      busyProbe = false;
    }
  }

  async function confirmReset() {
    if (!selected) return;
    busyReset = true;
    try {
      await onReset(selected.terminal_id);
      resetModalOpen = false;
    } finally {
      busyReset = false;
    }
  }

  async function saveTerminal(input: TerminalConfigInput, editId: string | null) {
    busyMutate = true;
    try {
      if (editId) {
        await api.updateTerminal(editId, input);
        onNotify?.('ok', `Terminal ${editId} updated and reloaded.`);
      } else {
        await api.createTerminal(input);
        onNotify?.('ok', `Terminal ${input.name || input.ip} created and reloaded.`);
      }
      modalOpen = false;
      onRefresh();
    } catch (err) {
      onNotify?.('error', err instanceof Error ? err.message : 'Failed to save terminal');
    } finally {
      busyMutate = false;
    }
  }

  async function confirmDelete() {
    if (!selected) return;
    busyMutate = true;
    try {
      await api.deleteTerminal(selected.terminal_id);
      onNotify?.('ok', `Terminal ${selected.terminal_id} deleted.`);
      deleteModalOpen = false;
      onRefresh();
    } catch (err) {
      onNotify?.('error', err instanceof Error ? err.message : 'Failed to delete terminal');
    } finally {
      busyMutate = false;
    }
  }
</script>

<div class="flex min-h-0 flex-1 flex-col gap-3 p-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div>
      <h1 class="text-base font-semibold text-slate-100">{t('terminals.title')}</h1>
      <p class="text-xs text-slate-400">{t('terminals.subtitle')}</p>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      {#if doorOptions.length > 0}
        <MultiFilterPicker
          label="Doors"
          placeholder="Filter terminals by controlled door..."
          options={doorOptions}
          selected={selectedDoorFilters}
          onChange={setDoorFilter}
          testId="terminals-door-filter-btn"
        />
      {/if}
      {#if isAdmin}
        <button
          type="button"
          onclick={() => {
            editingTerminal = null;
            modalOpen = true;
          }}
          data-testid="add-terminal-btn"
          class="inline-flex items-center gap-1.5 rounded-md bg-sky-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-sky-500"
        >
          <Plus class="h-3.5 w-3.5" /> {t('terminals.add')}
        </button>
      {/if}
      <button
        type="button"
        onclick={() => runProbe()}
        disabled={busyProbe}
        class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-medium text-slate-100 hover:bg-slate-700 disabled:opacity-50"
      >
        <Zap class="h-3.5 w-3.5 text-sky-400" />
        {busyProbe ? t('dashboard.probing') : t('terminals.probeAll')}
      </button>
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

  <div class="flex min-h-0 flex-1 gap-1">
    <DataTable
      rows={terminals}
      {columns}
      rowKey={(row) => row.terminal_id}
      selectedKey={selected?.terminal_id ?? null}
      onSelect={(row) => onSelect(row.terminal_id)}
      bind:colFilters
      searchPlaceholder={t('terminals.search')}
      exportName="seki-terminals"
      emptyText={t('terminals.empty')}
    />

    {#if selected}
      <DetailPane defaultWidth={510}>
        <div class="flex items-start justify-between gap-2 border-b border-slate-800 pb-3">
          <div>
            <div class="font-mono text-sm font-semibold text-slate-100">{selected.terminal_id} · {selected.address}</div>
            <div class="inline-flex items-center gap-1.5 text-slate-400">
              <TerminalSwatch color={resolveTerminalColor(selected)} />
              <span>{selected.name || 'Unnamed terminal'}</span>
            </div>
          </div>
          <StatusBadge
            tone={selected.disabled ? 'muted' : selected.online ? 'ok' : 'error'}
            label={selected.disabled ? 'Disabled' : selected.online ? 'Online' : 'Offline'}
            dot
          />
        </div>

        <div class="mt-3 flex flex-wrap gap-2">
          <button
            type="button"
            onclick={() => runProbe(selected.terminal_id, { icmp: true, t8: true })}
            disabled={busyProbe}
            title="Send ICMP echo ping + non-destructive TermProto T8 probe"
            class="flex flex-1 items-center justify-center gap-1.5 rounded border border-slate-700 bg-slate-800 px-2.5 py-1.5 text-xs font-medium text-slate-100 hover:bg-slate-700 disabled:opacity-50"
          >
            <Zap class="h-3.5 w-3.5 text-sky-400" /> Probe
          </button>
          <button
            type="button"
            onclick={() => runProbe(selected.terminal_id, { icmp: true, t8: false })}
            disabled={busyProbe}
            title="Send IPv4 ICMP echo ping only (refreshes L2/ARP; safe in read-only mode)"
            class="inline-flex items-center justify-center rounded border border-slate-700 bg-slate-800 px-2.5 py-1.5 font-mono text-[11px] text-slate-200 hover:bg-slate-700 disabled:opacity-50"
          >
            ICMP
          </button>
          <button
            type="button"
            onclick={() => runProbe(selected.terminal_id, { icmp: false, t8: true })}
            disabled={busyProbe}
            title="Send non-destructive TermProto T8 probe only"
            class="inline-flex items-center justify-center rounded border border-slate-700 bg-slate-800 px-2.5 py-1.5 font-mono text-[11px] text-slate-200 hover:bg-slate-700 disabled:opacity-50"
          >
            T8
          </button>
          {#if isAdmin}
            <button
              type="button"
              onclick={() => {
                editingTerminal = selected;
                modalOpen = true;
              }}
              data-testid="edit-terminal-btn"
              class="inline-flex items-center justify-center gap-1 rounded border border-slate-700 bg-slate-800 px-2.5 py-1.5 text-xs text-slate-200 hover:bg-slate-700"
              aria-label="Edit terminal"
            >
              <Pencil class="h-3.5 w-3.5" /> Edit
            </button>
          {/if}
          {#if isOperator || isAdmin}
            <button
              type="button"
              onclick={() => (resetModalOpen = true)}
              disabled={selected.disabled}
              data-testid="reset-terminal-btn"
              class="flex flex-1 items-center justify-center gap-1.5 rounded border border-amber-500/40 bg-amber-500/10 px-2.5 py-1.5 text-xs font-medium text-amber-300 hover:bg-amber-500/20 disabled:opacity-40"
            >
              <RotateCcw class="h-3.5 w-3.5" /> Reset
            </button>
          {/if}
          {#if isAdmin}
            <button
              type="button"
              onclick={() => (deleteModalOpen = true)}
              data-testid="delete-terminal-btn"
              class="inline-flex items-center justify-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2.5 py-1.5 text-xs text-rose-300 hover:bg-rose-500/20"
              aria-label="Delete terminal"
            >
              <Trash2 class="h-3.5 w-3.5" />
            </button>
          {/if}
        </div>

        {#if selectedProbe}
          <div class="mt-3 rounded border border-slate-700 bg-slate-950/70 p-2.5 font-mono text-[11px]">
            <div class="flex justify-between">
              <span class="text-slate-400">Last Probe</span>
              <span class={selectedProbe.reachable ? 'text-emerald-400' : 'text-rose-400'}>
                {selectedProbe.reachable ? `OK (${selectedProbe.latency_ms.toFixed(1)} ms)` : selectedProbe.error || 'Unreachable'}
              </span>
            </div>
            {#if selectedProbe.icmp_reachable !== undefined}
              <div class="mt-1 flex justify-between">
                <span class="text-slate-400">ICMP Ping</span>
                <span class={selectedProbe.icmp_reachable ? 'text-emerald-400' : 'text-rose-400'}>
                  {selectedProbe.icmp_reachable
                    ? `OK (${(selectedProbe.icmp_latency_ms ?? 0).toFixed(1)} ms)`
                    : selectedProbe.icmp_error || 'No reply'}
                </span>
              </div>
            {/if}
            {#if selectedProbe.program_number}
              <div class="mt-1 flex justify-between">
                <span class="text-slate-400">Program</span>
                <span class="text-slate-200">{selectedProbe.program_number}</span>
              </div>
            {/if}
          </div>
        {/if}

        <dl class="mt-4 space-y-2 border-t border-slate-800 pt-3">
          <div class="text-[10px] font-semibold uppercase tracking-wider text-slate-500">Wire Configuration</div>
          <div class="flex justify-between">
            <dt class="text-slate-400">Doors (Active / Total)</dt>
            <dd class="font-mono tabular-nums text-slate-200">
              {#if doorCountsFor(selected).total === 0}
                <span class="text-slate-500">-</span>
              {:else if onOpenDoorsForTerminal}
                <button
                  type="button"
                  onclick={() => onOpenDoorsForTerminal(selected.name || selected.terminal_id)}
                  class="text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
                >
                  {doorCountsFor(selected).active} / {doorCountsFor(selected).total}
                </button>
              {:else}
                {doorCountsFor(selected).active} / {doorCountsFor(selected).total}
              {/if}
            </dd>
          </div>
          <div class="flex justify-between"><dt class="text-slate-400">Endpoint</dt><dd class="font-mono text-slate-200">{selected.ip}:{selected.port}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">GID / DID</dt><dd class="font-mono tabular-nums text-slate-200">{selected.gid} / {selected.did}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Device Range</dt><dd class="font-mono tabular-nums text-slate-200">{selected.device_range_start}..{selected.device_range_end}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">BPS / Mode / Type</dt><dd class="font-mono tabular-nums text-slate-200">{selected.bps} / {selected.mode} / {selected.type}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Flags / Encoding</dt><dd class="font-mono text-slate-200">{selected.flags} / {selected.encoding}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Program / DST Ext</dt><dd class="font-mono text-slate-200">{selected.program_number || '-'} / {selected.dst_extended ? 'yes' : 'no'}</dd></div>
        </dl>

        <dl class="mt-4 space-y-2 border-t border-slate-800 pt-3">
          <div class="text-[10px] font-semibold uppercase tracking-wider text-slate-500">Telemetry Counters</div>
          <div class="flex justify-between"><dt class="text-slate-400">Packets RX / TX</dt><dd class="font-mono tabular-nums text-slate-200">{selected.packets_in} / {selected.packets_out}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Seq RX / TX</dt><dd class="font-mono tabular-nums text-slate-200">{selected.last_recv_seq} / {selected.last_sent_seq}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Retransmits / NACKs</dt><dd class="font-mono tabular-nums text-slate-200">{selected.retransmits} / {selected.nacks ?? 0}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Bookings Total</dt><dd class="font-mono tabular-nums text-slate-200">{selected.bookings_total}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Config Requests</dt><dd class="font-mono tabular-nums text-slate-200">{selected.config_requests ?? 0}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Last Seen</dt><dd class="font-mono tabular-nums text-slate-200">{formatTimestamp(selected.last_seen)}</dd></div>
        </dl>

        {#if selectedDoors.length > 0}
          <div class="mt-4 border-t border-slate-800 pt-3">
            <div class="mb-2 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
              Controlled Doors ({selectedDoors.length})
            </div>
            <div class="max-h-48 space-y-1 overflow-y-auto">
              {#each selectedDoors as d (d.door_id)}
                <div class="flex items-center justify-between rounded bg-slate-950/60 px-2 py-1 text-[11px]">
                  {#if onOpenDoor}
                    <button
                      type="button"
                      onclick={() => onOpenDoor(d.door_id)}
                      class="truncate text-left text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
                    >
                      {d.door_id} · {d.name || d.address}
                    </button>
                  {:else}
                    <span class="truncate text-slate-200">{d.door_id} · {d.name || d.address}</span>
                  {/if}
                  <span class={`ml-2 shrink-0 text-[10px] ${d.active ? 'text-emerald-400' : 'text-slate-500'}`}>
                    {d.active ? 'active' : 'off'}
                  </span>
                </div>
              {/each}
            </div>
          </div>
        {/if}
      </DetailPane>
    {/if}
  </div>

  <ConfirmModal
    open={resetModalOpen}
    title="Reset Terminal"
    message={`Send a live controller reset command to terminal ${selected?.terminal_id ?? ''} (${selected?.name || selected?.ip || ''})? This interrupts active badge sessions on that controller.`}
    confirmLabel="Send Reset"
    danger
    requireText={selected?.terminal_id}
    busy={busyReset}
    onConfirm={confirmReset}
    onCancel={() => (resetModalOpen = false)}
  />

  <ConfirmModal
    open={deleteModalOpen}
    title="Delete Terminal Configuration"
    message={`Permanently remove terminal ${selected?.terminal_id ?? ''} (${selected?.name || selected?.ip || ''}) from the sekid configuration and reload?`}
    confirmLabel="Delete Terminal"
    danger
    requireText={selected?.terminal_id}
    busy={busyMutate}
    onConfirm={confirmDelete}
    onCancel={() => (deleteModalOpen = false)}
  />

  <TerminalModal
    open={modalOpen}
    initial={editingTerminal}
    busy={busyMutate}
    onSave={saveTerminal}
    onCancel={() => (modalOpen = false)}
  />
</div>

<script lang="ts">
  import { RefreshCw } from '@lucide/svelte';
  import type { DoorInfo, TableColumn } from '../../types';
  import DataTable from './DataTable.svelte';

  interface Props {
    doors: DoorInfo[];
    selectedId: string | null;
    onSelect: (id: string) => void;
    onRefresh: () => void;
  }

  let { doors, selectedId, onSelect, onRefresh }: Props = $props();

  const selected = $derived(doors.find((d) => d.door_id === selectedId) ?? doors[0] ?? null);

  const columns: TableColumn<DoorInfo>[] = [
    { key: 'door_id', label: 'Door ID', mono: true, value: (d) => d.door_id },
    { key: 'address', label: 'Addr', mono: true, value: (d) => d.address },
    { key: 'name', label: 'Name', value: (d) => d.name || '-' },
    { key: 'controller', label: 'Controller', mono: true, value: (d) => d.controller_id || '-' },
    { key: 'ctrl_ip', label: 'Controller IP', mono: true, value: (d) => d.controller_ip || '-' },
    {
      key: 'active',
      label: 'State',
      value: (d) => (d.active ? 'active' : 'inactive'),
      badge: (d) => (d.active ? { tone: 'ok', label: 'Active' } : { tone: 'muted', label: 'Inactive' })
    },
    {
      key: 'access',
      label: 'Access',
      value: (d) => (d.access_enabled ? 'enabled' : 'disabled'),
      badge: (d) => (d.access_enabled ? { tone: 'info', label: 'Enabled' } : { tone: 'warn', label: 'Off' })
    },
    { key: 'source', label: 'Source', value: (d) => d.source }
  ];
</script>

<div class="flex min-h-0 flex-1 flex-col gap-3 p-4">
  <div class="flex items-center justify-between">
    <div>
      <h1 class="text-base font-semibold text-slate-100">Doors</h1>
      <p class="text-xs text-slate-400">Physical doors and sub-readers mapped to controller terminals</p>
    </div>
    <button
      type="button"
      onclick={onRefresh}
      class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
      aria-label="Refresh doors"
    >
      <RefreshCw class="h-3.5 w-3.5" />
    </button>
  </div>

  <div class="flex min-h-0 flex-1 gap-3">
    <DataTable
      rows={doors}
      {columns}
      rowKey={(d) => d.door_id}
      selectedKey={selected?.door_id ?? null}
      onSelect={(d) => onSelect(d.door_id)}
      searchPlaceholder="Filter by door ID, address, name, controller..."
      exportName="seki-doors"
      emptyText="No doors loaded."
    />

    {#if selected}
      <aside class="w-72 shrink-0 overflow-y-auto rounded-lg border border-slate-800 bg-slate-900/80 p-4 text-xs">
        <div class="border-b border-slate-800 pb-3">
          <div class="font-mono text-sm font-semibold text-slate-100">{selected.door_id} · {selected.address}</div>
          <div class="text-slate-400">{selected.name || 'Unnamed door'}</div>
        </div>
        <dl class="mt-3 space-y-2">
          <div class="flex justify-between"><dt class="text-slate-400">Index</dt><dd class="font-mono tabular-nums">{selected.index}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">GID / DID</dt><dd class="font-mono tabular-nums">{selected.gid} / {selected.did}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Type</dt><dd>{selected.type || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Controller ID</dt><dd class="font-mono">{selected.controller_id || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Controller Name</dt><dd>{selected.controller_name || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Controller IP</dt><dd class="font-mono">{selected.controller_ip || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Model</dt><dd>{selected.controller_model || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Source</dt><dd class="font-mono">{selected.source}</dd></div>
        </dl>
      </aside>
    {/if}
  </div>
</div>

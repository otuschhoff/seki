<script lang="ts">
  import { RefreshCw } from '@lucide/svelte';
  import type { Order, TableColumn } from '../../types';
  import { formatTimestamp } from '../format';
  import { t } from '../i18n.svelte';
  import DataTable from './DataTable.svelte';
  import DetailPane from './DetailPane.svelte';

  interface Props {
    orders: Order[];
    onRefresh: () => void;
  }

  let { orders, onRefresh }: Props = $props();

  let selectedId = $state<string | null>(null);
  const selected = $derived(orders.find((o) => o.id === selectedId) ?? orders[0] ?? null);

  const columns: TableColumn<Order>[] = [
    { key: 'id', label: 'Order ID', mono: true, value: (o) => o.id },
    { key: 'type', label: 'Type', mono: true, value: (o) => o.order_type + (o.subcommand ? `/${o.subcommand}` : '') },
    { key: 'file', label: 'File', mono: true, value: (o) => o.file || '-' },
    {
      key: 'state',
      label: 'State',
      value: (o) => o.state,
      badge: (o) => {
        const s = o.state.toLowerCase();
        if (s === 'done' || s === 'completed') return { tone: 'ok', label: o.state };
        if (s === 'failed' || s === 'error') return { tone: 'error', label: o.state };
        if (s === 'running' || s === 'active') return { tone: 'info', label: o.state };
        return { tone: 'warn', label: o.state };
      }
    },
    { key: 'sent', label: 'Sent', mono: true, align: 'right', count: true, value: (o) => o.records_sent, sortValue: (o) => o.records_sent },
    { key: 'total', label: 'Total', mono: true, align: 'right', count: true, value: (o) => o.records_total, sortValue: (o) => o.records_total },
    { key: 'created', label: 'Created', mono: true, value: (o) => formatTimestamp(o.created_at) },
    { key: 'finished', label: 'Finished', mono: true, value: (o) => formatTimestamp(o.finished_at) }
  ];
</script>

<div class="flex min-h-0 flex-1 flex-col gap-3 p-4">
  <div class="flex items-center justify-between">
    <div>
      <h1 class="text-base font-semibold text-slate-100">{t('orders.title')}</h1>
      <p class="text-xs text-slate-400">{t('orders.subtitle')}</p>
    </div>
    <button
      type="button"
      onclick={onRefresh}
      class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
      aria-label="Refresh orders"
    >
      <RefreshCw class="h-3.5 w-3.5" />
    </button>
  </div>

  <div class="flex min-h-0 flex-1 gap-1">
    <DataTable
      rows={orders}
      {columns}
      rowKey={(o) => o.id}
      selectedKey={selected?.id ?? null}
      onSelect={(o) => (selectedId = o.id)}
      searchPlaceholder="Filter orders by ID, type, file, state..."
      exportName="seki-orders"
      emptyText="No orders recorded."
    />

    {#if selected}
      <DetailPane defaultWidth={510}>
        <div class="border-b border-slate-800 pb-3">
          <div class="font-mono text-sm font-semibold text-slate-100">{selected.id}</div>
          <div class="text-slate-400">{selected.order_type} · {selected.state}</div>
        </div>
        <dl class="mt-3 space-y-2">
          <div class="flex justify-between"><dt class="text-slate-400">Client / Stream</dt><dd class="font-mono">{selected.client} / {selected.stream}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Target GID/DID</dt><dd class="font-mono tabular-nums">{selected.gid} / {selected.did}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">File</dt><dd class="font-mono truncate max-w-[160px]" title={selected.file}>{selected.file || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Records</dt><dd class="font-mono tabular-nums">{selected.records_sent} / {selected.records_total}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Created</dt><dd class="font-mono">{formatTimestamp(selected.created_at)}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Started</dt><dd class="font-mono">{formatTimestamp(selected.started_at)}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Finished</dt><dd class="font-mono">{formatTimestamp(selected.finished_at)}</dd></div>
        </dl>
        {#if selected.error_message}
          <div class="mt-3 rounded border border-rose-500/30 bg-rose-500/10 p-2 font-mono text-[11px] text-rose-300">
            {selected.error_message}
          </div>
        {/if}
      </DetailPane>
    {/if}
  </div>
</div>

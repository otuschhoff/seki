<script lang="ts" generics="T">
  import { ArrowDown, ArrowUp, Download, Search } from '@lucide/svelte';
  import type { TableColumn } from '../../types';
  import { buildCSV, triggerDownload } from '../format';

  interface Props {
    rows: T[];
    columns: TableColumn<T>[];
    rowKey: (row: T) => string;
    selectedKey?: string | null;
    onSelect?: (row: T) => void;
    searchPlaceholder?: string;
    exportName?: string;
    emptyText?: string;
  }

  let {
    rows,
    columns,
    rowKey,
    selectedKey = null,
    onSelect,
    searchPlaceholder = 'Filter rows...',
    exportName = 'export',
    emptyText = 'No matching records.'
  }: Props = $props();

  let search = $state('');
  let sortKey = $state<string | null>(null);
  let sortAsc = $state(true);

  const filtered = $derived.by(() => {
    const q = search.trim().toLowerCase();
    let list = rows;
    if (q) {
      list = rows.filter((row) =>
        columns.some((col) => {
          const val = col.value(row);
          return val !== null && val !== undefined && String(val).toLowerCase().includes(q);
        })
      );
    }
    if (!sortKey) return list;
    const col = columns.find((c) => c.key === sortKey);
    if (!col) return list;
    return [...list].sort((a, b) => {
      const av = col.sortValue ? col.sortValue(a) : (col.value(a) ?? '');
      const bv = col.sortValue ? col.sortValue(b) : (col.value(b) ?? '');
      let cmp: number;
      if (typeof av === 'number' && typeof bv === 'number') {
        cmp = av - bv;
      } else {
        cmp = String(av).localeCompare(String(bv), undefined, { numeric: true, sensitivity: 'base' });
      }
      return sortAsc ? cmp : -cmp;
    });
  });

  function toggleSort(key: string) {
    if (sortKey === key) {
      sortAsc = !sortAsc;
    } else {
      sortKey = key;
      sortAsc = true;
    }
  }

  function exportCSV() {
    const csv = buildCSV(
      columns.map((c) => c.label),
      filtered.map((row) => columns.map((c) => c.value(row)))
    );
    triggerDownload(`${exportName}.csv`, csv, 'text/csv;charset=utf-8');
  }

  function exportJSON() {
    triggerDownload(`${exportName}.json`, JSON.stringify(filtered, null, 2), 'application/json');
  }

  const badgeTone: Record<string, string> = {
    ok: 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300',
    warn: 'border-amber-500/30 bg-amber-500/10 text-amber-300',
    error: 'border-rose-500/30 bg-rose-500/10 text-rose-300',
    info: 'border-sky-500/30 bg-sky-500/10 text-sky-300',
    muted: 'border-slate-700 bg-slate-800/70 text-slate-300'
  };
</script>

<div class="flex min-h-0 flex-1 flex-col rounded-lg border border-slate-800 bg-slate-900/70">
  <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 px-3 py-2">
    <div class="relative min-w-[200px] flex-1 max-w-sm">
      <Search class="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-slate-400" />
      <input
        type="text"
        bind:value={search}
        placeholder={searchPlaceholder}
        aria-label={searchPlaceholder}
        class="w-full py-1 pl-8 pr-2.5 text-xs placeholder:text-slate-500"
      />
    </div>
    <div class="flex items-center gap-2 text-xs text-slate-400">
      <span class="font-mono tabular-nums">{filtered.length} / {rows.length}</span>
      <button
        type="button"
        onclick={exportCSV}
        class="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-900 px-2 py-1 text-[11px] text-slate-300 hover:border-slate-600 hover:text-white"
      >
        <Download class="h-3 w-3" /> CSV
      </button>
      <button
        type="button"
        onclick={exportJSON}
        class="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-900 px-2 py-1 text-[11px] text-slate-300 hover:border-slate-600 hover:text-white"
      >
        <Download class="h-3 w-3" /> JSON
      </button>
    </div>
  </div>

  <div class="min-h-0 flex-1 overflow-auto">
    <table class="w-full border-collapse text-left text-xs">
      <thead class="sticky top-0 z-10 bg-slate-900/95 text-[11px] uppercase tracking-wider text-slate-400">
        <tr class="border-b border-slate-800">
          {#each columns as col (col.key)}
            <th class={`px-3 py-2 font-medium ${col.align === 'right' ? 'text-right' : 'text-left'}`}>
              <button
                type="button"
                onclick={() => toggleSort(col.key)}
                class="inline-flex items-center gap-1 hover:text-slate-200"
              >
                {col.label}
                {#if sortKey === col.key}
                  {#if sortAsc}
                    <ArrowUp class="h-3 w-3 text-sky-400" />
                  {:else}
                    <ArrowDown class="h-3 w-3 text-sky-400" />
                  {/if}
                {/if}
              </button>
            </th>
          {/each}
        </tr>
      </thead>
      <tbody class="divide-y divide-slate-800/70">
        {#if filtered.length === 0}
          <tr>
            <td colspan={columns.length} class="px-4 py-8 text-center text-slate-500">
              {emptyText}
            </td>
          </tr>
        {:else}
          {#each filtered as row, rowIdx (`${rowKey(row)}-${rowIdx}`)}
            <tr
              onclick={() => onSelect?.(row)}
              class={`transition-colors ${onSelect ? 'cursor-pointer' : ''} ${
                selectedKey === rowKey(row) ? 'bg-sky-500/15 text-white' : 'hover:bg-slate-800/60'
              }`}
            >
              {#each columns as col (col.key)}
                <td
                  class={`px-3 py-2 whitespace-nowrap ${col.mono ? 'font-mono tabular-nums' : ''} ${
                    col.align === 'right' ? 'text-right' : 'text-left'
                  }`}
                >
                  {#if col.badge?.(row)}
                    <span class={`inline-flex rounded-full border px-2 py-0.5 text-[11px] font-medium ${badgeTone[col.badge(row)!.tone]}`}>
                      {col.badge(row)!.label}
                    </span>
                  {:else if col.link?.(row)}
                    <button
                      type="button"
                      title={col.link(row)!.title}
                      onclick={(e) => {
                        e.stopPropagation();
                        col.link!(row)?.onClick();
                      }}
                      class="text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
                    >
                      {col.link(row)!.label}
                    </button>
                  {:else}
                    {col.value(row) ?? '-'}
                  {/if}
                </td>
              {/each}
            </tr>
          {/each}
        {/if}
      </tbody>
    </table>
  </div>
</div>

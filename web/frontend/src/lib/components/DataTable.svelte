<script lang="ts" generics="T">
  import {
    ArrowDown,
    ArrowUp,
    ChevronDown,
    ChevronUp,
    Columns3,
    Download,
    FileJson,
    FileSpreadsheet,
    FileText,
    ListFilter,
    RotateCcw,
    Search,
    X
  } from '@lucide/svelte';
  import type { TableColumn, TableExportFormat } from '../../types';
  import { api } from '../api';
  import { triggerBlobDownload } from '../format';
  import { t } from '../i18n.svelte';
  import TerminalSwatch from './TerminalSwatch.svelte';

  interface Props {
    rows: T[];
    columns: TableColumn<T>[];
    rowKey: (row: T) => string;
    selectedKey?: string | null;
    onSelect?: (row: T) => void;
    rowMuted?: (row: T) => boolean;
    colFilters?: Record<string, string[]>;
    initialColumnFilters?: Record<string, string[]>;
    searchPlaceholder?: string;
    exportName?: string;
    emptyText?: string;
    autoScrollBottom?: boolean;
  }

  let {
    rows,
    columns,
    rowKey,
    selectedKey = null,
    onSelect,
    rowMuted,
    colFilters = $bindable<Record<string, string[]>>({}),
    initialColumnFilters,
    searchPlaceholder = 'Filter rows...',
    exportName = 'seki-export',
    emptyText = 'No matching records.',
    autoScrollBottom = false
  }: Props = $props();

  let search = $state('');
  let sortKey = $state<string | null>(null);
  let sortDir = $state<'asc' | 'desc'>('asc');

  let columnOrder = $state<string[]>([]);
  let hiddenCols = $state<Record<string, boolean>>({});
  let dateRangeFilters = $state<Record<string, { fromDate: string; fromTime: string; tillDate: string; tillTime: string }>>({});
  let activeFilterKey = $state<string | null>(null);
  let filterSearch = $state('');
  let columnsOpen = $state(false);
  let exportOpen = $state(false);
  let exporting = $state<TableExportFormat | null>(null);
  let exportError = $state<string | null>(null);
  let draggingColKey = $state<string | null>(null);
  let containerEl = $state<HTMLElement | null>(null);
  let scrollEl = $state<HTMLElement | null>(null);

  $effect(() => {
    if (!columnsOpen && !exportOpen && activeFilterKey === null) return;
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (target && containerEl && !containerEl.contains(target)) {
        columnsOpen = false;
        exportOpen = false;
        activeFilterKey = null;
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        columnsOpen = false;
        exportOpen = false;
        activeFilterKey = null;
      }
    };
    window.addEventListener('pointerdown', onPointerDown);
    window.addEventListener('keydown', onKeyDown);
    return () => {
      window.removeEventListener('pointerdown', onPointerDown);
      window.removeEventListener('keydown', onKeyDown);
    };
  });

  function storageKey(): string {
    return `sekiweb.table.v5.${exportName}`;
  }

  function loadPersistedLayout(keys: string[]) {
    let savedOrder: string[] = [];
    let savedHidden: Record<string, boolean> = {};
    try {
      const raw = localStorage.getItem(storageKey());
      if (raw) {
        const parsed = JSON.parse(raw) as { order?: string[]; hidden?: Record<string, boolean> };
        if (Array.isArray(parsed.order)) savedOrder = parsed.order;
        if (parsed.hidden && typeof parsed.hidden === 'object') savedHidden = parsed.hidden;
      }
    } catch {
      // Ignore storage errors cleanly.
    }
    const mergedOrder = [...savedOrder.filter((k) => keys.includes(k)), ...keys.filter((k) => !savedOrder.includes(k))];
    const defaultHidden: Record<string, boolean> = {};
    for (const c of columns) {
      if (c.hiddenByDefault && !(c.key in savedHidden)) {
        defaultHidden[c.key] = true;
      }
    }
    columnOrder = mergedOrder;
    hiddenCols = { ...defaultHidden, ...savedHidden };
  }

  function persistLayout() {
    try {
      localStorage.setItem(storageKey(), JSON.stringify({ order: columnOrder, hidden: hiddenCols }));
    } catch {
      // Ignore storage errors cleanly.
    }
  }

  $effect(() => {
    const keys = columns.map((c) => c.key);
    if (columnOrder.length === 0 || keys.some((k) => !columnOrder.includes(k)) || columnOrder.some((k) => !keys.includes(k))) {
      loadPersistedLayout(keys);
    }
  });

  $effect(() => {
    if (initialColumnFilters) {
      colFilters = { ...initialColumnFilters };
    }
  });

  const orderedColumns = $derived.by(() => {
    const byKey = new Map(columns.map((c) => [c.key, c]));
    const keys = columnOrder.length ? columnOrder : columns.map((c) => c.key);
    return keys.map((k) => byKey.get(k)).filter((c): c is TableColumn<T> => Boolean(c));
  });

  const visibleColumns = $derived(orderedColumns.filter((c) => !hiddenCols[c.key]));

  interface DateRangeFilter {
    fromDate: string;
    fromTime: string;
    tillDate: string;
    tillTime: string;
  }

  function emptyDateRange(): DateRangeFilter {
    return { fromDate: '', fromTime: '', tillDate: '', tillTime: '' };
  }

  function isDateRangeActive(r?: DateRangeFilter): boolean {
    return Boolean(r && (r.fromDate || r.fromTime || r.tillDate || r.tillTime));
  }

  function pad2(n: number): string {
    return String(n).padStart(2, '0');
  }

  function toLocalDateStr(d: Date): string {
    return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
  }

  function toLocalTimeStr(d: Date): string {
    return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
  }

  function normalizeTimeStr(t: string, fallback: string): string {
    if (!t) return fallback;
    return t.length === 5 ? `${t}:00` : t;
  }

  function matchesDateRange(iso: string | undefined | null, range: DateRangeFilter): boolean {
    if (!iso) return false;
    const d = new Date(iso);
    const ms = d.getTime();
    if (!Number.isFinite(ms)) return false;

    const rowTime = toLocalTimeStr(d);
    if (range.fromDate) {
      const fromMs = new Date(`${range.fromDate}T${normalizeTimeStr(range.fromTime, '00:00:00')}`).getTime();
      if (Number.isFinite(fromMs) && ms < fromMs) return false;
    } else if (range.fromTime) {
      if (rowTime < normalizeTimeStr(range.fromTime, '00:00:00')) return false;
    }

    if (range.tillDate) {
      const tillMs = new Date(`${range.tillDate}T${normalizeTimeStr(range.tillTime, '23:59:59')}`).getTime() + 999;
      if (Number.isFinite(tillMs) && ms > tillMs) return false;
    } else if (range.tillTime) {
      if (rowTime > normalizeTimeStr(range.tillTime, '23:59:59')) return false;
    }
    return true;
  }

  function isColumnFilterActive(key: string): boolean {
    return (colFilters[key]?.length ?? 0) > 0 || isDateRangeActive(dateRangeFilters[key]);
  }

  const activeFilterCount = $derived(
    Object.values(colFilters).reduce((acc, vals) => acc + (vals.length > 0 ? 1 : 0), 0) +
      Object.values(dateRangeFilters).reduce((acc, r) => acc + (isDateRangeActive(r) ? 1 : 0), 0)
  );

  function cellFilterValues(col: TableColumn<T>, row: T): string[] {
    if (col.filterValues) {
      const vals = col.filterValues(row);
      return vals.length > 0 ? vals : ['-'];
    }
    const raw = col.value(row);
    if (raw === null || raw === undefined || raw === '') return ['-'];
    return [String(raw)];
  }

  function isZeroCountHTML(col: TableColumn<T>, raw: unknown): boolean {
    if (!col.count) return false;
    if (raw === 0) return true;
    if (typeof raw === 'string') {
      const s = raw.replace(/\s+/g, '');
      return s === '0' || s === '0/0';
    }
    return false;
  }

  type CellRender =
    | { kind: 'badge'; tone: string; label: string }
    | { kind: 'link'; label: string; secondary?: string; swatch?: string | null; title?: string; onClick: () => void }
    | { kind: 'zero' }
    | { kind: 'text'; text: string; swatch?: string | null };

  function renderCell(col: TableColumn<T>, row: T): CellRender {
    const badge = col.badge?.(row);
    if (badge) {
      return { kind: 'badge', tone: badge.tone, label: badge.label };
    }
    const swatch = col.swatch?.(row) ?? null;
    const link = col.link?.(row);
    if (link) {
      return {
        kind: 'link',
        label: link.label,
        secondary: link.secondary,
        swatch: link.swatch !== undefined ? link.swatch : swatch,
        title: link.title,
        onClick: link.onClick
      };
    }
    const raw = col.value(row);
    if (isZeroCountHTML(col, raw)) {
      return { kind: 'zero' };
    }
    return { kind: 'text', text: raw === null || raw === undefined ? '-' : String(raw), swatch };
  }

  const filtered = $derived.by(() => {
    const q = search.trim().toLowerCase();
    const activeEntries = Object.entries(colFilters).filter(([, vals]) => vals.length > 0);
    const activeDateEntries = Object.entries(dateRangeFilters).filter(([, r]) => isDateRangeActive(r));
    const byKey = new Map(columns.map((c) => [c.key, c]));

    let list = rows;
    if (activeEntries.length > 0) {
      list = list.filter((row) =>
        activeEntries.every(([k, selectedVals]) => {
          const col = byKey.get(k);
          if (!col) return true;
          const rowVals = cellFilterValues(col, row);
          return rowVals.some((v) => selectedVals.includes(v));
        })
      );
    }
    if (activeDateEntries.length > 0) {
      list = list.filter((row) =>
        activeDateEntries.every(([k, range]) => {
          const col = byKey.get(k);
          if (!col?.timestampValue) return true;
          return matchesDateRange(col.timestampValue(row), range);
        })
      );
    }
    if (q) {
      list = list.filter((row) =>
        visibleColumns.some((col) => {
          const val = col.value(row);
          if (val !== null && val !== undefined && String(val).toLowerCase().includes(q)) return true;
          if (col.filterValues) {
            return col.filterValues(row).some((v) => v.toLowerCase().includes(q));
          }
          return false;
        })
      );
    }
    if (!sortKey) return list;
    const col = byKey.get(sortKey);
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
      return sortDir === 'asc' ? cmp : -cmp;
    });
  });

  const renderedRows = $derived.by(() =>
    filtered.map((row) => {
      const key = rowKey(row);
      const muted = Boolean(rowMuted?.(row));
      return {
        row,
        key,
        muted,
        selected: selectedKey === key,
        cells: visibleColumns.map((col) => ({ col, cell: renderCell(col, row) }))
      };
    })
  );

  $effect(() => {
    if (!autoScrollBottom || !scrollEl) return;
    void rows;
    const count = renderedRows.length;
    const tailKey = count > 0 ? renderedRows[count - 1].key : '';
    void tailKey;
    if (sortKey !== null && sortDir === 'desc') return;
    scrollEl.scrollTop = scrollEl.scrollHeight;
  });

  function distinctValuesFor(key: string): Array<{ value: string; count: number; swatch: string | null }> {
    const col = columns.find((c) => c.key === key);
    if (!col) return [];
    const counts = new Map<string, number>();
    const swatches = new Map<string, string>();
    for (const row of rows) {
      const uniqueRowVals = new Set(cellFilterValues(col, row));
      const rowSwatch = col.swatch?.(row) ?? col.link?.(row)?.swatch ?? null;
      for (const txt of uniqueRowVals) {
        counts.set(txt, (counts.get(txt) ?? 0) + 1);
        if (rowSwatch && !swatches.has(txt)) {
          swatches.set(txt, rowSwatch);
        }
      }
    }
    const q = filterSearch.trim().toLowerCase();
    return [...counts.entries()]
      .filter(([v]) => !q || v.toLowerCase().includes(q))
      .sort(([a], [b]) => a.localeCompare(b, undefined, { numeric: true, sensitivity: 'base' }))
      .map(([value, count]) => ({ value, count, swatch: swatches.get(value) ?? null }));
  }

  function toggleSort(key: string) {
    if (sortKey !== key) {
      sortKey = key;
      sortDir = 'asc';
    } else if (sortDir === 'asc') {
      sortDir = 'desc';
    } else {
      sortKey = null;
      sortDir = 'asc';
    }
  }

  function toggleColFilterValue(key: string, value: string) {
    const cur = colFilters[key] ?? [];
    const next = cur.includes(value) ? cur.filter((v) => v !== value) : [...cur, value];
    colFilters = { ...colFilters, [key]: next };
  }

  function updateDateRange(key: string, patch: Partial<DateRangeFilter>) {
    const cur = dateRangeFilters[key] ?? emptyDateRange();
    dateRangeFilters = { ...dateRangeFilters, [key]: { ...cur, ...patch } };
  }

  function applyDatePreset(key: string, preset: '15m' | '1h' | '24h' | 'today') {
    const now = new Date();
    if (preset === 'today') {
      const today = toLocalDateStr(now);
      dateRangeFilters = {
        ...dateRangeFilters,
        [key]: { fromDate: today, fromTime: '00:00:00', tillDate: today, tillTime: '23:59:59' }
      };
      return;
    }
    const mins = preset === '15m' ? 15 : preset === '1h' ? 60 : 24 * 60;
    const start = new Date(now.getTime() - mins * 60 * 1000);
    dateRangeFilters = {
      ...dateRangeFilters,
      [key]: {
        fromDate: toLocalDateStr(start),
        fromTime: toLocalTimeStr(start),
        tillDate: toLocalDateStr(now),
        tillTime: toLocalTimeStr(now)
      }
    };
  }

  function clearColFilter(key: string) {
    const next = { ...colFilters };
    delete next[key];
    colFilters = next;
    const nextDates = { ...dateRangeFilters };
    delete nextDates[key];
    dateRangeFilters = nextDates;
  }

  function clearAllFilters() {
    colFilters = {};
    dateRangeFilters = {};
    search = '';
    activeFilterKey = null;
  }

  function toggleColumnVisible(key: string) {
    const currentlyHidden = Boolean(hiddenCols[key]);
    if (!currentlyHidden && visibleColumns.length <= 1) return;
    hiddenCols = { ...hiddenCols, [key]: !currentlyHidden };
    persistLayout();
  }

  function moveColumn(key: string, delta: -1 | 1) {
    const idx = columnOrder.indexOf(key);
    const target = idx + delta;
    if (idx < 0 || target < 0 || target >= columnOrder.length) return;
    const next = [...columnOrder];
    [next[idx], next[target]] = [next[target], next[idx]];
    columnOrder = next;
    persistLayout();
  }

  function dropColumnOn(targetKey: string) {
    if (!draggingColKey || draggingColKey === targetKey) return;
    const from = columnOrder.indexOf(draggingColKey);
    const to = columnOrder.indexOf(targetKey);
    if (from < 0 || to < 0) return;
    const next = [...columnOrder];
    const [moved] = next.splice(from, 1);
    next.splice(to, 0, moved);
    columnOrder = next;
    draggingColKey = null;
    persistLayout();
  }

  function resetColumns() {
    columnOrder = columns.map((c) => c.key);
    hiddenCols = Object.fromEntries(columns.filter((c) => c.hiddenByDefault).map((c) => [c.key, true]));
    persistLayout();
  }

  async function runTblxExport(format: TableExportFormat) {
    exportOpen = false;
    exporting = format;
    exportError = null;
    try {
      const headers = visibleColumns.map((c) => c.label);
      const exportRows = filtered.map((row) =>
        visibleColumns.map((c) => {
          const val = c.value(row);
          return val === undefined || val === null ? '' : val;
        })
      );
      const { filename, blob } = await api.exportTable({
        format,
        filename: exportName,
        title: exportName,
        headers,
        rows: exportRows
      });
      triggerBlobDownload(filename, blob);
    } catch (err) {
      exportError = err instanceof Error ? err.message : `Export ${format} failed`;
    } finally {
      exporting = null;
    }
  }

  const badgeTone: Record<string, string> = {
    ok: 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300',
    warn: 'border-amber-500/30 bg-amber-500/10 text-amber-300',
    error: 'border-rose-500/30 bg-rose-500/10 text-rose-300',
    info: 'border-sky-500/30 bg-sky-500/10 text-sky-300',
    muted: 'border-slate-700 bg-slate-800/70 text-slate-300'
  };
</script>

<div bind:this={containerEl} class="flex min-h-0 min-w-0 flex-1 flex-col rounded-lg border border-slate-800 bg-slate-900/70">
  <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 px-3 py-2">
    <div class="flex min-w-[200px] flex-1 items-center gap-2">
      <div class="relative flex-1 max-w-sm">
        <Search class="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-slate-400" />
        <input
          type="text"
          bind:value={search}
          placeholder={searchPlaceholder}
          aria-label={searchPlaceholder}
          class="w-full py-1 pl-8 pr-2.5 text-xs placeholder:text-slate-500"
        />
      </div>
      {#if activeFilterCount > 0 || search.trim() !== ''}
        <button
          type="button"
          onclick={clearAllFilters}
          class="inline-flex items-center gap-1 rounded border border-sky-500/40 bg-sky-500/10 px-2 py-1 text-[11px] text-sky-300 hover:bg-sky-500/20"
        >
          <X class="h-3 w-3" />
          {t('table.clearFilters')}{#if activeFilterCount > 0}{' '}({activeFilterCount}){/if}
        </button>
      {/if}
    </div>

    <div class="relative flex items-center gap-2 text-xs text-slate-400">
      {#if exportError}
        <span class="text-[11px] text-rose-400">{exportError}</span>
      {/if}
      <span class="font-mono tabular-nums">{filtered.length} / {rows.length}</span>

      <div class="relative">
        <button
          type="button"
          onclick={() => {
            columnsOpen = !columnsOpen;
            exportOpen = false;
            activeFilterKey = null;
          }}
          data-testid="columns-menu-btn"
          class="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-900 px-2 py-1 text-[11px] text-slate-300 hover:border-slate-600 hover:text-white"
        >
          <Columns3 class="h-3 w-3" /> {t('table.columns')}
        </button>
        {#if columnsOpen}
          <div class="absolute right-0 top-full z-30 mt-1 w-60 rounded-lg border border-slate-700 bg-slate-900 p-2 shadow-2xl">
            <div class="mb-1.5 flex items-center justify-between border-b border-slate-800 pb-1 text-[11px]">
              <span class="font-semibold text-slate-200">{t('table.columnsHeader')}</span>
              <button
                type="button"
                onclick={resetColumns}
                class="inline-flex items-center gap-1 text-sky-400 hover:text-sky-300"
              >
                <RotateCcw class="h-3 w-3" /> {t('common.reset')}
              </button>
            </div>
            <div class="max-h-64 space-y-0.5 overflow-y-auto">
              {#each orderedColumns as col, idx (col.key)}
                <div class="flex items-center justify-between gap-1 rounded px-1.5 py-1 hover:bg-slate-800/70">
                  <label class="flex min-w-0 flex-1 cursor-pointer items-center gap-2 text-[11px] text-slate-200">
                    <input
                      type="checkbox"
                      checked={!hiddenCols[col.key]}
                      onchange={() => toggleColumnVisible(col.key)}
                      class="h-3.5 w-3.5"
                    />
                    <span class="truncate">{col.label}</span>
                  </label>
                  <div class="flex shrink-0 items-center gap-0.5">
                    <button
                      type="button"
                      disabled={idx === 0}
                      onclick={() => moveColumn(col.key, -1)}
                      aria-label={`Move ${col.label} up`}
                      class="rounded p-0.5 text-slate-400 hover:bg-slate-700 hover:text-white disabled:opacity-30"
                    >
                      <ChevronUp class="h-3 w-3" />
                    </button>
                    <button
                      type="button"
                      disabled={idx === orderedColumns.length - 1}
                      onclick={() => moveColumn(col.key, 1)}
                      aria-label={`Move ${col.label} down`}
                      class="rounded p-0.5 text-slate-400 hover:bg-slate-700 hover:text-white disabled:opacity-30"
                    >
                      <ChevronDown class="h-3 w-3" />
                    </button>
                  </div>
                </div>
              {/each}
            </div>
          </div>
        {/if}
      </div>

      <div class="relative">
        <button
          type="button"
          disabled={exporting !== null}
          onclick={() => {
            exportOpen = !exportOpen;
            columnsOpen = false;
            activeFilterKey = null;
          }}
          data-testid="export-menu-btn"
          class="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-900 px-2 py-1 text-[11px] text-slate-300 hover:border-slate-600 hover:text-white disabled:opacity-50"
        >
          <Download class="h-3 w-3" /> {exporting ? `Exporting ${exporting.toUpperCase()}...` : t('table.export')}
        </button>
        {#if exportOpen}
          <div class="absolute right-0 top-full z-30 mt-1 w-36 rounded-lg border border-slate-700 bg-slate-900 p-1 shadow-2xl">
            <button
              type="button"
              onclick={() => void runTblxExport('csv')}
              class="flex w-full items-center gap-2 rounded px-2.5 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
            >
              <FileText class="h-3.5 w-3.5 text-sky-400" /> CSV
            </button>
            <button
              type="button"
              onclick={() => void runTblxExport('json')}
              class="flex w-full items-center gap-2 rounded px-2.5 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
            >
              <FileJson class="h-3.5 w-3.5 text-amber-400" /> JSON
            </button>
            <button
              type="button"
              onclick={() => void runTblxExport('xlsx')}
              class="flex w-full items-center gap-2 rounded px-2.5 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
            >
              <FileSpreadsheet class="h-3.5 w-3.5 text-emerald-400" /> Excel (.xlsx)
            </button>
          </div>
        {/if}
      </div>
    </div>
  </div>

  <div bind:this={scrollEl} data-testid="table-scroll" class="min-h-0 flex-1 overflow-auto">
    <table class="w-full border-collapse text-left text-xs">
      <thead class="sticky top-0 z-10 bg-slate-900/95 text-[11px] uppercase tracking-wider text-slate-400">
        <tr class="border-b border-slate-800">
          {#each visibleColumns as col (col.key)}
            <th
              draggable="true"
              ondragstart={() => (draggingColKey = col.key)}
              ondragover={(e) => e.preventDefault()}
              ondrop={() => dropColumnOn(col.key)}
              ondragend={() => (draggingColKey = null)}
              class={`relative px-3 py-2 font-medium select-none ${col.align === 'right' ? 'text-right' : 'text-left'}`}
            >
              <div class={`inline-flex items-center gap-1 ${col.align === 'right' ? 'justify-end' : 'justify-start'}`}>
                <button
                  type="button"
                  onclick={() => toggleSort(col.key)}
                  class="inline-flex items-center gap-1 hover:text-slate-200"
                >
                  {col.label}
                  {#if sortKey === col.key}
                    {#if sortDir === 'asc'}
                      <ArrowUp class="h-3 w-3 text-sky-400" />
                    {:else}
                      <ArrowDown class="h-3 w-3 text-sky-400" />
                    {/if}
                  {/if}
                </button>
                <button
                  type="button"
                  onclick={() => {
                    activeFilterKey = activeFilterKey === col.key ? null : col.key;
                    filterSearch = '';
                    columnsOpen = false;
                    exportOpen = false;
                  }}
                  aria-label={`Filter ${col.label}`}
                  class={`rounded p-0.5 transition-colors ${
                    isColumnFilterActive(col.key)
                      ? 'text-sky-400 hover:bg-sky-500/20'
                      : 'text-slate-500 hover:bg-slate-800 hover:text-slate-200'
                  }`}
                >
                  <ListFilter class="h-3 w-3" />
                </button>
              </div>

              {#if activeFilterKey === col.key}
                {#if col.timestampValue}
                  <div class="absolute left-0 top-full z-30 mt-1 w-72 rounded-lg border border-slate-700 bg-slate-900 p-3 text-left font-normal normal-case tracking-normal text-slate-200 shadow-2xl">
                    <div class="mb-2 flex items-center justify-between gap-2">
                      <span class="text-[11px] font-semibold text-slate-200">{col.label} range (local)</span>
                      {#if isDateRangeActive(dateRangeFilters[col.key])}
                        <button
                          type="button"
                          onclick={() => clearColFilter(col.key)}
                          class="rounded px-1.5 py-0.5 text-[10px] text-sky-400 hover:bg-slate-800"
                        >
                          Clear
                        </button>
                      {/if}
                    </div>
                    <div class="space-y-2.5 text-[11px]">
                      <div class="space-y-1">
                        <div class="text-[10px] font-medium uppercase tracking-wider text-slate-400">From</div>
                        <div class="grid grid-cols-2 gap-1.5">
                          <input
                            type="date"
                            aria-label="From date"
                            value={dateRangeFilters[col.key]?.fromDate ?? ''}
                            oninput={(e) => updateDateRange(col.key, { fromDate: (e.currentTarget as HTMLInputElement).value })}
                            class="w-full px-1.5 py-1 font-mono text-[11px]"
                          />
                          <input
                            type="time"
                            step="1"
                            aria-label="From time"
                            value={dateRangeFilters[col.key]?.fromTime ?? ''}
                            oninput={(e) => updateDateRange(col.key, { fromTime: (e.currentTarget as HTMLInputElement).value })}
                            class="w-full px-1.5 py-1 font-mono text-[11px]"
                          />
                        </div>
                      </div>
                      <div class="space-y-1">
                        <div class="text-[10px] font-medium uppercase tracking-wider text-slate-400">Till</div>
                        <div class="grid grid-cols-2 gap-1.5">
                          <input
                            type="date"
                            aria-label="Till date"
                            value={dateRangeFilters[col.key]?.tillDate ?? ''}
                            oninput={(e) => updateDateRange(col.key, { tillDate: (e.currentTarget as HTMLInputElement).value })}
                            class="w-full px-1.5 py-1 font-mono text-[11px]"
                          />
                          <input
                            type="time"
                            step="1"
                            aria-label="Till time"
                            value={dateRangeFilters[col.key]?.tillTime ?? ''}
                            oninput={(e) => updateDateRange(col.key, { tillTime: (e.currentTarget as HTMLInputElement).value })}
                            class="w-full px-1.5 py-1 font-mono text-[11px]"
                          />
                        </div>
                      </div>
                      <div class="flex flex-wrap items-center gap-1 border-t border-slate-800 pt-2">
                        <button
                          type="button"
                          onclick={() => applyDatePreset(col.key, '15m')}
                          class="rounded border border-slate-700 bg-slate-800 px-2 py-0.5 text-[10px] text-slate-300 hover:bg-slate-700 hover:text-white"
                        >
                          Last 15m
                        </button>
                        <button
                          type="button"
                          onclick={() => applyDatePreset(col.key, '1h')}
                          class="rounded border border-slate-700 bg-slate-800 px-2 py-0.5 text-[10px] text-slate-300 hover:bg-slate-700 hover:text-white"
                        >
                          Last 1h
                        </button>
                        <button
                          type="button"
                          onclick={() => applyDatePreset(col.key, '24h')}
                          class="rounded border border-slate-700 bg-slate-800 px-2 py-0.5 text-[10px] text-slate-300 hover:bg-slate-700 hover:text-white"
                        >
                          Last 24h
                        </button>
                        <button
                          type="button"
                          onclick={() => applyDatePreset(col.key, 'today')}
                          class="rounded border border-slate-700 bg-slate-800 px-2 py-0.5 text-[10px] text-slate-300 hover:bg-slate-700 hover:text-white"
                        >
                          Today
                        </button>
                      </div>
                    </div>
                  </div>
                {:else}
                  <div class="absolute left-0 top-full z-30 mt-1 w-56 rounded-lg border border-slate-700 bg-slate-900 p-2 text-left font-normal normal-case tracking-normal text-slate-200 shadow-2xl">
                    <div class="mb-1.5 flex items-center justify-between gap-1">
                      <input
                        type="text"
                        bind:value={filterSearch}
                        placeholder={`Filter ${col.label}...`}
                        class="w-full px-2 py-1 text-[11px]"
                      />
                      {#if (colFilters[col.key]?.length ?? 0) > 0}
                        <button
                          type="button"
                          onclick={() => clearColFilter(col.key)}
                          class="shrink-0 rounded px-1.5 py-1 text-[10px] text-sky-400 hover:bg-slate-800"
                        >
                          Clear
                        </button>
                      {/if}
                    </div>
                    <div class="max-h-48 space-y-0.5 overflow-y-auto">
                      {#each distinctValuesFor(col.key) as item (item.value)}
                        <label class="flex cursor-pointer items-center justify-between gap-2 rounded px-1.5 py-1 text-[11px] hover:bg-slate-800/80">
                          <span class="flex min-w-0 items-center gap-1.5">
                            <input
                              type="checkbox"
                              checked={(colFilters[col.key] ?? []).includes(item.value)}
                              onchange={() => toggleColFilterValue(col.key, item.value)}
                              class="h-3.5 w-3.5 shrink-0"
                            />
                            <TerminalSwatch color={item.swatch} size="xs" />
                            <span class="truncate">{item.value}</span>
                          </span>
                          <span class="shrink-0 font-mono text-[10px] text-slate-500">{item.count}</span>
                        </label>
                      {/each}
                    </div>
                  </div>
                {/if}
              {/if}
            </th>
          {/each}
        </tr>
      </thead>
      <tbody class="divide-y divide-slate-800/70">
        {#if filtered.length === 0}
          <tr>
            <td colspan={visibleColumns.length} class="px-4 py-8 text-center text-slate-500">
              {emptyText}
            </td>
          </tr>
        {:else}
          {#each renderedRows as entry, rowIdx (`${entry.key}-${rowIdx}`)}
            <tr
              onclick={() => onSelect?.(entry.row)}
              class={`transition-colors ${onSelect ? 'cursor-pointer' : ''} ${
                entry.selected
                  ? 'bg-sky-500/15 text-white'
                  : entry.muted
                    ? 'text-slate-500 hover:bg-slate-800/60'
                    : 'hover:bg-slate-800/60'
              }`}
            >
              {#each entry.cells as item (item.col.key)}
                <td
                  class={`px-3 py-2 whitespace-nowrap ${item.col.mono ? 'font-mono tabular-nums' : ''} ${
                    item.col.align === 'right' ? 'text-right' : 'text-left'
                  }`}
                >
                  {#if item.cell.kind === 'badge'}
                    <span
                      class={`inline-flex rounded-full border px-2 py-0.5 text-[11px] font-medium ${badgeTone[item.cell.tone]} ${
                        entry.muted ? 'opacity-65' : ''
                      }`}
                    >
                      {item.cell.label}
                    </span>
                  {:else if item.cell.kind === 'link'}
                    <button
                      type="button"
                      title={item.cell.title}
                      onclick={(e) => {
                        e.stopPropagation();
                        if (item.cell.kind === 'link') item.cell.onClick();
                      }}
                      class={`inline-flex items-center gap-1.5 underline-offset-2 hover:underline ${
                        entry.muted ? 'text-slate-400 hover:text-sky-300' : 'text-sky-400 hover:text-sky-300'
                      }`}
                    >
                      <TerminalSwatch color={item.cell.swatch} /><span>{item.cell.label}</span>{#if item.cell.secondary}<span class="font-mono text-[11px] text-slate-400 no-underline">{item.cell.secondary}</span>{/if}
                    </button>
                  {:else if item.cell.kind === 'zero'}
                    <span class="text-slate-500">-</span>
                  {:else if item.cell.swatch}
                    <span class="inline-flex items-center gap-1.5"><TerminalSwatch color={item.cell.swatch} /><span>{item.cell.text}</span></span>
                  {:else}
                    {item.cell.text}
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

<script lang="ts">
  import { RefreshCw } from '@lucide/svelte';
  import type { RecorderEntry, RecorderFileInfo, RecorderStatus, TableColumn } from '../../types';
  import { api } from '../api';
  import { formatBytes, formatTimestamp } from '../format';
  import { t } from '../i18n.svelte';
  import DataTable from './DataTable.svelte';
  import StatusBadge from './StatusBadge.svelte';

  interface Props {
    isAdmin: boolean;
    onNotify: (tone: 'ok' | 'error', text: string) => void;
  }

  let { isAdmin, onNotify }: Props = $props();

  let status = $state<RecorderStatus | null>(null);
  let files = $state<RecorderFileInfo[]>([]);
  let entries = $state<RecorderEntry[]>([]);
  let selectedFile = $state('');
  let dirFilter = $state('');
  let loading = $state(false);
  let saving = $state(false);

  const columns: TableColumn<RecorderEntry>[] = [
    { key: 'ts', label: 'Timestamp', mono: true, value: (e) => formatTimestamp(e.ts_utc) },
    {
      key: 'dir',
      label: 'Dir',
      mono: true,
      value: (e) => e.dir,
      badge: (e) => (e.dir === 'rx' ? { tone: 'info', label: 'RX' } : { tone: 'warn', label: 'TX' })
    },
    { key: 'peer', label: 'Peer', mono: true, value: (e) => e.peer },
    { key: 'type', label: 'Blk', mono: true, align: 'right', value: (e) => `0x${e.block_type.toString(16).padStart(2, '0')}` },
    { key: 'seq', label: 'Seq', mono: true, align: 'right', value: (e) => e.seq, sortValue: (e) => e.seq },
    { key: 'len', label: 'Len', mono: true, align: 'right', value: (e) => e.len, sortValue: (e) => e.len },
    { key: 'hex', label: 'Raw Hex', mono: true, value: (e) => e.raw_hex }
  ];

  async function loadAll() {
    loading = true;
    try {
      const [st, fl] = await Promise.all([api.recordingStatus(), api.recordingFiles()]);
      status = st;
      files = fl;
      await loadEntries();
    } catch (err) {
      onNotify('error', err instanceof Error ? err.message : 'Failed to load recorder state');
    } finally {
      loading = false;
    }
  }

  async function loadEntries() {
    try {
      entries = await api.recordingEntries({
        file: selectedFile || undefined,
        dir: dirFilter || undefined,
        limit: 200
      });
    } catch (err) {
      onNotify('error', err instanceof Error ? err.message : 'Failed to load recorded frames');
    }
  }

  async function toggleEnabled() {
    if (!status || !isAdmin) return;
    saving = true;
    try {
      status = await api.setRecordingConfig({ enabled: !status.enabled });
      onNotify('ok', `Raw I/O recorder ${status.enabled ? 'enabled' : 'disabled'}.`);
    } catch (err) {
      onNotify('error', err instanceof Error ? err.message : 'Failed to toggle recorder');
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
      <h1 class="text-base font-semibold text-slate-100">{t('recorder.title')}</h1>
      <p class="text-xs text-slate-400">{t('recorder.subtitle')}</p>
    </div>
    <div class="flex items-center gap-2 text-xs">
      {#if status}
        <StatusBadge tone={status.enabled ? 'ok' : 'muted'} label={status.enabled ? 'Recording' : 'Stopped'} dot />
        <span class="font-mono text-[11px] text-slate-400">
          {formatBytes(status.current_bytes)} / {formatBytes(status.max_bytes)} · {status.entries_recorded} frames
        </span>
      {/if}
      {#if isAdmin && status}
        <button
          type="button"
          disabled={saving}
          onclick={toggleEnabled}
          class="rounded border border-slate-700 bg-slate-800 px-2.5 py-1 text-slate-200 hover:bg-slate-700 disabled:opacity-50"
        >
          {status.enabled ? 'Stop Recording' : 'Start Recording'}
        </button>
      {/if}
      <button
        type="button"
        onclick={loadAll}
        disabled={loading}
        class="rounded border border-slate-700 bg-slate-900 p-1.5 text-slate-300 hover:bg-slate-800"
        aria-label="Refresh recorder"
      >
        <RefreshCw class="h-3.5 w-3.5" />
      </button>
    </div>
  </div>

  <div class="flex flex-wrap items-center gap-2 text-xs">
    <select bind:value={selectedFile} onchange={() => void loadEntries()} aria-label="Capture segment" class="px-2.5 py-1 text-xs">
      <option value="">Latest segment</option>
      {#each files as f (f.name)}
        <option value={f.name}>{f.name} ({formatBytes(f.size_bytes)})</option>
      {/each}
    </select>
    <select bind:value={dirFilter} onchange={() => void loadEntries()} aria-label="Direction filter" class="px-2.5 py-1 text-xs">
      <option value="">All directions</option>
      <option value="rx">RX only</option>
      <option value="tx">TX only</option>
    </select>
  </div>

  <DataTable
    rows={entries}
    {columns}
    rowKey={(e) => `${e.ts_utc}-${e.dir}-${e.peer}-${e.seq}-${e.len}`}
    searchPlaceholder="Filter frames by peer, hex payload, seq..."
    exportName="seki-recorder"
    emptyText="No captured wire frames in this segment."
  />
</div>

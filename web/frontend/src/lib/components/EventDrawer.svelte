<script lang="ts">
  import { ChevronDown, ChevronUp, Pause, Play, Radio, Trash2 } from '@lucide/svelte';
  import type { DaemonEvent } from '../../types';
  import { filterDaemonEvents } from '../sse';
  import { formatTimestamp } from '../format';
  import { t } from '../i18n.svelte';

  interface Props {
    open: boolean;
    onToggle: () => void;
    events: DaemonEvent[];
    connectionState: 'connecting' | 'connected' | 'disconnected';
    paused: boolean;
    onTogglePause: () => void;
    onClear: () => void;
  }

  let { open, onToggle, events, connectionState, paused, onTogglePause, onClear }: Props = $props();

  let minLevel = $state('info');
  let component = $state('');
  let height = $state(176);
  let resizing = $state(false);

  const HEIGHT_STORAGE_KEY = 'sekiweb.drawerHeight';
  const MIN_DRAWER_HEIGHT = 110;
  const MAX_DRAWER_HEIGHT = 520;

  $effect(() => {
    try {
      const saved = Number(localStorage.getItem(HEIGHT_STORAGE_KEY));
      if (Number.isFinite(saved) && saved >= MIN_DRAWER_HEIGHT && saved <= MAX_DRAWER_HEIGHT) {
        height = saved;
      }
    } catch {
      // Ignore storage errors.
    }
  });

  function startResize(e: PointerEvent) {
    e.preventDefault();
    resizing = true;
    const startY = e.clientY;
    const startHeight = height;
    const onMove = (ev: PointerEvent) => {
      const next = Math.min(MAX_DRAWER_HEIGHT, Math.max(MIN_DRAWER_HEIGHT, startHeight + (startY - ev.clientY)));
      height = next;
    };
    const onUp = () => {
      resizing = false;
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
      try {
        localStorage.setItem(HEIGHT_STORAGE_KEY, String(Math.round(height)));
      } catch {
        // Ignore storage errors.
      }
    };
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', onUp);
  }

  const visible = $derived(filterDaemonEvents(events, minLevel, component).slice(-200).reverse());

  function levelColor(lvl: string): string {
    switch (lvl.toUpperCase()) {
      case 'ERROR':
        return 'text-rose-400';
      case 'WARN':
      case 'WARNING':
        return 'text-amber-400';
      case 'DEBUG':
        return 'text-slate-400';
      default:
        return 'text-sky-400';
    }
  }
</script>

<div class="relative border-t border-slate-800 bg-slate-900/95">
  {#if open}
    <div
      role="separator"
      aria-orientation="horizontal"
      aria-label="Resize live monitor drawer"
      title="Drag to resize monitor height"
      onpointerdown={startResize}
      class={`absolute left-0 right-0 top-0 h-1.5 -translate-y-1/2 cursor-row-resize transition-colors ${
        resizing ? 'bg-sky-400' : 'hover:bg-sky-500/60'
      }`}
    ></div>
  {/if}
  <div class="flex items-center justify-between px-3 py-1.5 text-xs">
    <button
      type="button"
      onclick={onToggle}
      class="inline-flex items-center gap-2 font-medium text-slate-200 hover:text-white"
    >
      <Radio class={`h-3.5 w-3.5 ${connectionState === 'connected' ? 'text-emerald-400' : connectionState === 'connecting' ? 'text-amber-400' : 'text-rose-400'}`} />
      <span>{t('drawer.title')}</span>
      <span class="rounded bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] tabular-nums text-slate-400">{events.length}</span>
      {#if open}
        <ChevronDown class="h-3.5 w-3.5 text-slate-400" />
      {:else}
        <ChevronUp class="h-3.5 w-3.5 text-slate-400" />
      {/if}
    </button>

    {#if open}
      <div class="flex items-center gap-2">
        <select bind:value={minLevel} aria-label="Minimum log level" class="px-2 py-0.5 text-[11px]">
          <option value="debug">debug</option>
          <option value="info">info</option>
          <option value="warn">warn</option>
          <option value="error">error</option>
        </select>
        <input
          type="text"
          bind:value={component}
          placeholder={t('drawer.componentPlaceholder')}
          aria-label="Filter by component"
          class="w-32 px-2 py-0.5 text-[11px]"
        />
        <button
          type="button"
          onclick={onTogglePause}
          class="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-800 px-2 py-0.5 text-[11px] text-slate-200 hover:bg-slate-700"
        >
          {#if paused}
            <Play class="h-3 w-3 text-emerald-400" /> {t('drawer.resume')}
          {:else}
            <Pause class="h-3 w-3 text-amber-400" /> {t('drawer.pause')}
          {/if}
        </button>
        <button
          type="button"
          onclick={onClear}
          class="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-800 px-2 py-0.5 text-[11px] text-slate-300 hover:bg-slate-700"
        >
          <Trash2 class="h-3 w-3" /> {t('drawer.clear')}
        </button>
      </div>
    {/if}
  </div>

  {#if open}
    <div
      style={`height: ${height}px;`}
      class="overflow-y-auto border-t border-slate-800 bg-slate-950 px-3 py-1.5 font-mono text-[11px]"
    >
      {#if visible.length === 0}
        <div class="py-6 text-center text-slate-500">{t('drawer.empty')}</div>
      {:else}
        {#each visible as ev, idx (`${ev.seq}-${ev.timestamp}-${idx}`)}
          <div class="flex gap-2 border-b border-slate-900 py-0.5 leading-snug">
            <span class="shrink-0 tabular-nums text-slate-500">{formatTimestamp(ev.timestamp)}</span>
            <span class={`w-12 shrink-0 uppercase ${levelColor(ev.level)}`}>{ev.level}</span>
            <span class="w-24 shrink-0 truncate text-slate-400">{ev.component || '-'}</span>
            <span class="min-w-0 flex-1 break-all text-slate-200">{ev.message}</span>
          </div>
        {/each}
      {/if}
    </div>
  {/if}
</div>

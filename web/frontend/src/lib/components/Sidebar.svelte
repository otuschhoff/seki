<script lang="ts">
  import {
    Activity,
    Building2,
    Cpu,
    Database,
    DoorOpen,
    FileClock,
    IdCard,
    Layers,
    ListChecks,
    Radio,
    Route,
    Search,
    Shield,
    Users
  } from '@lucide/svelte';
  import type { NavSection } from '../../types';

  interface Props {
    active: NavSection;
    onNavigate: (section: NavSection) => void;
    onOpenPalette: () => void;
    counts: {
      terminals: number;
      terminalsOnline: number;
      doors: number;
      groups: number;
      companies: number;
      badges: number;
      orders: number;
    };
    version?: string;
  }

  let { active, onNavigate, onOpenPalette, counts, version = '' }: Props = $props();

  const STORAGE_KEY = 'sekiweb.sidebarWidth';
  const MIN_WIDTH = 208;
  const MAX_WIDTH = 520;

  let width = $state(240);
  let resizing = $state(false);

  $effect(() => {
    try {
      const saved = Number(localStorage.getItem(STORAGE_KEY));
      if (Number.isFinite(saved) && saved >= MIN_WIDTH && saved <= MAX_WIDTH) {
        width = saved;
      }
    } catch {
      // Ignore storage access failures.
    }
  });

  function startResize(e: PointerEvent) {
    e.preventDefault();
    resizing = true;
    const onMove = (ev: PointerEvent) => {
      const next = Math.min(MAX_WIDTH, Math.max(MIN_WIDTH, ev.clientX));
      width = next;
    };
    const onUp = () => {
      resizing = false;
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
      try {
        localStorage.setItem(STORAGE_KEY, String(width));
      } catch {
        // Ignore storage errors.
      }
    };
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', onUp);
  }

  const sections: Array<{
    group: string;
    items: Array<{ id: NavSection; label: string; icon: typeof Activity; badge?: () => string }>;
  }> = [
    {
      group: 'Overview',
      items: [
        { id: 'dashboard', label: 'Dashboard', icon: Activity },
        { id: 'user-trace', label: 'User Trace', icon: Route }
      ]
    },
    {
      group: 'Objects',
      items: [
        { id: 'terminals', label: 'Terminals', icon: Cpu, badge: () => `${counts.terminalsOnline}/${counts.terminals}` },
        { id: 'doors', label: 'Doors', icon: DoorOpen, badge: () => String(counts.doors) },
        { id: 'groups', label: 'Access Groups', icon: Users, badge: () => String(counts.groups) },
        { id: 'companies', label: 'Companies', icon: Building2, badge: () => String(counts.companies) },
        { id: 'badges', label: 'Badges', icon: IdCard, badge: () => String(counts.badges) }
      ]
    },
    {
      group: 'Operations',
      items: [
        { id: 'orders', label: 'Orders', icon: ListChecks, badge: () => String(counts.orders) },
        { id: 'database', label: 'SQL & Sync', icon: Database }
      ]
    },
    {
      group: 'Diagnostics',
      items: [
        { id: 'audit', label: 'Audit Trail', icon: FileClock },
        { id: 'recorder', label: 'Raw I/O Recorder', icon: Radio }
      ]
    }
  ];
</script>

<aside
  style={`width: ${width}px;`}
  class="relative flex shrink-0 flex-col border-r border-slate-800 bg-slate-900/90"
>
  <div class="flex items-center gap-2 border-b border-slate-800 px-3.5 py-3">
    <div class="flex h-7 w-7 items-center justify-center rounded-lg bg-sky-500/15 text-sky-400 ring-1 ring-sky-500/30">
      <Shield class="h-4 w-4" />
    </div>
    <div class="min-w-0 flex-1">
      <div class="truncate text-sm font-semibold tracking-tight text-slate-100">seki</div>
      <div class="truncate font-mono text-[10px] text-slate-400">{version || 'access console'}</div>
    </div>
  </div>

  <div class="px-2.5 pt-2.5">
    <button
      type="button"
      onclick={onOpenPalette}
      class="flex w-full items-center justify-between rounded-md border border-slate-700/80 bg-slate-950/70 px-2.5 py-1.5 text-xs text-slate-400 hover:border-sky-500/50 hover:text-slate-200"
    >
      <span class="inline-flex items-center gap-2">
        <Search class="h-3.5 w-3.5" />
        Jump to...
      </span>
      <kbd class="rounded border border-slate-700 bg-slate-900 px-1.5 py-0.5 font-mono text-[10px] text-slate-400">Ctrl K</kbd>
    </button>
  </div>

  <nav class="flex-1 space-y-4 overflow-y-auto px-2.5 py-3" aria-label="Primary navigation">
    {#each sections as sec (sec.group)}
      <div>
        <div class="mb-1 px-2 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
          {sec.group}
        </div>
        <div class="space-y-0.5">
          {#each sec.items as item (item.id)}
            <button
              type="button"
              onclick={() => onNavigate(item.id)}
              class={`flex w-full items-center justify-between rounded-md px-2.5 py-1.5 text-xs font-medium transition-colors ${
                active === item.id
                  ? 'bg-sky-500/15 text-sky-300 ring-1 ring-inset ring-sky-500/30'
                  : 'text-slate-300 hover:bg-slate-800/70 hover:text-slate-100'
              }`}
            >
              <span class="inline-flex items-center gap-2 truncate">
                <item.icon class="h-3.5 w-3.5 shrink-0" />
                <span class="truncate">{item.label}</span>
              </span>
              {#if item.badge}
                <span class="ml-2 rounded bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] tabular-nums text-slate-400">
                  {item.badge()}
                </span>
              {/if}
            </button>
          {/each}
        </div>
      </div>
    {/each}
  </nav>

  <div class="flex items-center gap-1.5 border-t border-slate-800 px-3 py-2 text-[11px] text-slate-500">
    <Layers class="h-3 w-3" />
    <span class="truncate">sekiweb BFF</span>
  </div>

  <div
    role="separator"
    aria-orientation="vertical"
    aria-label="Resize sidebar"
    title="Drag to resize sidebar (double-click to reset)"
    onpointerdown={startResize}
    ondblclick={() => {
      width = 240;
      try {
        localStorage.setItem(STORAGE_KEY, '240');
      } catch {
        // Ignore storage errors.
      }
    }}
    class={`absolute right-0 top-0 h-full w-1.5 cursor-col-resize transition-colors ${
      resizing ? 'bg-sky-400' : 'hover:bg-sky-500/60'
    }`}
  ></div>
</aside>

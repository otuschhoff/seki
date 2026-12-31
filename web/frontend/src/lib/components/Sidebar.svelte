<script lang="ts">
  import {
    Activity,
    Building2,
    Cog,
    Cpu,
    Database,
    DoorOpen,
    FileClock,
    IdCard,
    ListChecks,
    Radio,
    Route,
    Search,
    ShieldCheck,
    Users
  } from '@lucide/svelte';
  import type { NavSection } from '../../types';
  import { t, type TranslationKey } from '../i18n.svelte';
  import SekiLogo from './SekiLogo.svelte';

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
      pending: number;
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
    groupKey: TranslationKey;
    items: Array<{ id: NavSection; labelKey: TranslationKey; icon: typeof Activity; badge?: () => string }>;
  }> = [
    {
      groupKey: 'nav.group.overview',
      items: [
        { id: 'dashboard', labelKey: 'nav.dashboard', icon: Activity },
        { id: 'user-trace', labelKey: 'nav.userTrace', icon: Route }
      ]
    },
    {
      groupKey: 'nav.group.objects',
      items: [
        { id: 'terminals', labelKey: 'nav.terminals', icon: Cpu, badge: () => `${counts.terminalsOnline}/${counts.terminals}` },
        { id: 'doors', labelKey: 'nav.doors', icon: DoorOpen, badge: () => String(counts.doors) },
        { id: 'groups', labelKey: 'nav.groups', icon: Users, badge: () => String(counts.groups) },
        { id: 'companies', labelKey: 'nav.companies', icon: Building2, badge: () => String(counts.companies) },
        { id: 'badges', labelKey: 'nav.badges', icon: IdCard, badge: () => String(counts.badges) }
      ]
    },
    {
      groupKey: 'nav.group.operations',
      items: [
        { id: 'pending', labelKey: 'nav.pending', icon: ShieldCheck, badge: () => (counts.pending > 0 ? String(counts.pending) : '') },
        { id: 'jobs', labelKey: 'nav.jobs', icon: Cog },
        { id: 'orders', labelKey: 'nav.orders', icon: ListChecks, badge: () => String(counts.orders) },
        { id: 'database', labelKey: 'nav.database', icon: Database }
      ]
    },
    {
      groupKey: 'nav.group.diagnostics',
      items: [
        { id: 'audit', labelKey: 'nav.audit', icon: FileClock },
        { id: 'recorder', labelKey: 'nav.recorder', icon: Radio }
      ]
    }
  ];
</script>

<aside
  style={`width: ${width}px;`}
  class="relative flex shrink-0 flex-col border-r border-slate-800 bg-slate-900/90"
>
  <div class="flex items-center gap-2.5 border-b border-slate-800 px-3.5 py-3">
    <SekiLogo class="h-8 w-8 shrink-0" />
    <div class="min-w-0 flex-1">
      <div class="truncate text-sm font-semibold tracking-tight text-slate-100">seki</div>
      <div class="truncate font-mono text-[10px] text-slate-400">{version || t('nav.consoleSubtitle')}</div>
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
        {t('nav.jumpTo')}
      </span>
      <kbd class="rounded border border-slate-700 bg-slate-900 px-1.5 py-0.5 font-mono text-[10px] text-slate-400">Ctrl K</kbd>
    </button>
  </div>

  <nav class="flex-1 space-y-4 overflow-y-auto px-2.5 py-3" aria-label="Primary navigation">
    {#each sections as sec (sec.groupKey)}
      <div>
        <div class="mb-1 px-2 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
          {t(sec.groupKey)}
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
                <span class="truncate">{t(item.labelKey)}</span>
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

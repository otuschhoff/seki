<script lang="ts">
  import { ListFilter } from '@lucide/svelte';
  import TerminalSwatch from './TerminalSwatch.svelte';

  export interface FilterOption {
    value: string;
    label: string;
    meta?: string;
    swatch?: string | null;
  }

  interface Props {
    label: string;
    placeholder?: string;
    options: FilterOption[];
    selected: string[];
    onChange: (next: string[]) => void;
    testId?: string;
  }

  let {
    label,
    placeholder = 'Filter options...',
    options,
    selected,
    onChange,
    testId
  }: Props = $props();

  let open = $state(false);
  let search = $state('');
  let rootEl = $state<HTMLElement | null>(null);

  $effect(() => {
    if (!open) return;
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (target && rootEl && !rootEl.contains(target)) {
        open = false;
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') open = false;
    };
    window.addEventListener('pointerdown', onPointerDown);
    window.addEventListener('keydown', onKeyDown);
    return () => {
      window.removeEventListener('pointerdown', onPointerDown);
      window.removeEventListener('keydown', onKeyDown);
    };
  });

  const visibleOptions = $derived.by(() => {
    const q = search.trim().toLowerCase();
    if (!q) return options;
    return options.filter(
      (opt) =>
        opt.label.toLowerCase().includes(q) ||
        opt.value.toLowerCase().includes(q) ||
        (opt.meta ?? '').toLowerCase().includes(q)
    );
  });

  function toggle(val: string) {
    const next = selected.includes(val) ? selected.filter((v) => v !== val) : [...selected, val];
    onChange(next);
  }
</script>

<div bind:this={rootEl} class="relative">
  <button
    type="button"
    onclick={() => {
      open = !open;
      search = '';
    }}
    data-testid={testId}
    class={`inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1.5 text-xs ${
      selected.length > 0
        ? 'border-sky-500/50 bg-sky-500/15 text-sky-300'
        : 'border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'
    }`}
  >
    <ListFilter class="h-3.5 w-3.5" />
    {label}{#if selected.length > 0}{' '}({selected.length}){/if}
  </button>

  {#if open}
    <div class="absolute right-0 top-full z-30 mt-1 w-72 rounded-lg border border-slate-700 bg-slate-900 p-2 text-xs shadow-2xl">
      <div class="mb-1.5 flex items-center gap-1.5">
        <input
          type="text"
          bind:value={search}
          {placeholder}
          aria-label={placeholder}
          class="w-full px-2 py-1 text-[11px]"
        />
        {#if selected.length > 0}
          <button
            type="button"
            onclick={() => onChange([])}
            class="shrink-0 rounded px-1.5 py-1 text-[10px] text-sky-400 hover:bg-slate-800"
          >
            Clear
          </button>
        {/if}
      </div>
      <div class="max-h-60 space-y-0.5 overflow-y-auto">
        {#if visibleOptions.length === 0}
          <div class="px-2 py-3 text-center text-[11px] text-slate-500">No matches</div>
        {:else}
          {#each visibleOptions as opt (opt.value)}
            <label class="flex cursor-pointer items-center justify-between gap-2 rounded px-1.5 py-1 text-[11px] text-slate-200 hover:bg-slate-800/80">
              <span class="flex min-w-0 items-center gap-1.5">
                <input
                  type="checkbox"
                  checked={selected.includes(opt.value)}
                  onchange={() => toggle(opt.value)}
                  class="h-3.5 w-3.5 shrink-0"
                />
                <TerminalSwatch color={opt.swatch} size="xs" />
                <span class="truncate">{opt.label}</span>
              </span>
              {#if opt.meta}
                <span class="shrink-0 font-mono text-[10px] text-slate-500">{opt.meta}</span>
              {/if}
            </label>
          {/each}
        {/if}
      </div>
    </div>
  {/if}
</div>

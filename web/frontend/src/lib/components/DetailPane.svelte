<script lang="ts">
  import type { Snippet } from 'svelte';

  interface Props {
    defaultWidth?: number;
    minWidth?: number;
    maxWidth?: number;
    storageKey?: string;
    children: Snippet;
  }

  let {
    defaultWidth = 540,
    minWidth = 260,
    maxWidth = 900,
    storageKey = 'sekiweb.detailWidth.v2',
    children
  }: Props = $props();

  const VIEWPORT_MIN_TABLE_WIDTH = 420;

  let width = $state(540);
  let resizing = $state(false);
  let initialized = false;

  function clamp(val: number): number {
    const viewportCap =
      typeof window !== 'undefined' && window.innerWidth > 0
        ? Math.max(minWidth, window.innerWidth - VIEWPORT_MIN_TABLE_WIDTH)
        : maxWidth;
    return Math.min(Math.min(maxWidth, viewportCap), Math.max(minWidth, val));
  }

  $effect(() => {
    if (initialized) return;
    initialized = true;
    width = clamp(defaultWidth);
    try {
      const saved = Number(localStorage.getItem(storageKey));
      if (Number.isFinite(saved) && saved >= minWidth) {
        width = clamp(saved);
      }
    } catch {
      // Ignore storage access errors.
    }
  });

  function startResize(e: PointerEvent) {
    e.preventDefault();
    resizing = true;
    const startX = e.clientX;
    const startWidth = width;

    const onMove = (ev: PointerEvent) => {
      // Dragging left increases the right-hand detail pane width.
      const delta = startX - ev.clientX;
      width = clamp(startWidth + delta);
    };
    const onUp = () => {
      resizing = false;
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
      try {
        localStorage.setItem(storageKey, String(Math.round(width)));
      } catch {
        // Ignore storage errors.
      }
    };
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', onUp);
  }

  function resetWidth() {
    width = clamp(defaultWidth);
    try {
      localStorage.setItem(storageKey, String(Math.round(width)));
    } catch {
      // Ignore storage errors.
    }
  }
</script>

<div class="flex min-h-0 shrink-0">
  <div
    role="separator"
    aria-orientation="vertical"
    aria-label="Resize detail pane"
    title="Drag to resize (double-click to reset)"
    data-testid="detail-resizer"
    onpointerdown={startResize}
    ondblclick={resetWidth}
    class={`mx-0.5 w-1.5 shrink-0 cursor-col-resize rounded-full transition-colors ${
      resizing ? 'bg-sky-400' : 'bg-transparent hover:bg-sky-500/60'
    }`}
  ></div>
  <aside
    style={`width: ${width}px;`}
    data-testid="detail-pane"
    class="flex min-h-0 shrink-0 flex-col overflow-y-auto rounded-lg border border-slate-800 bg-slate-900/80 p-4 text-xs"
  >
    {@render children()}
  </aside>
</div>

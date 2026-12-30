<script lang="ts">
  import { normalizeHexColor } from '../terminalColor';

  interface Props {
    color?: string | null;
    size?: 'xs' | 'sm' | 'md';
    title?: string;
  }

  let { color = null, size = 'sm', title }: Props = $props();

  // Defense-in-depth: only ever allow canonical #rrggbb hex into inline CSS.
  const safeColor = $derived(normalizeHexColor(color));

  const sizeClass: Record<'xs' | 'sm' | 'md', string> = {
    xs: 'h-2 w-2 rounded-[2px]',
    sm: 'h-2.5 w-2.5 rounded-[3px]',
    md: 'h-3 w-3 rounded-[3px]'
  };
</script>

{#if safeColor}
  <span
    data-testid="terminal-swatch"
    class={`inline-block shrink-0 ring-1 ring-inset ring-white/25 ${sizeClass[size]}`}
    style:background-color={safeColor}
    {title}
    aria-hidden="true"
  ></span>
{/if}

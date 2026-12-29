<script lang="ts">
  interface Props {
    tone?: 'ok' | 'warn' | 'error' | 'info' | 'muted';
    label: string;
    dot?: boolean;
  }

  let { tone = 'muted', label, dot = false }: Props = $props();

  const styles: Record<string, string> = {
    ok: 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300',
    warn: 'border-amber-500/30 bg-amber-500/10 text-amber-300',
    error: 'border-rose-500/30 bg-rose-500/10 text-rose-300',
    info: 'border-sky-500/30 bg-sky-500/10 text-sky-300',
    muted: 'border-slate-700 bg-slate-800/70 text-slate-300'
  };

  const dotStyles: Record<string, string> = {
    ok: 'bg-emerald-400',
    warn: 'bg-amber-400',
    error: 'bg-rose-400',
    info: 'bg-sky-400',
    muted: 'bg-slate-400'
  };
</script>

<span class={`inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 text-[11px] font-medium leading-tight ${styles[tone]}`}>
  {#if dot}
    <span class={`h-1.5 w-1.5 rounded-full ${dotStyles[tone]}`}></span>
  {/if}
  {label}
</span>

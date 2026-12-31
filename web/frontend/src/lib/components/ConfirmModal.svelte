<script lang="ts">
  import { AlertTriangle, X } from '@lucide/svelte';
  import { t } from '../i18n.svelte';

  interface Props {
    open: boolean;
    title: string;
    message: string;
    confirmLabel?: string;
    danger?: boolean;
    requireText?: string;
    busy?: boolean;
    onConfirm: () => void | Promise<void>;
    onCancel: () => void;
  }

  let {
    open,
    title,
    message,
    confirmLabel,
    danger = false,
    requireText,
    busy = false,
    onConfirm,
    onCancel
  }: Props = $props();

  let typed = $state('');

  $effect(() => {
    if (!open) typed = '';
  });

  const canSubmit = $derived(!busy && (!requireText || typed.trim() === requireText));
</script>

{#if open}
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/75 p-4 backdrop-blur-xs"
    role="dialog"
    aria-modal="true"
    aria-labelledby="confirm-modal-title"
  >
    <div class="w-full max-w-md rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
      <div class="flex items-center justify-between border-b border-slate-800 px-4 py-3">
        <div class="flex items-center gap-2">
          <AlertTriangle class={`h-4 w-4 ${danger ? 'text-rose-400' : 'text-amber-400'}`} />
          <h2 id="confirm-modal-title" class="text-sm font-semibold text-slate-100">{title}</h2>
        </div>
        <button type="button" onclick={onCancel} class="rounded p-1 text-slate-400 hover:bg-slate-800 hover:text-slate-100" aria-label={t('common.close')}>
          <X class="h-4 w-4" />
        </button>
      </div>
      <div class="space-y-3 px-4 py-4 text-xs text-slate-300">
        <p class="leading-relaxed">{message}</p>
        {#if requireText}
          <label class="block space-y-1.5">
            <span class="text-slate-400">{t('common.typeToConfirm', { text: requireText })}</span>
            <input type="text" bind:value={typed} class="w-full px-2.5 py-1.5 font-mono text-xs" />
          </label>
        {/if}
      </div>
      <div class="flex justify-end gap-2 border-t border-slate-800 px-4 py-3">
        <button
          type="button"
          onclick={onCancel}
          disabled={busy}
          class="rounded border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-700 disabled:opacity-50"
        >
          {t('common.cancel')}
        </button>
        <button
          type="button"
          onclick={onConfirm}
          disabled={!canSubmit}
          class={`rounded px-3 py-1.5 text-xs font-medium text-white disabled:opacity-40 ${
            danger ? 'bg-rose-600 hover:bg-rose-500' : 'bg-sky-600 hover:bg-sky-500'
          }`}
        >
          {busy ? t('common.working') : (confirmLabel ?? t('common.confirm'))}
        </button>
      </div>
    </div>
  </div>
{/if}

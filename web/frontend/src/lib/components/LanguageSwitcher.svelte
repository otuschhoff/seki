<script lang="ts">
  import { Globe } from '@lucide/svelte';
  import { SUPPORTED_LOCALES, i18n, setLocale, t } from '../i18n.svelte';
</script>

<div
  role="group"
  aria-label={t('app.language')}
  data-testid="language-switcher"
  class="inline-flex items-center gap-0.5 rounded border border-slate-700/80 bg-slate-950/70 p-0.5 text-[11px]"
>
  <Globe class="mx-1 h-3 w-3 shrink-0 text-slate-400" aria-hidden="true" />
  {#each SUPPORTED_LOCALES as loc (loc.id)}
    <button
      type="button"
      onclick={() => setLocale(loc.id)}
      aria-pressed={i18n.locale === loc.id}
      title={loc.nativeLabel}
      data-testid={`lang-btn-${loc.id}`}
      class={`rounded px-1.5 py-0.5 font-mono font-medium transition-colors ${
        i18n.locale === loc.id
          ? 'bg-sky-500/20 text-sky-300 ring-1 ring-inset ring-sky-500/40'
          : 'text-slate-400 hover:bg-slate-800 hover:text-slate-200'
      }`}
    >
      {loc.short}
    </button>
  {/each}
</div>

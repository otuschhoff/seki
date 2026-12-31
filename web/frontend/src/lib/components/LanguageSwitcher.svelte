<script lang="ts">
  import { Globe } from '@lucide/svelte';
  import { SUPPORTED_LOCALES, i18n, setLocalePreference, t } from '../i18n.svelte';

  const detectedShort = $derived(
    SUPPORTED_LOCALES.find((l) => l.id === i18n.detected)?.short ?? 'EN'
  );
</script>

<div
  role="group"
  aria-label={t('app.language')}
  data-testid="language-switcher"
  class="inline-flex items-center gap-0.5 rounded border border-slate-700/80 bg-slate-950/70 p-0.5 text-[11px]"
>
  <Globe class="mx-1 h-3 w-3 shrink-0 text-slate-400" aria-hidden="true" />
  <button
    type="button"
    onclick={() => setLocalePreference('auto')}
    aria-pressed={i18n.preference === 'auto'}
    title={t('app.langAutoTitle', { locale: detectedShort })}
    data-testid="lang-btn-auto"
    class={`rounded px-1.5 py-0.5 font-medium transition-colors ${
      i18n.preference === 'auto'
        ? 'bg-sky-500/20 text-sky-300 ring-1 ring-inset ring-sky-500/40'
        : 'text-slate-400 hover:bg-slate-800 hover:text-slate-200'
    }`}
  >
    {t('app.langAuto')}
  </button>
  {#each SUPPORTED_LOCALES as loc (loc.id)}
    <button
      type="button"
      onclick={() => setLocalePreference(loc.id)}
      aria-pressed={i18n.preference === loc.id}
      title={loc.nativeLabel}
      data-testid={`lang-btn-${loc.id}`}
      class={`rounded px-1.5 py-0.5 font-mono font-medium transition-colors ${
        i18n.preference === loc.id
          ? 'bg-sky-500/20 text-sky-300 ring-1 ring-inset ring-sky-500/40'
          : i18n.preference === 'auto' && i18n.locale === loc.id
            ? 'text-slate-200 underline decoration-sky-400/70 underline-offset-2 hover:bg-slate-800'
            : 'text-slate-400 hover:bg-slate-800 hover:text-slate-200'
      }`}
    >
      {loc.short}
    </button>
  {/each}
</div>

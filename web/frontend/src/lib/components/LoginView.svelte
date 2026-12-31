<script lang="ts">
  import { KeyRound } from '@lucide/svelte';
  import type { AuthProviders } from '../../types';
  import { t } from '../i18n.svelte';
  import LanguageSwitcher from './LanguageSwitcher.svelte';
  import SekiLogo from './SekiLogo.svelte';

  interface Props {
    providers: AuthProviders | null;
    error?: string | null;
  }

  let { providers, error = null }: Props = $props();
</script>

<div class="relative flex h-screen w-screen items-center justify-center bg-slate-950 p-4">
  <div class="absolute right-4 top-4">
    <LanguageSwitcher />
  </div>
  <div class="w-full max-w-sm rounded-xl border border-slate-800 bg-slate-900 p-6 shadow-2xl">
    <div class="mb-5 flex items-center gap-3">
      <SekiLogo class="h-11 w-11 shrink-0" />
      <div>
        <h1 class="text-base font-semibold text-slate-100">{t('login.title')}</h1>
        <p class="text-xs text-slate-400">{t('login.subtitle')}</p>
      </div>
    </div>

    {#if error}
      <div class="mb-4 rounded-lg border border-rose-500/30 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">
        {error}
      </div>
    {/if}

    <div class="space-y-2.5">
      {#if !providers || providers.oidc}
        <a
          href="/auth/login"
          class="flex w-full items-center justify-center gap-2 rounded-lg bg-sky-600 px-4 py-2.5 text-xs font-medium text-white transition-colors hover:bg-sky-500"
        >
          <KeyRound class="h-4 w-4" />
          {t('login.oidc')}
        </a>
      {/if}

      {#if providers?.spnego}
        <a
          href="/auth/spnego"
          class="flex w-full items-center justify-center gap-2 rounded-lg border border-slate-700 bg-slate-800 px-4 py-2.5 text-xs font-medium text-slate-100 transition-colors hover:border-slate-600 hover:bg-slate-700"
        >
          <KeyRound class="h-4 w-4 text-sky-400" />
          {t('login.spnego')}
        </a>
      {/if}
    </div>

    <p class="mt-5 text-center text-[11px] text-slate-500">
      {t('login.footer')}
    </p>
  </div>
</div>

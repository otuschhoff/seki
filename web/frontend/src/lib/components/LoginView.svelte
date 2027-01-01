<script lang="ts">
  import { KeyRound, LoaderCircle } from '@lucide/svelte';
  import type { AuthProviders, Identity } from '../../types';
  import { t } from '../i18n.svelte';
  import { buildOIDCLoginHref } from '../router';
  import LanguageSwitcher from './LanguageSwitcher.svelte';
  import SekiLogo from './SekiLogo.svelte';

  interface Props {
    providers: AuthProviders | null;
    error?: string | null;
    onAuthenticated?: (identity: Identity) => void;
  }

  let { providers, error = null, onAuthenticated }: Props = $props();

  let spnegoBusy = $state(false);
  let spnegoFailed = $state(false);
  let localError = $state<string | null>(null);

  const displayError = $derived(localError || error);
  const oidcLoginHref = $derived(buildOIDCLoginHref());

  async function loginWithSPNEGO(): Promise<void> {
    if (spnegoBusy) return;
    spnegoBusy = true;
    spnegoFailed = false;
    localError = null;
    try {
      const resp = await fetch('/auth/spnego', {
        method: 'GET',
        headers: { Accept: 'application/json' },
        credentials: 'include'
      });
      if (resp.ok) {
        const id = (await resp.json()) as Identity;
        if (onAuthenticated) {
          onAuthenticated(id);
        } else {
          window.location.reload();
        }
        return;
      }
      spnegoFailed = true;
      const bodyText = (await resp.text()).trim();
      const bodyLow = bodyText.toLowerCase();
      if (resp.status === 401) {
        if (bodyLow.includes('ntlm')) {
          localError = t('login.errNTLM');
        } else if (bodyLow.includes('invalid') || bodyLow.includes('expired') || bodyLow.includes('replay')) {
          localError = t('login.errInvalidTicket');
        } else {
          localError = t('login.errNoTicket');
        }
      } else if (resp.status === 403) {
        localError = t('login.errForbidden');
      } else if (resp.status === 503) {
        localError = t('login.errUnavailable');
      } else {
        localError = `SPNEGO HTTP ${resp.status}${bodyText ? `: ${bodyText}` : ''}`;
      }
    } catch {
      spnegoFailed = true;
      localError = t('login.errNetwork');
    } finally {
      spnegoBusy = false;
    }
  }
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

    {#if displayError}
      <div
        role="alert"
        data-testid="login-error"
        class="mb-4 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2.5 text-xs leading-relaxed text-rose-300"
      >
        {displayError}
      </div>
    {/if}

    <div class="space-y-2.5">
      {#if !providers || providers.oidc}
        <a
          href={oidcLoginHref}
          data-testid="oidc-login-link"
          class="flex w-full items-center justify-center gap-2 rounded-lg bg-sky-600 px-4 py-2.5 text-xs font-medium text-white transition-colors hover:bg-sky-500"
        >
          <KeyRound class="h-4 w-4" />
          {t('login.oidc')}
        </a>
      {/if}

      {#if providers?.spnego}
        <button
          type="button"
          disabled={spnegoBusy}
          onclick={loginWithSPNEGO}
          data-testid="spnego-login-btn"
          class={`flex w-full items-center justify-center gap-2 rounded-lg border px-4 py-2.5 text-xs font-medium transition-colors disabled:opacity-70 ${
            spnegoFailed
              ? 'border-rose-500/50 bg-rose-950/60 text-rose-200 hover:bg-rose-900/60'
              : 'border-slate-700 bg-slate-800 text-slate-100 hover:border-slate-600 hover:bg-slate-700'
          }`}
        >
          {#if spnegoBusy}
            <LoaderCircle class="h-4 w-4 animate-spin text-sky-400" />
            <span>{t('login.spnegoBusy')}</span>
          {:else}
            <KeyRound class={`h-4 w-4 ${spnegoFailed ? 'text-rose-300' : 'text-sky-400'}`} />
            <span>{t('login.spnego')}</span>
          {/if}
        </button>
      {/if}
    </div>

    <p class="mt-5 text-center text-[11px] text-slate-500">
      {t('login.footer')}
    </p>
  </div>
</div>

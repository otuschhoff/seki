<script lang="ts">
  import { KeyRound, Shield } from '@lucide/svelte';
  import type { AuthProviders } from '../../types';

  interface Props {
    providers: AuthProviders | null;
    error?: string | null;
  }

  let { providers, error = null }: Props = $props();
</script>

<div class="flex h-screen w-screen items-center justify-center bg-slate-950 p-4">
  <div class="w-full max-w-sm rounded-xl border border-slate-800 bg-slate-900 p-6 shadow-2xl">
    <div class="mb-5 flex items-center gap-3">
      <div class="flex h-10 w-10 items-center justify-center rounded-lg bg-sky-500/15 text-sky-400 ring-1 ring-sky-500/30">
        <Shield class="h-5 w-5" />
      </div>
      <div>
        <h1 class="text-base font-semibold text-slate-100">seki Admin Console</h1>
        <p class="text-xs text-slate-400">Authenticate to manage access control</p>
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
          Sign in with Entra ID (OIDC)
        </a>
      {/if}

      {#if providers?.spnego}
        <a
          href="/auth/spnego"
          class="flex w-full items-center justify-center gap-2 rounded-lg border border-slate-700 bg-slate-800 px-4 py-2.5 text-xs font-medium text-slate-100 transition-colors hover:border-slate-600 hover:bg-slate-700"
        >
          <KeyRound class="h-4 w-4 text-sky-400" />
          Sign in with Active Directory SSO (Kerberos)
        </a>
      {/if}
    </div>

    <p class="mt-5 text-center text-[11px] text-slate-500">
      Sessions are server-side HttpOnly cookies scoped to your directory role.
    </p>
  </div>
</div>

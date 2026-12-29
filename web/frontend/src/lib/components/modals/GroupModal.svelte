<script lang="ts">
  import { X } from '@lucide/svelte';
  import type { AccessGroupConfigInput, AccessGroupInfo } from '../../../types';

  interface Props {
    open: boolean;
    initial?: AccessGroupInfo | null;
    busy?: boolean;
    onSave: (input: AccessGroupConfigInput, editId: number | null) => void | Promise<void>;
    onCancel: () => void;
  }

  let { open, initial = null, busy = false, onSave, onCancel }: Props = $props();

  let id = $state(1);
  let code = $state('');
  let name = $state('');
  let disabled = $state(false);
  let validationError = $state<string | null>(null);

  $effect(() => {
    if (!open) return;
    validationError = null;
    if (initial) {
      id = initial.id;
      code = initial.code ?? '';
      name = initial.name;
      disabled = !initial.active;
    } else {
      id = 1;
      code = '';
      name = '';
      disabled = false;
    }
  });

  function handleSubmit(e: SubmitEvent) {
    e.preventDefault();
    if (!Number.isInteger(id) || id <= 0) {
      validationError = 'Group ID must be a positive integer (> 0).';
      return;
    }
    if (!name.trim()) {
      validationError = 'Group name is required.';
      return;
    }
    validationError = null;
    void onSave(
      {
        id,
        code: code.trim() || undefined,
        name: name.trim(),
        disabled
      },
      initial ? initial.id : null
    );
  }
</script>

{#if open}
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/75 p-4 backdrop-blur-xs"
    role="dialog"
    aria-modal="true"
    aria-labelledby="group-modal-title"
  >
    <form onsubmit={handleSubmit} class="w-full max-w-md rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
      <div class="flex items-center justify-between border-b border-slate-800 px-4 py-3">
        <h2 id="group-modal-title" class="text-sm font-semibold text-slate-100">
          {initial ? `Edit Access Group #${initial.id}` : 'Add Access Group'}
        </h2>
        <button type="button" onclick={onCancel} class="rounded p-1 text-slate-400 hover:bg-slate-800 hover:text-slate-100" aria-label="Close">
          <X class="h-4 w-4" />
        </button>
      </div>

      <div class="space-y-3 px-4 py-4 text-xs">
        {#if validationError}
          <div role="alert" class="rounded border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-rose-300">
            {validationError}
          </div>
        {/if}

        <div class="grid grid-cols-2 gap-3">
          <label class="space-y-1">
            <span class="text-slate-400">Group ID (ZGLNR) *</span>
            <input type="number" bind:value={id} min="1" disabled={Boolean(initial)} class="w-full px-2.5 py-1.5 font-mono disabled:opacity-60" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">Code</span>
            <input type="text" bind:value={code} placeholder="CONTRACTORS" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
        </div>

        <label class="block space-y-1">
          <span class="text-slate-400">Group Name *</span>
          <input type="text" bind:value={name} placeholder="Night Contractors" class="w-full px-2.5 py-1.5" />
        </label>

        <label class="inline-flex items-center gap-2 pt-1 text-slate-300">
          <input type="checkbox" bind:checked={disabled} class="h-3.5 w-3.5" />
          Disable access group
        </label>
      </div>

      <div class="flex justify-end gap-2 border-t border-slate-800 px-4 py-3">
        <button
          type="button"
          onclick={onCancel}
          disabled={busy}
          class="rounded border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-700 disabled:opacity-50"
        >
          Cancel
        </button>
        <button
          type="submit"
          disabled={busy}
          class="rounded bg-sky-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-sky-500 disabled:opacity-50"
        >
          {busy ? 'Saving...' : initial ? 'Save Changes' : 'Create Group'}
        </button>
      </div>
    </form>
  </div>
{/if}

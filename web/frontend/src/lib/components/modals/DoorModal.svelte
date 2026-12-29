<script lang="ts">
  import { X } from '@lucide/svelte';
  import type { DoorConfigInput, DoorInfo } from '../../../types';

  interface Props {
    open: boolean;
    initial?: DoorInfo | null;
    busy?: boolean;
    onSave: (input: DoorConfigInput, editId: string | null) => void | Promise<void>;
    onCancel: () => void;
  }

  let { open, initial = null, busy = false, onSave, onCancel }: Props = $props();

  let name = $state('');
  let gid = $state(0);
  let did = $state(0);
  let controller = $state('');
  let doorType = $state('');
  let accessEnabled = $state(true);
  let disabled = $state(false);
  let validationError = $state<string | null>(null);

  $effect(() => {
    if (!open) return;
    validationError = null;
    if (initial) {
      name = initial.name ?? '';
      gid = initial.gid;
      did = initial.did;
      controller = initial.controller_id ?? '';
      doorType = initial.type ?? '';
      accessEnabled = initial.access_enabled;
      disabled = !initial.active;
    } else {
      name = '';
      gid = 0;
      did = 0;
      controller = '';
      doorType = '';
      accessEnabled = true;
      disabled = false;
    }
  });

  function handleSubmit(e: SubmitEvent) {
    e.preventDefault();
    if (!Number.isInteger(gid) || gid < 0 || gid > 63 || !Number.isInteger(did) || did < 0 || did > 63) {
      validationError = 'GID and DID must be integers between 0 and 63.';
      return;
    }
    validationError = null;
    void onSave(
      {
        name: name.trim() || undefined,
        gid,
        did,
        controller: controller.trim() || undefined,
        type: doorType.trim() || undefined,
        access_enabled: accessEnabled,
        disabled
      },
      initial ? initial.door_id : null
    );
  }
</script>

{#if open}
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/75 p-4 backdrop-blur-xs"
    role="dialog"
    aria-modal="true"
    aria-labelledby="door-modal-title"
  >
    <form onsubmit={handleSubmit} class="w-full max-w-md rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
      <div class="flex items-center justify-between border-b border-slate-800 px-4 py-3">
        <h2 id="door-modal-title" class="text-sm font-semibold text-slate-100">
          {initial ? `Edit Door ${initial.door_id}` : 'Add Door Override'}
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

        <label class="block space-y-1">
          <span class="text-slate-400">Door Name</span>
          <input type="text" bind:value={name} placeholder="Server Room" class="w-full px-2.5 py-1.5" />
        </label>

        <div class="grid grid-cols-2 gap-3">
          <label class="space-y-1">
            <span class="text-slate-400">GID (0-63) *</span>
            <input type="number" bind:value={gid} min="0" max="63" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">DID (0-63) *</span>
            <input type="number" bind:value={did} min="0" max="63" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
        </div>

        <div class="grid grid-cols-2 gap-3">
          <label class="space-y-1">
            <span class="text-slate-400">Controller ID / Addr</span>
            <input type="text" bind:value={controller} placeholder="0000" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">Type</span>
            <input type="text" bind:value={doorType} placeholder="subreader" class="w-full px-2.5 py-1.5" />
          </label>
        </div>

        <div class="flex flex-col gap-2 pt-1 text-slate-300">
          <label class="inline-flex items-center gap-2">
            <input type="checkbox" bind:checked={accessEnabled} class="h-3.5 w-3.5" />
            Access control enabled
          </label>
          <label class="inline-flex items-center gap-2">
            <input type="checkbox" bind:checked={disabled} class="h-3.5 w-3.5" />
            Disable door override
          </label>
        </div>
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
          {busy ? 'Saving...' : initial ? 'Save Changes' : 'Create Door'}
        </button>
      </div>
    </form>
  </div>
{/if}

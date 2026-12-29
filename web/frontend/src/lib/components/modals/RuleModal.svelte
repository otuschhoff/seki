<script lang="ts">
  import { X } from '@lucide/svelte';
  import type { AccessGroupDoorRule, AccessRuleConfigInput } from '../../../types';

  interface Props {
    open: boolean;
    groupId: number;
    initial?: AccessGroupDoorRule | null;
    busy?: boolean;
    onSave: (input: AccessRuleConfigInput, editId: string | null) => void | Promise<void>;
    onCancel: () => void;
  }

  let { open, groupId, initial = null, busy = false, onSave, onCancel }: Props = $props();

  const DAY_LABELS = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'];
  const HHMM_RE = /^([01]\d|2[0-3]):[0-5]\d$/;
  const DATE_RE = /^\d{4}-\d{2}-\d{2}$/;

  let ruleId = $state('');
  let door = $state('*');
  let fromHHMM = $state('00:00');
  let toHHMM = $state('23:59');
  let days = $state<boolean[]>([true, true, true, true, true, true, true]);
  let validFrom = $state('');
  let disabled = $state(false);
  let validationError = $state<string | null>(null);

  function maskToDays(mask?: string): boolean[] {
    if (!mask || mask.length !== 7) return [true, true, true, true, true, true, true];
    return Array.from(mask, (ch) => ch === '1');
  }

  function daysToMask(flags: boolean[]): string {
    return flags.map((b) => (b ? '1' : '0')).join('');
  }

  $effect(() => {
    if (!open) return;
    validationError = null;
    if (initial) {
      ruleId = initial.rule_id ?? '';
      door = initial.wildcard ? '*' : (initial.door_id || initial.address || '*');
      fromHHMM = initial.from_hhmm || '00:00';
      toHHMM = initial.to_hhmm || '23:59';
      days = maskToDays(initial.day_mask);
      validFrom = initial.valid_from ?? '';
      disabled = Boolean(initial.disabled);
    } else {
      ruleId = '';
      door = '*';
      fromHHMM = '00:00';
      toHHMM = '23:59';
      days = [true, true, true, true, true, true, true];
      validFrom = '';
      disabled = false;
    }
  });

  function setPreset(mask: string) {
    days = maskToDays(mask);
  }

  function handleSubmit(e: SubmitEvent) {
    e.preventDefault();
    if (!door.trim()) {
      validationError = 'Door ID, address, or * is required.';
      return;
    }
    if (!HHMM_RE.test(fromHHMM) || !HHMM_RE.test(toHHMM)) {
      validationError = 'Time window must use valid 24h HH:MM format.';
      return;
    }
    if (validFrom.trim() && !DATE_RE.test(validFrom.trim())) {
      validationError = 'Valid From must use YYYY-MM-DD format.';
      return;
    }
    const mask = daysToMask(days);
    if (!mask.includes('1')) {
      validationError = 'Select at least one day of the week.';
      return;
    }
    validationError = null;
    void onSave(
      {
        id: ruleId.trim() || undefined,
        group_id: groupId,
        door: door.trim(),
        from: fromHHMM,
        to: toHHMM,
        day_mask: mask,
        valid_from: validFrom.trim() || undefined,
        disabled
      },
      initial?.rule_id ?? null
    );
  }
</script>

{#if open}
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/75 p-4 backdrop-blur-xs"
    role="dialog"
    aria-modal="true"
    aria-labelledby="rule-modal-title"
  >
    <form onsubmit={handleSubmit} class="w-full max-w-md rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
      <div class="flex items-center justify-between border-b border-slate-800 px-4 py-3">
        <h2 id="rule-modal-title" class="text-sm font-semibold text-slate-100">
          {initial ? `Edit Door Rule (${initial.rule_id || initial.door_id})` : `Add Door Rule to Group #${groupId}`}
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
            <span class="text-slate-400">Door ID / Addr / *</span>
            <input type="text" bind:value={door} placeholder="0103 or *" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">Rule ID (optional)</span>
            <input type="text" bind:value={ruleId} placeholder="auto" disabled={Boolean(initial?.rule_id)} class="w-full px-2.5 py-1.5 font-mono disabled:opacity-60" />
          </label>
        </div>

        <div class="grid grid-cols-2 gap-3">
          <label class="space-y-1">
            <span class="text-slate-400">From (HH:MM) *</span>
            <input type="time" bind:value={fromHHMM} class="w-full px-2.5 py-1.5 font-mono" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">To (HH:MM) *</span>
            <input type="time" bind:value={toHHMM} class="w-full px-2.5 py-1.5 font-mono" />
          </label>
        </div>

        <div class="space-y-1.5">
          <div class="flex items-center justify-between">
            <span class="text-slate-400">Active Days *</span>
            <div class="flex gap-1 text-[10px]">
              <button type="button" onclick={() => setPreset('1111111')} class="rounded border border-slate-700 bg-slate-800 px-1.5 py-0.5 text-slate-300 hover:bg-slate-700">All</button>
              <button type="button" onclick={() => setPreset('1111100')} class="rounded border border-slate-700 bg-slate-800 px-1.5 py-0.5 text-slate-300 hover:bg-slate-700">Mon-Fri</button>
              <button type="button" onclick={() => setPreset('0000011')} class="rounded border border-slate-700 bg-slate-800 px-1.5 py-0.5 text-slate-300 hover:bg-slate-700">Weekend</button>
            </div>
          </div>
          <div class="grid grid-cols-7 gap-1">
            {#each DAY_LABELS as label, idx (label)}
              <button
                type="button"
                onclick={() => (days = days.map((v, i) => (i === idx ? !v : v)))}
                aria-pressed={days[idx]}
                class={`rounded border py-1 text-center font-mono text-[11px] transition-colors ${
                  days[idx]
                    ? 'border-sky-500/50 bg-sky-500/20 text-sky-300'
                    : 'border-slate-700 bg-slate-950 text-slate-500 hover:text-slate-300'
                }`}
              >
                {label}
              </button>
            {/each}
          </div>
        </div>

        <label class="block space-y-1">
          <span class="text-slate-400">Valid From (YYYY-MM-DD, optional)</span>
          <input type="text" bind:value={validFrom} placeholder="2026-01-01" class="w-full px-2.5 py-1.5 font-mono" />
        </label>

        <label class="inline-flex items-center gap-2 pt-1 text-slate-300">
          <input type="checkbox" bind:checked={disabled} class="h-3.5 w-3.5" />
          Disable rule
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
          {busy ? 'Saving...' : initial ? 'Save Rule' : 'Add Rule'}
        </button>
      </div>
    </form>
  </div>
{/if}

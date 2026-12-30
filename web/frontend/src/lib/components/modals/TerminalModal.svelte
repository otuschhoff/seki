<script lang="ts">
  import { X } from '@lucide/svelte';
  import type { TerminalConfigInput, TerminalInfo } from '../../../types';
  import {
    TERMINAL_COLOR_PRESETS,
    defaultTerminalColor,
    isValidHexColor,
    resolveTerminalColor
  } from '../../terminalColor';
  import TerminalSwatch from '../TerminalSwatch.svelte';

  interface Props {
    open: boolean;
    initial?: TerminalInfo | null;
    busy?: boolean;
    onSave: (input: TerminalConfigInput, editId: string | null) => void | Promise<void>;
    onCancel: () => void;
  }

  let { open, initial = null, busy = false, onSave, onCancel }: Props = $props();

  let name = $state('');
  let ip = $state('');
  let port = $state(30464);
  let gid = $state(0);
  let did = $state(0);
  let deviceRangeStart = $state(0);
  let deviceRangeEnd = $state(0);
  let model = $state('');
  let programNumber = $state('');
  let dstMode = $state<'auto' | 'extended' | 'legacy'>('auto');
  let color = $state('');
  let bps = $state(9600);
  let mode = $state(120);
  let ifaceType = $state(0);
  let flags = $state(0);
  let encoding = $state('din66003');
  let disabled = $state(false);
  let validationError = $state<string | null>(null);

  const previewTerminalId = $derived(
    `${String(Math.max(0, Math.min(63, Number.isFinite(gid) ? gid : 0))).padStart(2, '0')}${String(
      Math.max(0, Math.min(63, Number.isFinite(did) ? did : 0))
    ).padStart(2, '0')}`
  );
  const effectiveColor = $derived(
    resolveTerminalColor({ terminal_id: previewTerminalId, color }) ?? defaultTerminalColor(previewTerminalId)
  );

  $effect(() => {
    if (!open) return;
    validationError = null;
    if (initial) {
      name = initial.name;
      ip = initial.ip;
      port = initial.port || 30464;
      gid = initial.gid;
      did = initial.did;
      deviceRangeStart = initial.device_range_start;
      deviceRangeEnd = initial.device_range_end;
      model = initial.model;
      programNumber = initial.program_number ?? '';
      dstMode =
        initial.dst_extended_override === true
          ? 'extended'
          : initial.dst_extended_override === false
            ? 'legacy'
            : 'auto';
      color = initial.color ?? '';
      bps = initial.bps || 9600;
      mode = initial.mode;
      ifaceType = initial.type;
      flags = initial.flags;
      encoding = initial.encoding || 'din66003';
      disabled = initial.disabled;
    } else {
      name = '';
      ip = '';
      port = 30464;
      gid = 0;
      did = 0;
      deviceRangeStart = 0;
      deviceRangeEnd = 0;
      model = '';
      programNumber = '';
      dstMode = 'auto';
      color = '';
      bps = 9600;
      mode = 120;
      ifaceType = 0;
      flags = 0;
      encoding = 'din66003';
      disabled = false;
    }
  });

  function validate(): string | null {
    if (!ip.trim()) return 'IP address is required.';
    if (!Number.isInteger(port) || port < 1 || port > 65535) return 'Port must be between 1 and 65535.';
    if (!Number.isInteger(gid) || gid < 0 || gid > 63) return 'GID must be between 0 and 63.';
    if (!Number.isInteger(did) || did < 0 || did > 63) return 'DID must be between 0 and 63.';
    if (deviceRangeStart < 0 || deviceRangeEnd < deviceRangeStart || deviceRangeEnd > 63) {
      return 'Device range must satisfy 0 <= start <= end <= 63.';
    }
    if (color.trim() && !isValidHexColor(color)) {
      return 'Colour must be a 6-digit hex code like #38bdf8.';
    }
    return null;
  }

  function handleSubmit(e: SubmitEvent) {
    e.preventDefault();
    const err = validate();
    if (err) {
      validationError = err;
      return;
    }
    validationError = null;
    void onSave(
      {
        name: name.trim(),
        ip: ip.trim(),
        port,
        gid,
        did,
        device_range_start: deviceRangeStart,
        device_range_end: deviceRangeEnd,
        model: model.trim(),
        program_number: programNumber.trim() || undefined,
        dst_extended: dstMode === 'auto' ? undefined : dstMode === 'extended',
        color: color.trim().toLowerCase() || undefined,
        bps,
        mode,
        type: ifaceType,
        flags,
        encoding,
        disabled
      },
      initial ? initial.terminal_id : null
    );
  }
</script>

{#if open}
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/75 p-4 backdrop-blur-xs"
    role="dialog"
    aria-modal="true"
    aria-labelledby="terminal-modal-title"
  >
    <form
      onsubmit={handleSubmit}
      class="w-full max-w-lg rounded-xl border border-slate-700 bg-slate-900 shadow-2xl"
    >
      <div class="flex items-center justify-between border-b border-slate-800 px-4 py-3">
        <h2 id="terminal-modal-title" class="text-sm font-semibold text-slate-100">
          {initial ? `Edit Terminal ${initial.terminal_id}` : 'Add Terminal'}
        </h2>
        <button type="button" onclick={onCancel} class="rounded p-1 text-slate-400 hover:bg-slate-800 hover:text-slate-100" aria-label="Close">
          <X class="h-4 w-4" />
        </button>
      </div>

      <div class="max-h-[70vh] space-y-3 overflow-y-auto px-4 py-4 text-xs">
        {#if validationError}
          <div role="alert" class="rounded border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-rose-300">
            {validationError}
          </div>
        {/if}

        <div class="grid grid-cols-2 gap-3">
          <label class="space-y-1">
            <span class="text-slate-400">Name</span>
            <input type="text" bind:value={name} placeholder="Main Gate" class="w-full px-2.5 py-1.5" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">Model</span>
            <input type="text" bind:value={model} placeholder="TimeTerm-9300" class="w-full px-2.5 py-1.5" />
          </label>
        </div>

        <div class="space-y-1.5 rounded-lg border border-slate-800 bg-slate-950/60 p-2.5">
          <div class="flex items-center justify-between gap-2">
            <span class="inline-flex items-center gap-1.5 text-slate-300">
              <span>Badge Colour</span>
              <TerminalSwatch color={effectiveColor} size="md" />
              <span class="font-mono text-[11px] text-slate-400">{name.trim() || previewTerminalId}</span>
            </span>
            <span class="font-mono text-[10px] text-slate-500">
              {color ? color.toLowerCase() : `auto (${effectiveColor})`}
            </span>
          </div>
          <div class="flex flex-wrap items-center gap-1.5">
            {#each TERMINAL_COLOR_PRESETS as preset (preset.hex)}
              <button
                type="button"
                onclick={() => (color = preset.hex)}
                title={`${preset.label} (${preset.hex})`}
                aria-label={`Set terminal colour ${preset.label}`}
                data-testid={`color-preset-${preset.label.toLowerCase()}`}
                class={`h-5 w-5 rounded-[4px] ring-1 ring-inset ring-white/20 transition-transform hover:scale-110 ${
                  color.toLowerCase() === preset.hex ? 'ring-2 ring-white ring-offset-2 ring-offset-slate-900' : ''
                }`}
                style:background-color={preset.hex}
              ></button>
            {/each}
            <label class="ml-1 inline-flex cursor-pointer items-center gap-1 rounded border border-slate-700 bg-slate-900 px-1.5 py-0.5 text-[11px] text-slate-300 hover:border-slate-600">
              <input
                type="color"
                aria-label="Custom terminal colour"
                data-testid="terminal-color-picker"
                value={effectiveColor}
                oninput={(e) => (color = (e.currentTarget as HTMLInputElement).value.toLowerCase())}
                class="h-4 w-4 cursor-pointer border-0 bg-transparent p-0"
              />
              <span>Custom</span>
            </label>
            {#if color}
              <button
                type="button"
                onclick={() => (color = '')}
                data-testid="terminal-color-auto"
                class="rounded border border-slate-700 bg-slate-900 px-2 py-0.5 text-[11px] text-slate-300 hover:border-slate-600 hover:text-white"
              >
                Auto
              </button>
            {/if}
          </div>
        </div>

        <div class="grid grid-cols-3 gap-3">
          <label class="col-span-2 space-y-1">
            <span class="text-slate-400">IP Address *</span>
            <input type="text" bind:value={ip} placeholder="192.0.2.10" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">UDP Port *</span>
            <input type="number" bind:value={port} min="1" max="65535" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
        </div>

        <div class="grid grid-cols-4 gap-3">
          <label class="space-y-1">
            <span class="text-slate-400">GID (0-63) *</span>
            <input type="number" bind:value={gid} min="0" max="63" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">DID (0-63) *</span>
            <input type="number" bind:value={did} min="0" max="63" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">Range Start</span>
            <input type="number" bind:value={deviceRangeStart} min="0" max="63" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">Range End</span>
            <input type="number" bind:value={deviceRangeEnd} min="0" max="63" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
        </div>

        <div class="grid grid-cols-2 gap-3">
          <label class="space-y-1">
            <span class="text-slate-400">Program Number</span>
            <input type="text" bind:value={programNumber} placeholder="666-00-X-001" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">DST Format</span>
            <select bind:value={dstMode} data-testid="terminal-dst-mode" class="w-full px-2.5 py-1.5">
              <option value="auto">Auto (from program/model)</option>
              <option value="extended">Extended (23-byte)</option>
              <option value="legacy">Legacy (14-byte)</option>
            </select>
          </label>
        </div>

        <div class="grid grid-cols-2 gap-3">
          <label class="space-y-1">
            <span class="text-slate-400">Encoding</span>
            <select bind:value={encoding} class="w-full px-2.5 py-1.5 font-mono">
              <option value="din66003">din66003</option>
              <option value="iso8859-1">iso8859-1</option>
              <option value="ascii">ascii</option>
            </select>
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">BPS</span>
            <input type="number" bind:value={bps} min="300" class="w-full px-2.5 py-1.5 font-mono" />
          </label>
        </div>

        <div class="grid grid-cols-3 gap-3">
          <label class="space-y-1">
            <span class="text-slate-400">Mode</span>
            <input type="number" bind:value={mode} class="w-full px-2.5 py-1.5 font-mono" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">Interface Type</span>
            <input type="number" bind:value={ifaceType} class="w-full px-2.5 py-1.5 font-mono" />
          </label>
          <label class="space-y-1">
            <span class="text-slate-400">Flags</span>
            <input type="number" bind:value={flags} class="w-full px-2.5 py-1.5 font-mono" />
          </label>
        </div>

        <label class="inline-flex items-center gap-2 pt-1 text-slate-300">
          <input type="checkbox" bind:checked={disabled} class="h-3.5 w-3.5" />
          Disable terminal (do not poll or send commands)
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
          {busy ? 'Saving...' : initial ? 'Save Changes' : 'Create Terminal'}
        </button>
      </div>
    </form>
  </div>
{/if}

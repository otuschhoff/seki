import type { TerminalInfo } from '../types';

export interface TerminalColorPreset {
  hex: string;
  label: string;
}

// Prime palette size (11) paired with GID_STRIDE (2) guarantees zero collisions
// across both sequential primary controllers (0000..1000) and mixed sub-device
// deployments (e.g. 0000, 0100, 0200, 0301, 0302, 0303).
export const TERMINAL_COLOR_PRESETS: readonly TerminalColorPreset[] = [
  { hex: '#38bdf8', label: 'Sky' },
  { hex: '#34d399', label: 'Emerald' },
  { hex: '#fbbf24', label: 'Amber' },
  { hex: '#fb7185', label: 'Rose' },
  { hex: '#a78bfa', label: 'Violet' },
  { hex: '#fb923c', label: 'Orange' },
  { hex: '#2dd4bf', label: 'Teal' },
  { hex: '#f472b6', label: 'Pink' },
  { hex: '#a3e635', label: 'Lime' },
  { hex: '#818cf8', label: 'Indigo' },
  { hex: '#22d3ee', label: 'Cyan' }
];

const HEX_COLOR_RE = /^#[0-9a-fA-F]{6}$/;
const FOUR_DIGIT_ID_RE = /^(\d{2})(\d{2})$/;
const GID_STRIDE = 2;
const FNV1A_OFFSET_BASIS = 2166136261;
const FNV1A_PRIME = 16777619;

export function isValidHexColor(value?: string | null): boolean {
  return typeof value === 'string' && HEX_COLOR_RE.test(value.trim());
}

export function normalizeHexColor(value?: string | null): string | null {
  if (!isValidHexColor(value)) return null;
  return value!.trim().toLowerCase();
}

export function defaultTerminalColor(terminalId: string): string {
  const id = terminalId.trim();
  const numeric = FOUR_DIGIT_ID_RE.exec(id);
  if (numeric) {
    const gid = Number.parseInt(numeric[1], 10);
    const did = Number.parseInt(numeric[2], 10);
    const idx = (gid * GID_STRIDE + did) % TERMINAL_COLOR_PRESETS.length;
    return TERMINAL_COLOR_PRESETS[idx].hex;
  }
  let hash = FNV1A_OFFSET_BASIS;
  for (let i = 0; i < id.length; i += 1) {
    hash ^= id.charCodeAt(i);
    hash = Math.imul(hash, FNV1A_PRIME);
  }
  return TERMINAL_COLOR_PRESETS[(hash >>> 0) % TERMINAL_COLOR_PRESETS.length].hex;
}

type TerminalColorRef = Pick<TerminalInfo, 'terminal_id' | 'color'>;

export function resolveTerminalColor(
  terminalOrId?: TerminalColorRef | string | null,
  terminalsById?: ReadonlyMap<string, TerminalColorRef>
): string | null {
  if (!terminalOrId) return null;
  if (typeof terminalOrId === 'string') {
    const id = terminalOrId.trim();
    if (!id) return null;
    const match = terminalsById?.get(id);
    const explicit = normalizeHexColor(match?.color);
    return explicit ?? defaultTerminalColor(id);
  }
  const explicit = normalizeHexColor(terminalOrId.color);
  if (explicit) return explicit;
  const id = terminalOrId.terminal_id?.trim();
  return id ? defaultTerminalColor(id) : null;
}

import type { NavSection } from '../types';

export interface NavEntry {
  section: NavSection;
  selectedId: string | null;
  doorTerminalFilter: string | null;
  doorGroupFilter: string | null;
}

export interface NavHistoryState {
  stack: NavEntry[];
  index: number;
}

const MAX_HISTORY_ENTRIES = 100;

function sameEntry(a: NavEntry, b: NavEntry): boolean {
  return (
    a.section === b.section &&
    a.selectedId === b.selectedId &&
    a.doorTerminalFilter === b.doorTerminalFilter &&
    a.doorGroupFilter === b.doorGroupFilter
  );
}

export function createNavHistory(initial: NavEntry): NavHistoryState {
  return { stack: [initial], index: 0 };
}

export function pushNavHistory(state: NavHistoryState, next: NavEntry): NavHistoryState {
  const cur = state.stack[state.index];
  if (cur && sameEntry(cur, next)) return state;
  const trimmed = state.stack.slice(0, state.index + 1);
  trimmed.push(next);
  if (trimmed.length > MAX_HISTORY_ENTRIES) {
    trimmed.splice(0, trimmed.length - MAX_HISTORY_ENTRIES);
  }
  return { stack: trimmed, index: trimmed.length - 1 };
}

export function stepNavHistory(state: NavHistoryState, delta: -1 | 1): NavHistoryState {
  const nextIdx = state.index + delta;
  if (nextIdx < 0 || nextIdx >= state.stack.length) return state;
  return { stack: state.stack, index: nextIdx };
}
